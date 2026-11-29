package webapi

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/zekurio/anvil/pkg/config"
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
