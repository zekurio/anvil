package webapi

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/zekurio/anvil/pkg/config"
	"github.com/zekurio/anvil/pkg/flow"
)

func TestPasswordGuardsEveryRouteButTheSession(t *testing.T) {
	f := newFixture(t, "open sesame", nil)

	session := want[Session](t, f.get("/api/v1/session"), http.StatusOK)
	if !session.AuthRequired || session.Authenticated {
		t.Fatalf("session before sign-in = %+v", session)
	}
	for _, c := range []call{
		{method: http.MethodGet, path: "/api/v1/status"},
		{method: http.MethodGet, path: "/api/v1/settings"},
		{method: http.MethodPut, path: "/api/v1/settings/daemon", body: DaemonSettingsWrite{WorkerCount: pointer(1)}},
		{method: http.MethodGet, path: "/api/v1/fs?path=/"},
		{method: http.MethodGet, path: "/api/v1/flows"},
		{method: http.MethodPost, path: "/api/v1/flows", body: FlowWrite{Name: "x", Graph: skipHEVC()}},
		{method: http.MethodDelete, path: "/api/v1/libraries/1"},
		{method: http.MethodPost, path: "/api/v1/jobs/cancel", body: JobActionRequest{States: []string{"pending"}}},
		{method: http.MethodGet, path: "/api/v1/arrs"},
		{method: http.MethodGet, path: "/api/v1/unknown"},
	} {
		wantError(t, f.do(c), http.StatusUnauthorized, CodeUnauthenticated)
	}

	wrong := wantError(t, f.send(http.MethodPost, "/api/v1/session", LoginRequest{Password: "open says me"}), http.StatusUnauthorized, CodeUnauthenticated)
	if wrong.Field != "password" {
		t.Fatalf("wrong password = %+v, want the password field named", wrong)
	}

	signedIn := f.do(call{method: http.MethodPost, path: "/api/v1/session", body: LoginRequest{Password: "open sesame"}})
	if session = want[Session](t, signedIn, http.StatusOK); !session.Authenticated || !session.AuthRequired {
		t.Fatalf("session after sign-in = %+v", session)
	}
	cookies := signedIn.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies = %v, want the session cookie", cookies)
	}
	cookie := cookies[0]
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" || cookie.Secure || len(cookie.Value) < 43 {
		t.Fatalf("session cookie = %+v, want HttpOnly, SameSite=Strict, Path=/, and 32 random bytes", cookie)
	}

	f.cookie = cookie
	want[Status](t, f.get("/api/v1/status"), http.StatusOK)
	if session = want[Session](t, f.get("/api/v1/session"), http.StatusOK); !session.Authenticated {
		t.Fatalf("session with the cookie = %+v", session)
	}

	signedOut := f.send(http.MethodDelete, "/api/v1/session", nil)
	wantNoContent(t, signedOut)
	if cleared := signedOut.Result().Cookies(); len(cleared) != 1 || cleared[0].MaxAge >= 0 {
		t.Fatalf("sign-out cookies = %+v, want the session cookie cleared", cleared)
	}
	// The session is gone on the server, not just in the browser.
	wantError(t, f.get("/api/v1/status"), http.StatusUnauthorized, CodeUnauthenticated)
}

func TestSessionCookieIsSecureBehindHTTPS(t *testing.T) {
	f := newFixture(t, "open sesame", nil)
	signedIn := f.do(call{
		method: http.MethodPost, path: "/api/v1/session", body: LoginRequest{Password: "open sesame"},
		header: map[string]string{"X-Forwarded-Proto": "https"},
	})
	want[Session](t, signedIn, http.StatusOK)
	if cookies := signedIn.Result().Cookies(); len(cookies) != 1 || !cookies[0].Secure {
		t.Fatalf("cookies = %+v, want a Secure session cookie", cookies)
	}
}

func TestSessionsExpireAndEndWithThePassword(t *testing.T) {
	f := newFixture(t, "open sesame", nil)
	signIn := func(password string) *http.Cookie {
		t.Helper()
		f.cookie = nil
		recorder := f.send(http.MethodPost, "/api/v1/session", LoginRequest{Password: password})
		want[Session](t, recorder, http.StatusOK)
		return recorder.Result().Cookies()[0]
	}

	f.cookie = signIn("open sesame")
	want[Status](t, f.get("/api/v1/status"), http.StatusOK)
	f.advance(sessionLifetime + time.Minute)
	wantError(t, f.get("/api/v1/status"), http.StatusUnauthorized, CodeUnauthenticated)

	f.cookie = signIn("open sesame")
	want[Status](t, f.get("/api/v1/status"), http.StatusOK)
	// A reload that keeps the password keeps the sessions; a new password
	// ends them, and the old one no longer signs in.
	f.server.SetPassword("open sesame")
	want[Status](t, f.get("/api/v1/status"), http.StatusOK)
	f.server.SetPassword("new password")
	wantError(t, f.get("/api/v1/status"), http.StatusUnauthorized, CodeUnauthenticated)
	f.cookie = nil
	wantError(t, f.send(http.MethodPost, "/api/v1/session", LoginRequest{Password: "open sesame"}), http.StatusUnauthorized, CodeUnauthenticated)
	f.cookie = signIn("new password")
	want[Status](t, f.get("/api/v1/status"), http.StatusOK)
}

func TestFailedSignInsAreThrottled(t *testing.T) {
	f := newFixture(t, "open sesame", nil)
	for attempt := 1; attempt < freeAttempts; attempt++ {
		wantError(t, f.send(http.MethodPost, "/api/v1/session", LoginRequest{Password: "guess"}), http.StatusUnauthorized, CodeUnauthenticated)
	}
	// The failure that uses up the allowance already answers with the wait.
	throttled := wantError(t, f.send(http.MethodPost, "/api/v1/session", LoginRequest{Password: "guess"}), http.StatusTooManyRequests, CodeUnauthenticated)
	if want := "Too many failed sign-ins. Try again in 2 seconds."; throttled.Message != want {
		t.Errorf("message = %q, want %q", throttled.Message, want)
	}
	f.advance(loginDelay - time.Second)
	throttled = wantError(t, f.send(http.MethodPost, "/api/v1/session", LoginRequest{Password: "guess"}), http.StatusTooManyRequests, CodeUnauthenticated)
	if want := "Too many failed sign-ins. Try again in 1 second."; throttled.Message != want {
		t.Errorf("message = %q, want %q", throttled.Message, want)
	}
	// Attempts during the delay do not renew it, including wrong ones.
	wantError(t, f.send(http.MethodPost, "/api/v1/session", LoginRequest{Password: "open sesame"}), http.StatusTooManyRequests, CodeUnauthenticated)
	wantError(t, f.send(http.MethodPost, "/api/v1/session", LoginRequest{Password: "guess"}), http.StatusTooManyRequests, CodeUnauthenticated)
	f.advance(loginDelay + time.Millisecond)
	want[Session](t, f.send(http.MethodPost, "/api/v1/session", LoginRequest{Password: "open sesame"}), http.StatusOK)
}

// An IPv6 peer holds a whole /64. Throttling each address on its own would
// give it five free attempts per address.
func TestSignInThrottleKeysIPv6ByPrefix(t *testing.T) {
	for remote, want := range map[string]string{
		"192.0.2.7:4242":                  "192.0.2.7",
		"[::ffff:192.0.2.7]:4242":         "192.0.2.7",
		"[2001:db8:1:2:aaaa::1]:4242":     "2001:db8:1:2::/64",
		"[2001:db8:1:2:ffff::9%eth0]:443": "2001:db8:1:2::/64",
		"[::1]:4242":                      "::/64",
	} {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/session", nil)
		request.RemoteAddr = remote
		if got := clientKey(request); got != want {
			t.Errorf("clientKey(%q) = %q, want %q", remote, got, want)
		}
	}

	f := newFixture(t, "open sesame", nil)
	signIn := func(remote, password string) *httptest.ResponseRecorder {
		return f.do(call{method: http.MethodPost, path: "/api/v1/session", body: LoginRequest{Password: password}, remote: remote})
	}
	for attempt := 1; attempt < freeAttempts; attempt++ {
		wantError(t, signIn(fmt.Sprintf("[2001:db8:1:2::%x]:4242", attempt), "guess"), http.StatusUnauthorized, CodeUnauthenticated)
	}
	wantError(t, signIn("[2001:db8:1:2::ff]:4242", "guess"), http.StatusTooManyRequests, CodeUnauthenticated)
	// Another address of the same /64 is held off too, before the password
	// is looked at; another network is not.
	wantError(t, signIn("[2001:db8:1:2::100]:4242", "open sesame"), http.StatusTooManyRequests, CodeUnauthenticated)
	want[Session](t, signIn("[2001:db8:1:3::1]:4242", "open sesame"), http.StatusOK)
}

func TestRequestsFromOtherOriginsAreRefused(t *testing.T) {
	f := newFixture(t, "", nil)
	flowBody := FlowWrite{Name: "x", Graph: skipHEVC()}
	for name, header := range map[string]map[string]string{
		"another origin":             {"Origin": "http://evil.example"},
		"same host, another port":    {"Origin": "http://127.0.0.1:9000"},
		"null origin":                {"Origin": "null"},
		"cross-site fetch":           {"Sec-Fetch-Site": "cross-site"},
		"same-site fetch":            {"Sec-Fetch-Site": "same-site"},
		"own origin, but cross-site": {"Origin": "http://" + testHost, "Sec-Fetch-Site": "cross-site"},
	} {
		refused := wantError(t, f.do(call{method: http.MethodPost, path: "/api/v1/flows", body: flowBody, header: header}), http.StatusForbidden, CodeInvalid)
		if !strings.Contains(refused.Message, "refused") {
			t.Errorf("%s: %+v", name, refused)
		}
		wantError(t, f.do(call{method: http.MethodGet, path: "/api/v1/flows", header: header}), http.StatusForbidden, CodeInvalid)
	}
	if flows := f.defaultFlow(); flows.ID == 0 {
		t.Fatal("a refused request created a flow")
	}

	for name, header := range map[string]map[string]string{
		"own origin":         {"Origin": "http://" + testHost, "Sec-Fetch-Site": "same-origin"},
		"typed into the bar": {"Sec-Fetch-Site": "none"},
		"behind a proxy":     {"Origin": "https://anvil.example", "X-Forwarded-Host": "anvil.example"},
		"not a browser":      {},
	} {
		if recorder := f.do(call{method: http.MethodGet, path: "/api/v1/flows", header: header}); recorder.Code != http.StatusOK {
			t.Errorf("%s: status = %d, body: %s", name, recorder.Code, recorder.Body.String())
		}
	}
}

func TestMutationsNeedAJSONContentType(t *testing.T) {
	f := newFixture(t, "", nil)
	// A form post is what another site can make a browser send without a
	// preflight; none of its content types is accepted.
	for _, contentType := range []string{"", "text/plain", "application/x-www-form-urlencoded", "multipart/form-data; boundary=x"} {
		header := map[string]string{}
		if contentType != "" {
			header["Content-Type"] = contentType
		}
		for _, c := range []call{
			{method: http.MethodPost, path: "/api/v1/flows", body: `{"name":"x"}`},
			{method: http.MethodPut, path: "/api/v1/libraries/1", body: `{}`},
			{method: http.MethodPut, path: "/api/v1/settings/daemon", body: `{"worker_count":1}`},
			{method: http.MethodDelete, path: "/api/v1/flows/1"},
			{method: http.MethodPost, path: "/api/v1/libraries/1/scan"},
			{method: http.MethodPost, path: "/api/v1/session", body: `{"password":"x"}`},
		} {
			c.plain, c.header = true, header
			wantError(t, f.do(c), http.StatusUnsupportedMediaType, CodeInvalid)
		}
	}
	f.defaultFlow()
	if recorder := f.do(call{
		method: http.MethodPost, path: "/api/v1/flows/check", body: FlowCheckRequest{Graph: skipHEVC()},
		plain: true, header: map[string]string{"Content-Type": "application/json; charset=utf-8"},
	}); recorder.Code != http.StatusOK {
		t.Fatalf("a JSON content type with a charset = %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestHostHeaderIsCheckedWithoutAPassword(t *testing.T) {
	f := newFixture(t, "", fstest.MapFS{"index.html": {Data: []byte("<!doctype html><title>anvil</title>")}})
	for _, host := range []string{"evil.example", "evil.example:8484", "192.168.1.20:8484", "127.0.0.1.evil.example:8484"} {
		refused := wantError(t, f.do(call{method: http.MethodGet, path: "/api/v1/status", host: host}), http.StatusForbidden, CodeInvalid)
		if !strings.Contains(refused.Message, "web.password_file") {
			t.Errorf("host %s: %+v, want the message to say what to set", host, refused)
		}
		// The UI is refused as well: a rebound page must not even load.
		if recorder := f.do(call{method: http.MethodGet, path: "/", host: host}); recorder.Code != http.StatusForbidden {
			t.Errorf("host %s: UI status = %d, want 403", host, recorder.Code)
		}
	}
	for _, host := range []string{"127.0.0.1:8484", "localhost:8484", "LOCALHOST:8484", "[::1]:8484", "localhost", "anvil.localhost:8484"} {
		if recorder := f.do(call{method: http.MethodGet, path: "/api/v1/status", host: host}); recorder.Code != http.StatusOK {
			t.Errorf("host %s: status = %d, body: %s", host, recorder.Code, recorder.Body.String())
		}
	}

	// A daemon told to listen on a name answers to that name.
	f.configure(func(cfg *config.Config) { cfg.Web.Listen = "anvil.lan:8484" })
	if recorder := f.do(call{method: http.MethodGet, path: "/api/v1/status", host: "anvil.lan:8484"}); recorder.Code != http.StatusOK {
		t.Errorf("listen host: status = %d, body: %s", recorder.Code, recorder.Body.String())
	}

	// With a password the session cookie is the defence, and any name works.
	f = newFixture(t, "open sesame", nil)
	wantError(t, f.do(call{method: http.MethodGet, path: "/api/v1/status", host: "nas.example"}), http.StatusUnauthorized, CodeUnauthenticated)
}

func TestErrorShapes(t *testing.T) {
	f := newFixture(t, "", nil)
	seeded := f.defaultFlow()
	f.writeMedia("film.mkv")
	f.mediaLibrary("movies", seeded.ID)

	// Routes that do not exist answer in JSON, also for a known path asked
	// for with a method it does not have.
	wantError(t, f.get("/api/v1/nope"), http.StatusNotFound, CodeNotFound)
	wantError(t, f.get("/api/nope"), http.StatusNotFound, CodeNotFound)
	wantError(t, f.get("/api"), http.StatusNotFound, CodeNotFound)
	wantError(t, f.send(http.MethodPatch, "/api/v1/flows/1", `{}`), http.StatusNotFound, CodeNotFound)
	wantError(t, f.send(http.MethodPut, "/api/v1/status", `{}`), http.StatusNotFound, CodeNotFound)

	// Missing things.
	wantError(t, f.get("/api/v1/flows/999"), http.StatusNotFound, CodeNotFound)
	wantError(t, f.get("/api/v1/flows/abc"), http.StatusNotFound, CodeNotFound)
	wantError(t, f.get("/api/v1/libraries/999"), http.StatusNotFound, CodeNotFound)
	wantError(t, f.get("/api/v1/libraries/ghost"), http.StatusNotFound, CodeNotFound)
	wantError(t, f.get("/api/v1/libraries/999/files"), http.StatusNotFound, CodeNotFound)
	wantError(t, f.send(http.MethodPost, "/api/v1/libraries/999/scan", nil), http.StatusNotFound, CodeNotFound)
	wantError(t, f.send(http.MethodDelete, "/api/v1/libraries/999", nil), http.StatusNotFound, CodeNotFound)
	wantError(t, f.get("/api/v1/jobs/999"), http.StatusNotFound, CodeNotFound)
	wantError(t, f.get("/api/v1/jobs?library=ghost"), http.StatusNotFound, CodeNotFound)
	wantError(t, f.send(http.MethodDelete, "/api/v1/arrs/ghost", nil), http.StatusNotFound, CodeNotFound)
	wantError(t, f.send(http.MethodDelete, "/api/v1/flows/999", nil), http.StatusNotFound, CodeNotFound)

	// Malformed requests.
	wantError(t, f.send(http.MethodPost, "/api/v1/flows", `{"name":"x","graph":{"nodes":[],"edges":[]},"colour":"red"}`), http.StatusBadRequest, CodeInvalid)
	wantError(t, f.send(http.MethodPost, "/api/v1/flows", `{"name":`), http.StatusBadRequest, CodeInvalid)
	wantError(t, f.send(http.MethodPost, "/api/v1/flows", nil), http.StatusBadRequest, CodeInvalid)
	wantError(t, f.send(http.MethodPost, "/api/v1/flows", `{"name":"x"} {"name":"y"}`), http.StatusBadRequest, CodeInvalid)
	wantError(t, f.send(http.MethodPost, "/api/v1/flows", fmt.Sprintf(`{"name":%q}`, strings.Repeat("x", maxBodyBytes))), http.StatusRequestEntityTooLarge, CodeInvalid)
	wantError(t, f.get("/api/v1/jobs?limit=-1"), http.StatusBadRequest, CodeInvalid)
	wantError(t, f.get("/api/v1/jobs?state=sleeping"), http.StatusBadRequest, CodeInvalid)
	moviesPath := f.libraryPath("movies")
	wantError(t, f.get(moviesPath+"/files?status=odd"), http.StatusBadRequest, CodeInvalid)
	wantError(t, f.get(moviesPath+"/files?sort=colour"), http.StatusBadRequest, CodeInvalid)
	wantError(t, f.get("/api/v1/fs?path=relative"), http.StatusBadRequest, CodeInvalid)
	wantError(t, f.get("/api/v1/fs?path="+filepath.Join(f.media, "gone")), http.StatusBadRequest, CodeInvalid)
	wantError(t, f.send(http.MethodPost, "/api/v1/jobs/cancel", JobActionRequest{}), http.StatusBadRequest, CodeInvalid)
	wantError(t, f.send(http.MethodPost, "/api/v1/jobs/retry", JobActionRequest{States: []string{"running"}}), http.StatusBadRequest, CodeInvalid)
	wantError(t, f.send(http.MethodPost, moviesPath+"/requeue", RequeueRequest{}), http.StatusBadRequest, CodeInvalid)

	// A flow with error issues is a 422 that lists them.
	broken := flow.Graph{Nodes: []flow.Node{{ID: "in", Type: "input"}}, Edges: []flow.Edge{}}
	invalid := wantError(t, f.send(http.MethodPost, "/api/v1/flows", FlowWrite{Name: "Broken", Graph: broken}), http.StatusUnprocessableEntity, CodeInvalidFlow)
	if len(invalid.Issues) == 0 {
		t.Fatalf("invalid flow = %+v, want its issues", invalid)
	}
	if named := wantError(t, f.send(http.MethodPost, "/api/v1/flows", FlowWrite{Name: "  ", Graph: skipHEVC()}), http.StatusBadRequest, CodeInvalid); named.Field != "name" {
		t.Fatalf("flow without a name = %+v", named)
	}

	// Conflicts: a taken name, which names its field on a create and on a
	// rename alike, and a stale revision, which names none. The field is how
	// the editor tells the two apart.
	if taken := wantError(t, f.send(http.MethodPost, "/api/v1/flows", FlowWrite{Name: seeded.Name, Graph: skipHEVC()}), http.StatusConflict, CodeConflict); taken.Field != "name" {
		t.Fatalf("taken flow name on create = %+v, want field name", taken)
	}
	flowPath := fmt.Sprintf("/api/v1/flows/%d", seeded.ID)
	want[Flow](t, f.send(http.MethodPut, flowPath, FlowWrite{Name: seeded.Name, Graph: skipHEVC(), Revision: seeded.Revision}), http.StatusOK)
	stale := wantError(t, f.send(http.MethodPut, flowPath, FlowWrite{Name: seeded.Name, Graph: skipHEVC(), Revision: seeded.Revision}), http.StatusConflict, CodeConflict)
	if !strings.Contains(stale.Message, "Reload") || stale.Field != "" {
		t.Fatalf("stale revision = %+v, want it to say what to do and to name no field", stale)
	}
	other := want[Flow](t, f.send(http.MethodPost, "/api/v1/flows", FlowWrite{Name: "Other", Graph: skipHEVC()}), http.StatusCreated)
	nameClash := wantError(t, f.send(http.MethodPut, fmt.Sprintf("/api/v1/flows/%d", other.ID), FlowWrite{Name: seeded.Name, Graph: skipHEVC(), Revision: other.Revision}), http.StatusConflict, CodeConflict)
	if nameClash.Field != "name" || !strings.Contains(nameClash.Message, seeded.Name) {
		t.Fatalf("taken flow name on rename = %+v, want field name and the name", nameClash)
	}
	wantNoContent(t, f.send(http.MethodDelete, fmt.Sprintf("/api/v1/flows/%d", other.ID), nil))

	// Library validation names the field at fault.
	library := func(change func(*LibraryWrite)) LibraryWrite {
		write := LibraryWrite{Name: "shows", Path: filepath.Join(filepath.Dir(f.media), "shows"), FlowID: seeded.ID}
		change(&write)
		return write
	}
	for field, write := range map[string]LibraryWrite{
		"name":              library(func(w *LibraryWrite) { w.Name = "   " }),
		"path":              library(func(w *LibraryWrite) { w.Path = "relative/path" }),
		"flow_id":           library(func(w *LibraryWrite) { w.FlowID = 999 }),
		"arr":               library(func(w *LibraryWrite) { w.Arr = "ghost" }),
		"scan_interval":     library(func(w *LibraryWrite) { w.ScanInterval = "soon" }),
		"concurrency_limit": library(func(w *LibraryWrite) { w.ConcurrencyLimit = -1 }),
		"rule_fallback":     library(func(w *LibraryWrite) { w.RuleFallback = "maybe" }),
		"rules.0.value":     library(func(w *LibraryWrite) { w.Rules = []Rule{{Action: "deny", Field: "size", Op: "lt", Value: "200"}} }),
		"rules.1.op": library(func(w *LibraryWrite) {
			w.Rules = []Rule{{Action: "allow", Field: "path", Op: "matches", Value: "**"}, {Action: "deny", Field: "size", Op: "is", Value: "1 GB"}}
		}),
		"stable_for":        library(func(w *LibraryWrite) { w.StableFor = "-5s" }),
		"package_mode":      library(func(w *LibraryWrite) { w.PackageMode = "bundle" }),
		"ignorable_globs.0": library(func(w *LibraryWrite) { w.IgnorableGlobs = []string{"[a-"} }),
	} {
		refused := wantError(t, f.send(http.MethodPost, "/api/v1/libraries", write), http.StatusBadRequest, CodeInvalid)
		if refused.Field != field {
			t.Errorf("library with a bad %s: field = %q, message %q", field, refused.Field, refused.Message)
		}
	}

	// Library roots must not contain each other, in either direction.
	nested := wantError(t, f.send(http.MethodPost, "/api/v1/libraries", library(func(w *LibraryWrite) { w.Path = filepath.Join(f.media, "nested") })), http.StatusBadRequest, CodeInvalid)
	if nested.Field != "path" || !strings.Contains(nested.Message, "movies") {
		t.Errorf("overlapping path: %+v, want it to name the other library", nested)
	}
	if parent := wantError(t, f.send(http.MethodPost, "/api/v1/libraries", library(func(w *LibraryWrite) { w.Path = filepath.Dir(f.media) })), http.StatusBadRequest, CodeInvalid); parent.Field != "path" {
		t.Errorf("a root above another library: %+v", parent)
	}
	// Nor may it overlap the daemon's temp_dir, which holds its own files.
	tempDir := f.config().Daemon.TempDir
	if refused := wantError(t, f.send(http.MethodPost, "/api/v1/libraries", library(func(w *LibraryWrite) { w.Path = filepath.Join(tempDir, "samples") })), http.StatusBadRequest, CodeInvalid); refused.Field != "path" || !strings.Contains(refused.Message, "daemon.temp_dir") {
		t.Errorf("path overlapping temp_dir: %+v, want it to name daemon.temp_dir", refused)
	}
	// A move output may not publish into a library folder or temp_dir, and
	// a library may not take a folder a flow moves results to.
	for _, test := range []struct{ folder, names string }{
		{filepath.Join(f.media, "import"), "movies"},
		{tempDir, "daemon.temp_dir"},
	} {
		refused := wantError(t, f.send(http.MethodPost, "/api/v1/flows", FlowWrite{Name: "Into " + test.names, Graph: moveTo(test.folder)}), http.StatusUnprocessableEntity, CodeInvalidFlow)
		if len(refused.Issues) != 1 || refused.Issues[0].NodeID != "move" || refused.Issues[0].Field != "destination" || !strings.Contains(refused.Issues[0].Message, test.names) {
			t.Errorf("move into %s: %+v, want one issue on the destination naming %s", test.folder, refused, test.names)
		}
	}
	importFolder := filepath.Join(filepath.Dir(f.media), "import")
	moves := want[Flow](t, f.send(http.MethodPost, "/api/v1/flows", FlowWrite{Name: "Hand off", Graph: moveTo(importFolder)}), http.StatusCreated)
	if refused := wantError(t, f.send(http.MethodPost, "/api/v1/libraries", library(func(w *LibraryWrite) { w.Path = filepath.Join(importFolder, "tv") })), http.StatusBadRequest, CodeInvalid); refused.Field != "path" || !strings.Contains(refused.Message, importFolder) {
		t.Errorf("library inside a move destination: %+v, want it to name the folder", refused)
	}
	wantNoContent(t, f.send(http.MethodDelete, fmt.Sprintf("/api/v1/flows/%d", moves.ID), nil))
	// A library the anvil.toml import paused over its folders can be edited
	// while it stays paused, and resumed only once they are fixed.
	misplaced := config.LibraryConfig{Name: "scratch", Path: filepath.Join(tempDir, "scratch"), FlowID: seeded.ID, Paused: true}.WithDefaults()
	createdScratch, err := f.state.CreateLibrary(context.Background(), misplaced, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	scratchPath := fmt.Sprintf("/api/v1/libraries/%d", createdScratch.ID)
	imported := want[Library](t, f.get(scratchPath), http.StatusOK).LibraryWrite
	imported.Priority = 3
	want[Library](t, f.send(http.MethodPut, scratchPath, imported), http.StatusOK)
	imported.Paused = false
	if refused := wantError(t, f.send(http.MethodPut, scratchPath, imported), http.StatusBadRequest, CodeInvalid); refused.Field != "path" {
		t.Errorf("resuming a library inside temp_dir = %+v, want field path", refused)
	}
	imported.Path = filepath.Join(filepath.Dir(f.media), "scratch")
	want[Library](t, f.send(http.MethodPut, scratchPath, imported), http.StatusOK)
	wantNoContent(t, f.send(http.MethodDelete, scratchPath, nil))

	if taken := wantError(t, f.send(http.MethodPost, "/api/v1/libraries", LibraryWrite{Name: "Movies", Path: "/srv/other", FlowID: seeded.ID}), http.StatusConflict, CodeConflict); taken.Field != "name" {
		t.Errorf("taken library name = %+v, want field name", taken)
	}

	// Libraries can carry free-form names and be renamed in place while keeping
	// their ID, and renaming onto another library's name is rejected.
	showsFolder := filepath.Join(filepath.Dir(f.media), "shows")
	showsLib := want[Library](t, f.send(http.MethodPost, "/api/v1/libraries", LibraryWrite{Name: "TV Shows (4K)", Path: showsFolder, FlowID: seeded.ID}), http.StatusCreated)
	current := want[Library](t, f.get(moviesPath), http.StatusOK).LibraryWrite
	clash := current
	clash.Name = "tv shows (4k)"
	if refused := wantError(t, f.send(http.MethodPut, moviesPath, clash), http.StatusConflict, CodeConflict); refused.Field != "name" {
		t.Errorf("rename clash = %+v, want field name", refused)
	}
	renamed := current
	renamed.Name = "Films & Cinema"
	gotRenamed := want[Library](t, f.send(http.MethodPut, moviesPath, renamed), http.StatusOK)
	if gotRenamed.Name != "Films & Cinema" {
		t.Fatalf("renamed = %+v", gotRenamed)
	}
	// Restore "movies" for the rest of the test and drop the extra library.
	renamed.Name = "movies"
	want[Library](t, f.send(http.MethodPut, moviesPath, renamed), http.StatusOK)
	wantNoContent(t, f.send(http.MethodDelete, fmt.Sprintf("/api/v1/libraries/%d", showsLib.ID), nil))

	// Arr connections.
	for field, write := range map[string]ArrWrite{
		"name":     {Name: "my arr", Type: "radarr", BaseURL: "http://localhost:7878", APIKey: pointer("k")},
		"type":     {Name: "arr", Type: "lidarr", BaseURL: "http://localhost:7878", APIKey: pointer("k")},
		"base_url": {Name: "arr", Type: "radarr", BaseURL: "localhost:7878", APIKey: pointer("k")},
		"api_key":  {Name: "arr", Type: "radarr", BaseURL: "http://localhost:7878"},
	} {
		if refused := wantError(t, f.send(http.MethodPost, "/api/v1/arrs", write), http.StatusBadRequest, CodeInvalid); refused.Field != field {
			t.Errorf("arr with a bad %s: field = %q, message %q", field, refused.Field, refused.Message)
		}
	}
	want[Arr](t, f.send(http.MethodPost, "/api/v1/arrs", ArrWrite{Name: "arr", Type: "radarr", BaseURL: "http://localhost:7878", APIKey: pointer("k")}), http.StatusCreated)
	if taken := wantError(t, f.send(http.MethodPost, "/api/v1/arrs", ArrWrite{Name: "arr", Type: "sonarr", BaseURL: "http://localhost:8989", APIKey: pointer("k")}), http.StatusConflict, CodeConflict); taken.Field != "name" {
		t.Errorf("taken Arr name = %+v, want field name", taken)
	}
}

func TestPanicBecomesAnInternalError(t *testing.T) {
	f := newFixture(t, "", nil)
	// Without a job service the status route dereferences nil.
	f.server.Jobs = nil
	f.handler = f.server.Handler()
	wantError(t, f.get("/api/v1/status"), http.StatusInternalServerError, CodeInternal)
	// The server is still there afterwards.
	want[Settings](t, f.get("/api/v1/settings"), http.StatusOK)
}

func TestSecurityHeadersOnEveryAnswer(t *testing.T) {
	f := newFixture(t, "", testUI())
	for _, path := range []string{"/", "/flows/3", "/assets/app-1a2b.js", "/api/v1/status", "/api/v1/nope"} {
		header := f.get(path).Header()
		for name, value := range map[string]string{
			"X-Content-Type-Options": "nosniff",
			"Referrer-Policy":        "no-referrer",
			"X-Frame-Options":        "DENY",
		} {
			if header.Get(name) != value {
				t.Errorf("GET %s: %s = %q, want %q", path, name, header.Get(name), value)
			}
		}
		if policy := header.Get("Content-Security-Policy"); !strings.Contains(policy, "default-src 'self'") || !strings.Contains(policy, "frame-ancestors 'none'") {
			t.Errorf("GET %s: Content-Security-Policy = %q", path, policy)
		}
	}
	if recorder := f.get("/api/v1/status"); recorder.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("API Cache-Control = %q, want no-store", recorder.Header().Get("Cache-Control"))
	}
}

// themeScript is the kind of inline script a built index.html carries.
const themeScript = `document.documentElement.dataset.theme = localStorage.getItem("theme") || "dark";`

const builtIndex = `<!doctype html><html><head><base href="/" /><meta property="csp-nonce"><script>` + themeScript + `</script><script type="module" src="/assets/app-1a2b.js"></script></head><body><div id="root"></div></body></html>`

func testUI() fstest.MapFS {
	return fstest.MapFS{
		"index.html":           {Data: []byte(builtIndex)},
		"assets/app-1a2b.js":   {Data: []byte(`console.log("anvil")`)},
		"favicon.svg":          {Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)},
		"manifest.webmanifest": {Data: []byte(`{"name":"anvil"}`)},
	}
}

func TestStaticUI(t *testing.T) {
	f := newFixture(t, "", testUI())

	// The page itself, and every client-side route, is index.html and is
	// revalidated on each load.
	for _, path := range []string{"/", "/flows/3", "/libraries/movies/files", "/does/not/exist"} {
		recorder := f.get(path)
		if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `<div id="root">`) {
			t.Fatalf("GET %s = %d %s, want index.html", path, recorder.Code, recorder.Body.String())
		}
		if got := recorder.Header().Get("Cache-Control"); got != "no-cache" {
			t.Errorf("GET %s: Cache-Control = %q, want no-cache", path, got)
		}
		if got := recorder.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/html") {
			t.Errorf("GET %s: Content-Type = %q", path, got)
		}
	}

	asset := f.get("/assets/app-1a2b.js")
	if asset.Code != http.StatusOK || asset.Body.String() != `console.log("anvil")` {
		t.Fatalf("asset = %d %s", asset.Code, asset.Body.String())
	}
	if got := asset.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Errorf("asset Cache-Control = %q", got)
	}
	if got := asset.Header().Get("Content-Type"); !strings.Contains(got, "javascript") {
		t.Errorf("asset Content-Type = %q", got)
	}
	// A missing build file is a 404, never the page: a browser would try to
	// run the HTML as a script.
	if missing := f.get("/assets/gone-9z.js"); missing.Code != http.StatusNotFound || strings.Contains(missing.Body.String(), "<div") {
		t.Fatalf("missing asset = %d %s", missing.Code, missing.Body.String())
	}
	if icon := f.get("/favicon.svg"); icon.Code != http.StatusOK || !strings.Contains(icon.Header().Get("Content-Type"), "svg") {
		t.Fatalf("favicon = %d %q", icon.Code, icon.Header().Get("Content-Type"))
	}
	if manifest := f.get("/manifest.webmanifest"); manifest.Code != http.StatusOK || manifest.Header().Get("Content-Type") != "application/manifest+json" {
		t.Fatalf("manifest = %d %q", manifest.Code, manifest.Header().Get("Content-Type"))
	}
	// The API never falls back to the page.
	wantError(t, f.get("/api/v1/flows/3/nope"), http.StatusNotFound, CodeNotFound)
	if recorder := f.send(http.MethodPost, "/flows/3", `{}`); recorder.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST to a page = %d, want 405", recorder.Code)
	}

	// The inline script of the built page is allowed by its hash, and nothing
	// else inline is.
	policy := f.get("/").Header().Get("Content-Security-Policy")
	for _, directive := range strings.Split(policy, "; ") {
		if !strings.HasPrefix(directive, "script-src ") {
			continue
		}
		if !strings.HasPrefix(directive, "script-src 'self' 'sha256-") || strings.Contains(directive, "unsafe") || strings.Count(directive, "'sha256-") != 1 {
			t.Fatalf("script-src = %q, want the one inline script allowed by its hash and nothing else inline", directive)
		}
	}
	if !strings.Contains(policy, "style-src 'self';") || !strings.Contains(policy, "style-src-attr 'unsafe-inline'") {
		t.Fatalf("Content-Security-Policy = %q, want inline style attributes and no inline style elements", policy)
	}

	// The page is served exactly as it was built.
	page := f.get("/")
	if body := page.Body.String(); body != builtIndex {
		t.Fatalf("index.html = %s, want it served as built", body)
	}
	revalidated := f.do(call{method: http.MethodGet, path: "/flows/3", header: map[string]string{"If-None-Match": page.Header().Get("ETag")}})
	if page.Header().Get("ETag") == "" || revalidated.Code != http.StatusNotModified || revalidated.Body.Len() != 0 {
		t.Fatalf("revalidating the page = %d with %d bytes, want 304 and none", revalidated.Code, revalidated.Body.Len())
	}
}

func TestUIAndAPIUnderABasePath(t *testing.T) {
	f := newFixture(t, "open sesame", testUI())
	f.server.BasePath = "/tools/anvil"
	f.handler = f.server.Handler()

	// The page names the base, and nothing else in it changes, so the hash
	// of its inline script still holds.
	page := f.get("/tools/anvil/flows/3")
	if page.Code != http.StatusOK || page.Body.String() != strings.Replace(builtIndex, `<base href="/"`, `<base href="/tools/anvil/"`, 1) {
		t.Fatalf("GET under the base = %d %s, want the page with its base rewritten", page.Code, page.Body.String())
	}
	if asset := f.get("/tools/anvil/assets/app-1a2b.js"); asset.Code != http.StatusOK || asset.Body.String() != `console.log("anvil")` {
		t.Fatalf("asset under the base = %d %s", asset.Code, asset.Body.String())
	}

	// The base without its slash goes to the page, keeping the query.
	redirect := f.get("/tools/anvil?x=1")
	if redirect.Code != http.StatusPermanentRedirect || redirect.Header().Get("Location") != "/tools/anvil/?x=1" {
		t.Fatalf("GET the bare base = %d %q, want a redirect to the base with a slash", redirect.Code, redirect.Header().Get("Location"))
	}
	// Outside the base is not the daemon's, and neither is a path that only
	// starts with the same letters.
	for _, path := range []string{"/", "/api/v1/status", "/tools/anvilx/", "/tools"} {
		if recorder := f.get(path); recorder.Code != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 404 outside the base", path, recorder.Code)
		}
	}

	// The API is under the base, guarded as ever, and the session cookie is
	// scoped to the base.
	wantError(t, f.get("/tools/anvil/api/v1/status"), http.StatusUnauthorized, CodeUnauthenticated)
	signedIn := f.send(http.MethodPost, "/tools/anvil/api/v1/session", LoginRequest{Password: "open sesame"})
	want[Session](t, signedIn, http.StatusOK)
	cookies := signedIn.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Path != "/tools/anvil/" {
		t.Fatalf("cookies = %+v, want one scoped to /tools/anvil/", cookies)
	}
	f.cookie = cookies[0]
	want[Status](t, f.get("/tools/anvil/api/v1/status"), http.StatusOK)
	wantError(t, f.get("/tools/anvil/api/v1/nope"), http.StatusNotFound, CodeNotFound)
}

// The daemon rewrites the <base href="/"> of the built page to serve it under
// web.base_path, and the frontend resolves its files, routes, and API against
// it.
func TestTheFrontendPageNamesTheRootAsItsBase(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "..", "web", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(source, rootBase) {
		t.Fatal("web/index.html has no <base href=\"/\">; the daemon could not serve it under web.base_path")
	}
}

// The policy above blocks the <style> elements the UI kit writes by default.
// The page the frontend is built from has to tell the kit to construct its
// sheets instead; the daemon no longer adds that tag itself.
func TestTheFrontendPageAsksForConstructedStyles(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "..", "web", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`<meta property="csp-nonce"\s*/?>`).Match(source) {
		t.Fatal("web/index.html has no <meta property=\"csp-nonce\"> without a nonce; the UI kit would write <style> elements the Content-Security-Policy blocks")
	}
}

func TestWithoutABuildThePageSaysSo(t *testing.T) {
	f := newFixture(t, "", nil)
	for _, path := range []string{"/", "/flows/3"} {
		recorder := f.get(path)
		if recorder.Code != http.StatusOK || !strings.HasPrefix(recorder.Header().Get("Content-Type"), "text/plain") ||
			!strings.Contains(recorder.Body.String(), "built without the web UI") {
			t.Fatalf("GET %s = %d %q %s", path, recorder.Code, recorder.Header().Get("Content-Type"), recorder.Body.String())
		}
	}
	// The API works all the same.
	want[Status](t, f.get("/api/v1/status"), http.StatusOK)
	if policy := f.get("/").Header().Get("Content-Security-Policy"); !strings.Contains(policy, "script-src 'self';") {
		t.Fatalf("Content-Security-Policy = %q", policy)
	}
}

func TestLibraryRenameAndDisableLifecycle(t *testing.T) {
	f := newFixture(t, "", nil)
	filmPath := filepath.Join(f.media, "film.mkv")
	if err := os.WriteFile(filmPath, make([]byte, 1024), 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filmPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	seeded := f.defaultFlow()

	// Create with a free-form name containing spaces and punctuation.
	created := want[Library](t, f.send(http.MethodPost, "/api/v1/libraries", LibraryWrite{
		Name:   "Feature Films (4K)",
		Path:   f.media,
		FlowID: seeded.ID,
	}), http.StatusCreated)
	if created.ID <= 0 || created.Name != "Feature Films (4K)" || created.Disabled {
		t.Fatalf("created = %+v", created)
	}
	libPath := fmt.Sprintf("/api/v1/libraries/%d", created.ID)

	// Rename + disable via PUT on the stable numeric id.
	updated := want[Library](t, f.send(http.MethodPut, libPath, LibraryWrite{
		Name:     "Cinema Archive",
		Path:     f.media,
		FlowID:   seeded.ID,
		Disabled: true,
	}), http.StatusOK)
	if updated.ID != created.ID || updated.Name != "Cinema Archive" || !updated.Disabled {
		t.Fatalf("updated = %+v", updated)
	}

	// Disabled libraries refuse scans and requeues with 409 Conflict.
	wantError(t, f.send(http.MethodPost, libPath+"/scan", nil), http.StatusConflict, CodeConflict)
	wantError(t, f.send(http.MethodPost, libPath+"/requeue", RequeueRequest{Paths: []string{"film.mkv"}}), http.StatusConflict, CodeConflict)

	// Re-enabling allows scanning again under the renamed library.
	enabled := want[Library](t, f.send(http.MethodPut, libPath, LibraryWrite{
		Name:     "Cinema Archive",
		Path:     f.media,
		FlowID:   seeded.ID,
		Disabled: false,
	}), http.StatusOK)
	if enabled.Disabled {
		t.Fatalf("enabled = %+v, want disabled=false", enabled)
	}
	scan := want[ScanResult](t, f.send(http.MethodPost, libPath+"/scan", nil), http.StatusOK)
	if scan.EnqueuedJobs != 1 {
		t.Fatalf("scan after re-enable = %+v, want 1 enqueued job", scan)
	}
}
