package scanner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/zekurio/anvil/pkg/config"
	"github.com/zekurio/anvil/pkg/store"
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

type noopScanStore struct {
	begins int
}

func (s *noopScanStore) BeginLibraryScan(_ context.Context, library config.LibraryConfig) (store.ScanToken, error) {
	s.begins++
	return store.ScanToken{LibraryID: library.ID, LibraryName: "", Sequence: int64(s.begins)}, nil
}

func (s *noopScanStore) ApplyLibraryScan(_ context.Context, _ store.ScanToken, _ store.ApplyScanInput) (store.ApplyScanResult, error) {
	return store.ApplyScanResult{Applied: true}, nil
}

func TestScannerSkipsAndRejectsDisabledLibrary(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "film.mkv"), []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeStore := &noopScanStore{}
	sc := &Scanner{Store: fakeStore}
	disabled := config.LibraryConfig{ID: 1, Name: "movies", Path: root, Disabled: true}

	cfg := config.Default()
	cfg.Libraries = map[string]config.LibraryConfig{"movies": disabled}
	result, err := sc.Scan(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Scan with disabled library: %v", err)
	}
	if result.Libraries != 0 || fakeStore.begins != 0 {
		t.Fatalf("Scan touched disabled library: result=%+v begins=%d", result, fakeStore.begins)
	}
	if _, err := sc.ScanLibrary(context.Background(), disabled); !errors.Is(err, ErrLibraryDisabled) {
		t.Fatalf("ScanLibrary on disabled library = %v, want ErrLibraryDisabled", err)
	}
}

func TestDiscoverCandidatesSkipsTopLevelSampleDirectory(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{
		"sample/clip.mkv",
		"Samples/clip2.mkv",
		"nested/sample-clips/clip3.mkv",
		"unsampled/movie.mkv",
	} {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("video"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Custom ignorable globs replace DefaultIgnorableGlobs, so top-level sample*
	// directories must still be classified as samples directly.
	library := config.LibraryConfig{IgnorableGlobs: []string{"**/*.nfo"}}
	candidates, _, _, err := discoverCandidates(context.Background(), root, library, &CompletionTracker{})
	if err != nil {
		t.Fatal(err)
	}
	var active, skipped []string
	for _, c := range candidates {
		if c.ignored {
			skipped = append(skipped, c.libraryRelativePath)
		} else {
			active = append(active, c.libraryRelativePath)
		}
	}
	slices.Sort(skipped)
	if want := []string{"unsampled/movie.mkv"}; !slices.Equal(active, want) {
		t.Fatalf("active = %v, want %v", active, want)
	}
	if want := []string{"Samples/clip2.mkv", "nested/sample-clips/clip3.mkv", "sample/clip.mkv"}; !slices.Equal(skipped, want) {
		t.Fatalf("skipped = %v, want %v", skipped, want)
	}
}
