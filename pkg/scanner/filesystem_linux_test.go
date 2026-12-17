//go:build linux

package scanner

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zekurio/anvil/pkg/config"
	"github.com/zekurio/anvil/pkg/domain"
	"golang.org/x/sys/unix"
)

func TestFilesystemEventsFilterArtifactsAndOrderDirectoryCompletion(t *testing.T) {
	library := filesystemLibrary{name: "download", root: "/library", config: config.LibraryConfig{PackageMode: "auto", IgnorableGlobs: []string{"residue/**"}}}
	w := &inotifyFilesystemWatcher{completion: &CompletionTracker{}, libraries: map[domain.LibraryName]filesystemLibrary{"download": library}, wdToWatch: map[int]*filesystemWatch{1: {aliases: map[string]filesystemWatchAlias{"/library": {path: "/library"}}}}, reconcileRequests: make(chan struct{}, 1)}
	batch := make(filesystemTriggerBatch)
	w.handleEvent(context.Background(), 1, unix.IN_MODIFY, "film.job-1.anvil-part", batch)
	if len(batch) != 0 {
		t.Fatal("artifact caused scan")
	}
	w.handleEvent(context.Background(), 1, unix.IN_MOVED_TO|unix.IN_ISDIR, "package", batch)
	pending := w.directoryCompletions["/library/package"]
	if !w.completion.completeDirectory("/library/package", pending.at, pending.generation) {
		t.Fatal("unchanged directory completion rejected")
	}
	if !w.completion.CompletedSince("/library/package/film.mkv", time.Now().Add(-time.Second)) {
		t.Fatal("moved package not complete")
	}
	w.wdToWatch[2] = &filesystemWatch{aliases: map[string]filesystemWatchAlias{"/library/package": {path: "/library/package"}}}
	w.handleEvent(context.Background(), 2, unix.IN_MODIFY, "film.mkv", batch)
	if w.completion.CompletedSince("/library/package/film.mkv", time.Now().Add(-time.Second)) {
		t.Fatal("later mutation retained completion")
	}
	if w.completion.completeDirectory("/library/package", pending.at, pending.generation) {
		t.Fatal("mutation did not fence delayed repair")
	}
	rules, err := config.CompileRules([]config.Rule{
		{Action: config.RuleDeny, Field: config.RuleFieldPath, Op: config.RuleOpMatches, Value: "ignored/"},
		{Action: config.RuleDeny, Field: config.RuleFieldPath, Op: config.RuleOpMatches, Value: "excluded/**"},
		{Action: config.RuleAllow, Field: config.RuleFieldPath, Op: config.RuleOpMatches, Value: "kept/film.mkv"},
		{Action: config.RuleDeny, Field: config.RuleFieldPath, Op: config.RuleOpMatches, Value: "kept/**"},
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	library.rules = rules
	if filesystemPathRelevant(library, "/library/ignored/film.mkv", false) {
		t.Fatal("directory-only exclusion allowed child")
	}
	if filesystemPathRelevant(library, "/library/excluded/film.mkv", false) {
		t.Fatal("excluded file caused scan")
	}
	if filesystemPathRelevant(library, "/library/residue/deep/film.mkv", false) {
		t.Fatal("ignorable residue caused scan")
	}
	if !filesystemPathRelevant(library, "/library/kept/film.mkv", false) {
		t.Fatal("a deny rule behind an allow rule hid an event the allow rule may want")
	}
	w.handleEvent(context.Background(), -1, unix.IN_Q_OVERFLOW, "", batch)
	if batch["download"].Completed || len(triggerPaths(batch["download"])) != 0 {
		t.Fatal("overflow did not force full scan")
	}
}

func TestSubtitleFileEventsMatterOnlyToEmbeddingLibraries(t *testing.T) {
	rules, err := config.CompileRules([]config.Rule{
		{Action: config.RuleDeny, Field: config.RuleFieldPath, Op: config.RuleOpMatches, Value: "**/Extras/**"},
		{Action: config.RuleDeny, Field: config.RuleFieldPath, Op: config.RuleOpMatches, Value: "*.srt"},
		{Action: config.RuleAllow, Field: config.RuleFieldExtension, Op: config.RuleOpIs, Value: "mkv"},
		{Action: config.RuleDeny, Field: config.RuleFieldPath, Op: config.RuleOpMatches, Value: "**"},
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	library := filesystemLibrary{name: "movies", root: "/library", rules: rules, config: config.LibraryConfig{PackageMode: "file", IgnorableGlobs: []string{"**/*.srt"}}}
	if filesystemPathRelevant(library, "/library/Film.en.srt", false) {
		t.Fatal("a subtitle file caused a scan of a library that embeds none")
	}
	library.config.EmbedsSubtitleFiles = true
	// Neither the rules nor the residue globs judge the subtitle file: they
	// judge its video when that is scanned.
	for _, path := range []string{"/library/Film.en.srt", "/library/Show/S01/Episode.de.ASS", "/library/Film.vtt"} {
		if !filesystemPathRelevant(library, path, false) {
			t.Errorf("%s caused no scan of a library that embeds subtitle files", path)
		}
	}
	for _, path := range []string{"/library/Film.en.sup", "/library/Film.nfo", "/library/Film.en.srt.job-1.anvil-part"} {
		if filesystemPathRelevant(library, path, false) {
			t.Errorf("%s caused a scan", path)
		}
	}
	// A directory the rules prune stays out with everything it holds.
	if filesystemPathRelevant(library, "/library/Film/Extras/Making of.en.srt", false) {
		t.Error("a subtitle file below a pruned directory caused a scan")
	}
}

func TestInotifyMoveRepairAndLaterWrite(t *testing.T) {
	root := t.TempDir()
	incoming := t.TempDir()
	source := filepath.Join(incoming, "package")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "film.mkv"), []byte("video"), 0600); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	wake := make([]int, 2)
	if err := unix.Pipe2(wake, unix.O_CLOEXEC|unix.O_NONBLOCK); err != nil {
		t.Fatal(err)
	}
	triggers := make(chan ScanTrigger, 16)
	repairs := make(chan struct{}, 1)
	w := &inotifyFilesystemWatcher{
		fd: fd, wakeRead: wake[0], wakeWrite: wake[1], completion: &CompletionTracker{}, triggers: triggers,
		reconcileRequests: repairs, triggerReady: make(chan struct{}, 1), pendingTriggers: make(map[domain.LibraryName]ScanTrigger),
		libraries: map[domain.LibraryName]filesystemLibrary{"download": {name: "download", root: root, config: config.LibraryConfig{PackageMode: "auto"}}},
		wdToWatch: make(map[int]*filesystemWatch), dirToWD: make(map[string]int), ignoredPending: make(map[int]int),
	}
	ctx, cancel := context.WithCancel(context.Background())
	if _, err := w.addRecursive(ctx, root); err != nil {
		t.Fatal(err)
	}
	readDone := make(chan error, 1)
	dispatchDone := make(chan struct{})
	go func() { readDone <- w.readEvents(ctx) }()
	go func() { defer close(dispatchDone); w.dispatchTriggers(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := wakeFilesystemReader(wake[1]); err != nil {
			t.Error(err)
		}
		if err := <-readDone; err != nil {
			t.Error(err)
		}
		<-dispatchDone
		for _, descriptor := range []int{fd, wake[0], wake[1]} {
			if err := unix.Close(descriptor); err != nil {
				t.Error(err)
			}
		}
	})
	destination := filepath.Join(root, "package")
	if err := os.Rename(source, destination); err != nil {
		t.Fatal(err)
	}
	select {
	case <-repairs:
	case <-time.After(5 * time.Second):
		t.Fatal("move did not request repair")
	}
	// The first request can precede the reader's completion record. Wait for
	// its trigger, which is sent only after that entire event has been handled.
	select {
	case <-triggers:
	case <-time.After(5 * time.Second):
		t.Fatal("move did not trigger scan")
	}
	if _, err := w.addRecursive(ctx, destination); err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	pending, exists := w.directoryCompletions[destination]
	w.readyCompletions = map[string]directoryCompletion{destination: pending}
	w.mu.Unlock()
	if !exists {
		t.Fatal("move completion was not recorded")
	}
	if err := wakeFilesystemReader(wake[1]); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(destination, "film.mkv")
	select {
	case <-triggers:
	case <-time.After(5 * time.Second):
		t.Fatal("repair did not trigger completion scan")
	}
	if !w.completion.CompletedSince(file, pending.at.Add(-time.Second)) {
		t.Fatal("repaired move was not complete")
	}
	writer, err := os.OpenFile(file, os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("changed")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-triggers:
	case <-time.After(5 * time.Second):
		t.Fatal("write did not trigger scan")
	}
	if w.completion.CompletedSince(file, pending.at.Add(-time.Second)) {
		t.Fatal("open writer retained directory confidence")
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-triggers:
	case <-time.After(5 * time.Second):
		t.Fatal("close did not trigger scan")
	}
	if !w.completion.CompletedSince(file, pending.at) {
		t.Fatal("close did not restore completion")
	}
}

// A watched library root may be a symlink to the media folder. Its target is
// walked, but every watch alias and event path stays under the configured root
// so relevance checks keep working.
func TestInotifyWatchesSymlinkedLibraryRoot(t *testing.T) {
	target := t.TempDir()
	if err := os.Mkdir(filepath.Join(target, "show"), 0o700); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "library")
	if err := os.Symlink(target, root); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := unix.Close(fd); err != nil {
			t.Error(err)
		}
	}()
	w := &inotifyFilesystemWatcher{
		fd: fd, completion: &CompletionTracker{},
		libraries:         map[domain.LibraryName]filesystemLibrary{"movies": {name: "movies", root: root, config: config.LibraryConfig{PackageMode: "auto"}}},
		wdToWatch:         make(map[int]*filesystemWatch),
		dirToWD:           make(map[string]int),
		ignoredPending:    make(map[int]int),
		reconcileRequests: make(chan struct{}, 1),
		triggerReady:      make(chan struct{}, 1),
		pendingTriggers:   make(map[domain.LibraryName]ScanTrigger),
	}
	added, err := w.addRecursive(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if !added {
		t.Fatal("symlinked library root installed no watches")
	}
	rootWD, ok := w.dirToWD[root]
	if !ok {
		t.Fatalf("symlinked library root was not watched: %v", w.dirToWD)
	}
	if _, ok := w.dirToWD[filepath.Join(root, "show")]; !ok {
		t.Fatalf("library subdirectory was not watched: %v", w.dirToWD)
	}
	batch := make(filesystemTriggerBatch)
	w.handleEvent(context.Background(), rootWD, unix.IN_CREATE, "film.mkv", batch)
	if _, ok := batch["movies"]; !ok {
		t.Fatal("an event under the symlinked root did not trigger a scan")
	}
}

// Anvil writes staging artifacts and backups next to the media it replaces. A
// pending moved-in directory completion belongs to a different transfer, so
// those writes must not fence it.
func TestInotifyArtifactWritesKeepDirectoryCompletion(t *testing.T) {
	library := filesystemLibrary{name: "download", root: "/library", config: config.LibraryConfig{PackageMode: "auto"}}
	w := &inotifyFilesystemWatcher{
		completion: &CompletionTracker{}, libraries: map[domain.LibraryName]filesystemLibrary{"download": library},
		wdToWatch:         map[int]*filesystemWatch{1: {aliases: map[string]filesystemWatchAlias{"/library": {path: "/library"}}}},
		reconcileRequests: make(chan struct{}, 1),
	}
	batch := make(filesystemTriggerBatch)
	w.handleEvent(context.Background(), 1, unix.IN_MOVED_TO|unix.IN_ISDIR, "package", batch)
	pending, ok := w.directoryCompletions["/library/package"]
	if !ok {
		t.Fatal("move completion was not recorded")
	}
	for _, name := range []string{"film.job-1.anvil-part", "film.mkv.anvil.bak"} {
		w.handleEvent(context.Background(), 1, unix.IN_MODIFY, name, batch)
		if got := w.completion.currentGeneration(); got != pending.generation {
			t.Fatalf("%s bumped completion generation %d -> %d", name, pending.generation, got)
		}
	}
	if !w.completion.completeDirectory("/library/package", pending.at, pending.generation) {
		t.Fatal("anvil artifact write fenced the directory completion")
	}
	// A real write in the tree still invalidates it.
	w.handleEvent(context.Background(), 1, unix.IN_MODIFY, "film.mkv", batch)
	if got := w.completion.currentGeneration(); got == pending.generation {
		t.Fatal("a media write did not bump completion generation")
	}
}

func TestInotifyOverflowClearsIgnoredPendingCounts(t *testing.T) {
	library := filesystemLibrary{name: "download", root: "/library"}
	w := &inotifyFilesystemWatcher{
		completion: &CompletionTracker{}, libraries: map[domain.LibraryName]filesystemLibrary{"download": library},
		ignoredPending:    map[int]int{7: 2},
		pendingTriggers:   make(map[domain.LibraryName]ScanTrigger),
		reconcileRequests: make(chan struct{}, 1),
		triggerReady:      make(chan struct{}, 1),
	}
	batch := make(filesystemTriggerBatch)
	w.handleOverflow(batch)
	if len(w.ignoredPending) != 0 {
		t.Fatalf("overflow kept stale ignored counts: %v", w.ignoredPending)
	}
	if trigger, ok := batch["download"]; !ok || trigger.Completed || len(triggerPaths(trigger)) != 0 {
		t.Fatalf("overflow trigger = %+v, want a full scan", trigger)
	}
}

// Files can be created and closed inside a new directory before its watches
// exist. Installing them has to trigger a scan, or the close waits for the
// next full scan interval.
func TestRepairDirectoriesTriggersScanForNewDirectory(t *testing.T) {
	root := t.TempDir()
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := unix.Close(fd); err != nil {
			t.Error(err)
		}
	}()
	w := &inotifyFilesystemWatcher{
		fd: fd, completion: &CompletionTracker{},
		libraries:         map[domain.LibraryName]filesystemLibrary{"download": {name: "download", root: root, config: config.LibraryConfig{PackageMode: "auto"}}},
		wdToWatch:         make(map[int]*filesystemWatch),
		dirToWD:           make(map[string]int),
		ignoredPending:    make(map[int]int),
		reconcileRequests: make(chan struct{}, 1),
		triggerReady:      make(chan struct{}, 1),
		pendingTriggers:   make(map[domain.LibraryName]ScanTrigger),
	}
	ctx := context.Background()
	if _, err := w.addRecursive(ctx, root); err != nil {
		t.Fatal(err)
	}
	added := filepath.Join(root, "new")
	if err := os.Mkdir(added, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(added, "film.mkv"), []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.repairDirectories(ctx, map[string]struct{}{added: {}}, nil)
	if _, ok := w.dirToWD[added]; !ok {
		t.Fatalf("new directory was not watched: %v", w.dirToWD)
	}
	trigger, ok := w.pendingTriggers["download"]
	if !ok {
		t.Fatal("repairing a new directory did not trigger a scan")
	}
	if trigger.Path != added || trigger.Completed {
		t.Fatalf("repair trigger = %+v, want a filesystem scan of %q", trigger, added)
	}
}
