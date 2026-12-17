package scanner

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/zekurio/anvil/pkg/config"
	"github.com/zekurio/anvil/pkg/sidecar"
	"github.com/zekurio/anvil/pkg/store"
)

// subtitleLibrary lays out a library with two films in one folder, one in a
// folder of its own, and their subtitle files.
func subtitleLibrary(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, rel := range []string{
		"Film.mkv", "Film.en.srt", "Film.de.ass", "Film.Extended.mkv", "Film.Extended.en.srt",
		"Stray.en.srt", "Other (2020)/Other.mkv", "Other (2020)/Other.fr.vtt", "Bare/Bare.mkv",
	} {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(rel), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func digestOf(t *testing.T, root, video string) string {
	t.Helper()
	files, err := sidecar.Files(filepath.Join(root, filepath.FromSlash(video)))
	if err != nil {
		t.Fatal(err)
	}
	return sidecar.Digest(files)
}

func TestDiscoveryNotesTheSubtitleFilesOfEmbeddingLibraries(t *testing.T) {
	root := subtitleLibrary(t)
	candidates, _, _, err := discoverCandidates(context.Background(), root, config.LibraryConfig{EmbedsSubtitleFiles: true}, &CompletionTracker{})
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]string)
	for _, candidate := range candidates {
		if !candidate.subtitleFilesObserved {
			t.Errorf("%s: the scan did not look for subtitle files", candidate.libraryRelativePath)
		}
		got[candidate.libraryRelativePath] = candidate.subtitleFiles
	}
	want := map[string]string{
		"Film.mkv":               digestOf(t, root, "Film.mkv"),
		"Film.Extended.mkv":      digestOf(t, root, "Film.Extended.mkv"),
		"Other (2020)/Other.mkv": digestOf(t, root, "Other (2020)/Other.mkv"),
		"Bare/Bare.mkv":          "",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("subtitle files = %v\nwant           %v", got, want)
	}
	// Two files for Film.mkv, one for the extended cut, and they differ.
	if len(want["Film.mkv"]) != 2*16+1 || len(want["Film.Extended.mkv"]) != 16 || want["Film.mkv"] == want["Film.Extended.mkv"] {
		t.Fatalf("digests = %v, want one fingerprint per file", want)
	}

	// Any other library leaves subtitle files alone, and pays nothing.
	candidates, _, _, err = discoverCandidates(context.Background(), root, config.LibraryConfig{}, &CompletionTracker{})
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range candidates {
		if candidate.subtitleFilesObserved || candidate.subtitleFiles != "" {
			t.Errorf("%s: subtitle files noted for a library that embeds none", candidate.libraryRelativePath)
		}
	}
}

// applyRecorder keeps what every scan applied.
type applyRecorder struct {
	inputs []store.ApplyScanInput
}

func (s *applyRecorder) BeginLibraryScan(_ context.Context, library config.LibraryConfig) (store.ScanToken, error) {
	return store.ScanToken{LibraryID: library.ID, Sequence: int64(len(s.inputs) + 1)}, nil
}

func (s *applyRecorder) ApplyLibraryScan(_ context.Context, _ store.ScanToken, input store.ApplyScanInput) (store.ApplyScanResult, error) {
	s.inputs = append(s.inputs, input)
	return store.ApplyScanResult{Applied: true}, nil
}

func TestScanPathsTakesASubtitleFileForItsVideo(t *testing.T) {
	root := subtitleLibrary(t)
	library := config.LibraryConfig{ID: 1, Name: "movies", Path: root, PackageMode: "file", EmbedsSubtitleFiles: true}
	tests := []struct {
		name string
		// events are paths below the root.
		events []string
		// want lists the sources the scan covers; nil with scanned set is a
		// scan of the whole library.
		want    []string
		scanned bool
	}{
		{name: "a new subtitle file", events: []string{"Film.en.srt"}, want: []string{"Film.mkv"}, scanned: true},
		{name: "the longest video name owns the file", events: []string{"Film.Extended.en.srt"}, want: []string{"Film.Extended.mkv"}, scanned: true},
		{name: "a file in a folder", events: []string{"Other (2020)/Other.fr.vtt"}, want: []string{"Other (2020)/Other.mkv"}, scanned: true},
		// The file is gone, but its name still says whose it was.
		{name: "a deleted subtitle file", events: []string{"Bare/Bare.en.srt"}, want: []string{"Bare/Bare.mkv"}, scanned: true},
		{name: "several files of one video", events: []string{"Film.en.srt", "Film.de.ass"}, want: []string{"Film.mkv"}, scanned: true},
		{name: "a file no video claims", events: []string{"Stray.en.srt"}},
		{name: "a file in a folder that is gone", events: []string{"Gone/Gone.en.srt"}},
		{name: "a video beside an unclaimed file", events: []string{"Stray.en.srt", "Bare/Bare.mkv"}, want: []string{"Bare/Bare.mkv"}, scanned: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := &applyRecorder{}
			paths := make([]string, 0, len(tt.events))
			for _, event := range tt.events {
				paths = append(paths, filepath.Join(root, filepath.FromSlash(event)))
			}
			result, err := Scanner{Store: recorder}.ScanPaths(context.Background(), library, paths)
			if err != nil {
				t.Fatal(err)
			}
			if !tt.scanned {
				if len(recorder.inputs) != 0 || result.Libraries != 1 {
					t.Fatalf("scans = %+v, result = %+v; want no scan for a file that changes nothing", recorder.inputs, result)
				}
				return
			}
			if len(recorder.inputs) != 1 || !slices.Equal(recorder.inputs[0].SourcePaths, tt.want) {
				t.Fatalf("scans = %+v, want one of %v", recorder.inputs, tt.want)
			}
			for _, entry := range recorder.inputs[0].Entries {
				if !entry.SubtitleFilesObserved || entry.SubtitleFiles != digestOf(t, root, entry.AssetRelativePath) {
					t.Errorf("entry %s carries %q, want the digest of its subtitle files", entry.AssetRelativePath, entry.SubtitleFiles)
				}
			}
		})
	}

	// For a library that embeds none, a subtitle file is as any other file
	// that is no video: the whole library is scanned, as before.
	recorder := &applyRecorder{}
	library.EmbedsSubtitleFiles = false
	if _, err := (Scanner{Store: recorder}).ScanPaths(context.Background(), library, []string{filepath.Join(root, "Film.en.srt")}); err != nil {
		t.Fatal(err)
	}
	if len(recorder.inputs) != 1 || recorder.inputs[0].SourcePaths != nil {
		t.Fatalf("scans = %+v, want one of the whole library", recorder.inputs)
	}
	for _, entry := range recorder.inputs[0].Entries {
		if entry.SubtitleFilesObserved {
			t.Errorf("entry %s observed subtitle files for a library that embeds none", entry.AssetRelativePath)
		}
	}
}

// A flow that starts to embed subtitle files changes what a scan looks for,
// so the library is scanned again.
func TestScanIdentityFollowsTheFlowsSubtitleFiles(t *testing.T) {
	library := config.LibraryConfig{Name: "movies", Path: "/movies"}
	embedding := library
	embedding.EmbedsSubtitleFiles = true
	if reflect.DeepEqual(scanIdentityOf(library), scanIdentityOf(embedding)) {
		t.Fatal("a library whose flow embeds subtitle files scans like one whose flow does not")
	}
}

func TestUnstableSubtitleFileDelaysFileModeQueueingWithoutChangingVideoFingerprint(t *testing.T) {
	root := t.TempDir()
	videoPath := filepath.Join(root, "Film.mkv")
	subPath := filepath.Join(root, "Film.en.srt")
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	oldTime := now.Add(-time.Hour)
	freshTime := now.Add(-10 * time.Second)

	if err := os.WriteFile(videoPath, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(videoPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(subPath, []byte("1\n00:00:01,000 --> 00:00:02,000\nHi\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(subPath, freshTime, freshTime); err != nil {
		t.Fatal(err)
	}

	library := config.LibraryConfig{
		ID:                  1,
		Name:                "movies",
		Path:                root,
		PackageMode:         "file",
		StableFor:           config.Duration{Duration: 5 * time.Minute},
		EmbedsSubtitleFiles: true,
	}

	// Uncompleted fresh subtitle file delays queuing and schedules NextStableAt
	// without altering the video's own fingerprint.
	recorder := &applyRecorder{}
	s := Scanner{Store: recorder, Now: func() time.Time { return now }}
	result, err := s.ScanLibrary(context.Background(), library)
	if err != nil {
		t.Fatal(err)
	}
	if result.SkippedUnstable != 1 || !result.NextStableAt.Equal(freshTime.Add(5*time.Minute)) {
		t.Fatalf("result = %+v, want SkippedUnstable=1 and NextStableAt=%v", result, freshTime.Add(5*time.Minute))
	}
	if len(recorder.inputs) != 1 || len(recorder.inputs[0].Entries) != 1 {
		t.Fatalf("inputs = %+v", recorder.inputs)
	}
	entry := recorder.inputs[0].Entries[0]
	if entry.Enqueue || entry.Persist {
		t.Errorf("unstable subtitle still enqueued/persisted: %+v", entry)
	}
	if !entry.SourceFingerprint.ModTime.Equal(oldTime) || entry.SourceFingerprint.SizeBytes != int64(len("video")) {
		t.Errorf("video fingerprint altered by subtitle file: %+v", entry.SourceFingerprint)
	}

	// Marking the subtitle file completed clears the wait immediately.
	completion := &CompletionTracker{}
	completion.Mark(subPath, now)
	recorder = &applyRecorder{}
	s = Scanner{Store: recorder, Completion: completion, Now: func() time.Time { return now }}
	result, err = s.ScanLibrary(context.Background(), library)
	if err != nil {
		t.Fatal(err)
	}
	if result.SkippedUnstable != 0 || len(recorder.inputs) != 1 || !recorder.inputs[0].Entries[0].Enqueue {
		t.Fatalf("completed subtitle did not enqueue: result=%+v inputs=%+v", result, recorder.inputs)
	}
}

func TestScanPathsInPackageModeStillScansUnownedSubtitleInsidePackage(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{
		"Release/Film.mkv",
		"Release/Subs/English.srt",
		"Stray.en.srt",
	} {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(rel), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	library := config.LibraryConfig{ID: 1, Name: "downloads", Path: root, PackageMode: "auto", EmbedsSubtitleFiles: true}

	// An unowned subtitle inside a package folder still scans that package so
	// its size and stability stay accurate.
	recorder := &applyRecorder{}
	if _, err := (Scanner{Store: recorder}).ScanPaths(context.Background(), library, []string{filepath.Join(root, "Release", "Subs", "English.srt")}); err != nil {
		t.Fatal(err)
	}
	if len(recorder.inputs) != 1 || !slices.Equal(recorder.inputs[0].SourcePaths, []string{"Release"}) {
		t.Fatalf("package subtitle scans = %+v, want [Release]", recorder.inputs)
	}

	// A stray top-level subtitle file outside any package still triggers no scan.
	recorder = &applyRecorder{}
	result, err := (Scanner{Store: recorder}).ScanPaths(context.Background(), library, []string{filepath.Join(root, "Stray.en.srt")})
	if err != nil {
		t.Fatal(err)
	}
	if len(recorder.inputs) != 0 || result.Libraries != 1 {
		t.Fatalf("top-level stray subtitle scans = %+v, result = %+v; want no scan", recorder.inputs, result)
	}
}
