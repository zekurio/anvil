package scanner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/zekurio/anvil/pkg/config"
)

func TestDiscoverCandidatesSkipsHardlinks(t *testing.T) {
	original := filepath.Join(t.TempDir(), "episode.mkv")
	if err := os.WriteFile(original, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.Link(original, filepath.Join(root, "episode.mkv")); err != nil {
		t.Fatal(err)
	}

	candidates, _, skipped, err := discoverCandidates(context.Background(), root, config.LibraryConfig{}, &CompletionTracker{})
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 0 || skipped != 1 {
		t.Fatalf("candidates=%d skipped=%d, want 0 and 1", len(candidates), skipped)
	}
}

// A library path may be a symlink to the folder that holds the media. The walk
// has to follow that top-level link, while nested symlinks stay entries and
// are never scanned.
func TestDiscoverCandidatesFollowsSymlinkedLibraryRoot(t *testing.T) {
	target := t.TempDir()
	for _, rel := range []string{"film.mkv", "show/episode.mkv"} {
		path := filepath.Join(target, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("video"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "hidden.mkv"), []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(target, "linked")); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "library")
	if err := os.Symlink(target, root); err != nil {
		t.Fatal(err)
	}

	candidates, _, _, err := discoverCandidates(context.Background(), root, config.LibraryConfig{}, &CompletionTracker{})
	if err != nil {
		t.Fatal(err)
	}
	found := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		found = append(found, candidate.libraryRelativePath)
		want := filepath.Join(root, filepath.FromSlash(candidate.libraryRelativePath))
		if candidate.absolutePath != want {
			t.Errorf("candidate %q absolute path = %q, want %q", candidate.libraryRelativePath, candidate.absolutePath, want)
		}
	}
	slices.Sort(found)
	if want := []string{"film.mkv", "show/episode.mkv"}; !slices.Equal(found, want) {
		t.Fatalf("candidates = %v, want %v", found, want)
	}

	scoped, _, _, err := discoverPaths(context.Background(), root, config.LibraryConfig{}, nil, []string{"show"})
	if err != nil {
		t.Fatal(err)
	}
	if len(scoped) != 1 || scoped[0].libraryRelativePath != "show/episode.mkv" {
		t.Fatalf("scoped candidates = %+v, want show/episode.mkv", scoped)
	}
}
