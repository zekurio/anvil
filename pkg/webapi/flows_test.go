package webapi

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/zekurio/anvil/pkg/config"
	"github.com/zekurio/anvil/pkg/flow"
)

// A stale edit is a conflict, even when what it would save is also invalid:
// the newer revision may already be what the operator wanted.
func TestStaleFlowEditIsAConflictBeforeItsMoveTargetsAreChecked(t *testing.T) {
	f := newFixture(t, "", nil)
	handoff, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	saved := want[Flow](t, f.send(http.MethodPost, "/api/v1/flows", FlowWrite{Name: "Hand off", Graph: moveTo(handoff)}), http.StatusCreated)
	f.mediaLibrary("movies", saved.ID)
	path := fmt.Sprintf("/api/v1/flows/%d", saved.ID)
	// Into the library folder, which no move may target.
	stale := FlowWrite{Name: saved.Name, Graph: moveTo(f.media), Revision: saved.Revision - 1}
	wantError(t, f.send(http.MethodPut, path, stale), http.StatusConflict, CodeConflict)
	stale.Revision = saved.Revision
	wantError(t, f.send(http.MethodPut, path, stale), http.StatusUnprocessableEntity, CodeInvalidFlow)
}

// A copy of a flow whose name already fills the limit still has a name a
// save accepts, and each further copy gets its own.
func TestDuplicateFlowKeepsTheNameWithinTheLimit(t *testing.T) {
	f := newFixture(t, "", nil)
	long := strings.Repeat("ä", maxFlowNameLength)
	source := want[Flow](t, f.send(http.MethodPost, "/api/v1/flows", FlowWrite{Name: long, Graph: skipHEVC()}), http.StatusCreated)
	path := fmt.Sprintf("/api/v1/flows/%d/duplicate", source.ID)
	first := want[Flow](t, f.send(http.MethodPost, path, nil), http.StatusCreated)
	second := want[Flow](t, f.send(http.MethodPost, path, nil), http.StatusCreated)
	for _, copied := range []Flow{first, second} {
		if utf8.RuneCountInString(copied.Name) > maxFlowNameLength {
			t.Fatalf("copy name %q has %d characters", copied.Name, utf8.RuneCountInString(copied.Name))
		}
		edit := FlowWrite{Name: copied.Name, Graph: copied.Graph, Revision: copied.Revision}
		want[Flow](t, f.send(http.MethodPut, fmt.Sprintf("/api/v1/flows/%d", copied.ID), edit), http.StatusOK)
	}
	if !strings.HasSuffix(first.Name, " copy") || !strings.HasSuffix(second.Name, " copy 2") {
		t.Fatalf("copies = %q, %q", first.Name, second.Name)
	}
}

// A copy is checked as a new flow is: one whose move destination now lies
// outside the media roots is not duplicated.
func TestDuplicateFlowChecksItsMoveTargets(t *testing.T) {
	f := newFixture(t, "", nil)
	handoff, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source := want[Flow](t, f.send(http.MethodPost, "/api/v1/flows", FlowWrite{Name: "Hand off", Graph: moveTo(handoff)}), http.StatusCreated)
	f.configure(func(cfg *config.Config) { cfg.Daemon.MediaRoots = []string{f.media} })
	wantError(t, f.send(http.MethodPost, fmt.Sprintf("/api/v1/flows/%d/duplicate", source.ID), nil), http.StatusUnprocessableEntity, CodeInvalidFlow)
}

// A move destination inside the media roots may be named before it exists,
// but a link inside the roots does not lead out of them.
func TestMoveDestinationInsideMediaRootsNeedNotExist(t *testing.T) {
	f := newFixture(t, "", nil)
	f.configure(func(cfg *config.Config) { cfg.Daemon.MediaRoots = []string{f.media} })
	later := filepath.Join(f.media, "handoff", "later")
	want[Flow](t, f.send(http.MethodPost, "/api/v1/flows", FlowWrite{Name: "Later", Graph: moveTo(later)}), http.StatusCreated)

	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(f.media, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "gone"), filepath.Join(f.media, "dangling")); err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{
		filepath.Join(f.media, "escape", "new"),
		filepath.Join(f.media, "dangling"),
		filepath.Join(f.media, "dangling", "new"),
		filepath.Join(outside, "new"),
	} {
		wantError(t, f.send(http.MethodPost, "/api/v1/flows", FlowWrite{Name: "Out", Graph: moveTo(folder)}), http.StatusUnprocessableEntity, CodeInvalidFlow)
	}
}

// Adding or removing subtitles.embed_files on a flow refreshes the daemon's
// runtime snapshot so assigned libraries immediately toggle subtitle-file
// scanning without a restart or SIGHUP; unrelated edits skip the refresh.
func TestUpdateFlowRefreshesRuntimeWhenSubtitleEmbeddingChanges(t *testing.T) {
	f := newFixture(t, "", nil)
	refreshes := 0
	realRefresh := f.server.Refresh
	f.server.Refresh = func(ctx context.Context) error {
		refreshes++
		return realRefresh(ctx)
	}
	saved := want[Flow](t, f.send(http.MethodPost, "/api/v1/flows", FlowWrite{Name: "Embed toggle", Graph: flow.Default()}), http.StatusCreated)
	f.mediaLibrary("movies", saved.ID)
	if f.config().Libraries["movies"].EmbedsSubtitleFiles {
		t.Fatal("EmbedsSubtitleFiles = true before adding subtitles.embed_files")
	}
	refreshes = 0
	path := fmt.Sprintf("/api/v1/flows/%d", saved.ID)

	// An edit that does not change EmbedsSubtitleFiles skips refresh.
	renamed := want[Flow](t, f.send(http.MethodPut, path, FlowWrite{Name: "Embed toggle v2", Graph: saved.Graph, Revision: saved.Revision}), http.StatusOK)
	if refreshes != 0 {
		t.Fatalf("refreshes = %d on unrelated flow edit, want 0", refreshes)
	}

	// Adding subtitles.embed_files refreshes the snapshot.
	withSubs := flow.Graph{
		Nodes: []flow.Node{
			{ID: "in", Type: "input"},
			{ID: "subs", Type: "subtitles.embed_files"},
			{ID: "out", Type: "output.replace"},
		},
		Edges: []flow.Edge{{From: "in", To: "subs"}, {From: "subs", To: "out"}},
	}
	enabled := want[Flow](t, f.send(http.MethodPut, path, FlowWrite{Name: renamed.Name, Graph: withSubs, Revision: renamed.Revision}), http.StatusOK)
	if refreshes != 1 || !f.config().Libraries["movies"].EmbedsSubtitleFiles {
		t.Fatalf("after enabling: refreshes = %d, EmbedsSubtitleFiles = %v; want 1, true", refreshes, f.config().Libraries["movies"].EmbedsSubtitleFiles)
	}

	// Removing subtitles.embed_files refreshes the snapshot back to false.
	want[Flow](t, f.send(http.MethodPut, path, FlowWrite{Name: enabled.Name, Graph: flow.Default(), Revision: enabled.Revision}), http.StatusOK)
	if refreshes != 2 || f.config().Libraries["movies"].EmbedsSubtitleFiles {
		t.Fatalf("after disabling: refreshes = %d, EmbedsSubtitleFiles = %v; want 2, false", refreshes, f.config().Libraries["movies"].EmbedsSubtitleFiles)
	}
}
