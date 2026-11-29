package webapi

import (
	"net/http"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/zekurio/anvil/pkg/config"
)

// Inside the media roots, a folder that does not exist is an error, as it is
// without roots, and not a listing of the roots.
func TestListingAMissingFolderInsideMediaRootsIsAnError(t *testing.T) {
	f := newFixture(t, "", nil)
	f.configure(func(cfg *config.Config) { cfg.Daemon.MediaRoots = []string{f.media} })
	problem := wantError(t, f.get("/api/v1/fs?path="+url.QueryEscape(filepath.Join(f.media, "gone"))), http.StatusBadRequest, CodeInvalid)
	if problem.Field != "path" {
		t.Fatalf("error = %+v, want the path named", problem)
	}
	// Surrounding blanks are not part of the path.
	listing := want[Directory](t, f.get("/api/v1/fs?path="+url.QueryEscape("  "+f.media+" ")), http.StatusOK)
	if listing.Path != f.media {
		t.Fatalf("listing = %+v, want %s", listing, f.media)
	}
}

// Roots that end in the same folder name are listed by their whole path.
func TestMediaRootsWithTheSameNameAreToldApart(t *testing.T) {
	first := filepath.Join(t.TempDir(), "media")
	second := filepath.Join(t.TempDir(), "media")
	other := filepath.Join(t.TempDir(), "films")
	listing := mediaRootListing([]string{first, second, other})
	names := map[string]string{}
	for _, entry := range listing.Entries {
		names[entry.Path] = entry.Name
	}
	if names[first] != first || names[second] != second || names[other] != "films" {
		t.Fatalf("names = %+v", names)
	}
}
