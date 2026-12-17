//go:build linux

package scanner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/zekurio/anvil/pkg/config"
	"github.com/zekurio/anvil/pkg/domain"
	replacepkg "github.com/zekurio/anvil/pkg/replace"
	"github.com/zekurio/anvil/pkg/sidecar"
	"golang.org/x/sys/unix"
)

const filesystemWatchMask = unix.IN_CREATE |
	unix.IN_MODIFY |
	unix.IN_CLOSE_WRITE |
	unix.IN_MOVED_FROM |
	unix.IN_MOVED_TO |
	unix.IN_DELETE |
	unix.IN_DELETE_SELF |
	unix.IN_MOVE_SELF |
	unix.IN_ONLYDIR |
	unix.IN_EXCL_UNLINK

const filesystemTriggerMask = unix.IN_CREATE |
	unix.IN_MODIFY |
	unix.IN_CLOSE_WRITE |
	unix.IN_MOVED_FROM |
	unix.IN_MOVED_TO |
	unix.IN_DELETE |
	unix.IN_MOVE_SELF

type filesystemLibrary struct {
	name   domain.LibraryName
	root   string
	config config.LibraryConfig
	rules  config.RuleSet
}

type filesystemWatchAlias struct {
	path   string
	device uint64
	inode  uint64
}

type filesystemWatch struct {
	device  uint64
	inode   uint64
	aliases map[string]filesystemWatchAlias
}

type filesystemTriggerBatch map[domain.LibraryName]ScanTrigger

type directoryCompletion struct {
	at         time.Time
	generation uint64
}

type inotifyFilesystemWatcher struct {
	directoryCompletions map[string]directoryCompletion
	readyCompletions     map[string]directoryCompletion
	wakeWrite            int
	fd                   int
	wakeRead             int
	completion           *CompletionTracker
	triggers             chan<- ScanTrigger
	reconcileRequests    chan<- struct{}
	triggerReady         chan struct{}

	mu             sync.Mutex
	dirty          map[string]struct{}
	repairAll      bool
	wdToWatch      map[int]*filesystemWatch
	dirToWD        map[string]int
	ignoredPending map[int]int
	libraries      map[domain.LibraryName]filesystemLibrary

	triggerMu       sync.Mutex
	pendingTriggers map[domain.LibraryName]ScanTrigger
}

func (s FilesystemEventSource) Run(ctx context.Context, cfgProvider ConfigProvider, triggers chan<- ScanTrigger) (runErr error) {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return fmt.Errorf("initialize filesystem watcher: %w", err)
	}
	wakeFDs := []int{0, 0}
	if err := unix.Pipe2(wakeFDs, unix.O_CLOEXEC|unix.O_NONBLOCK); err != nil {
		return errors.Join(fmt.Errorf("initialize filesystem watcher wake pipe: %w", err), closeFilesystemInotifyFD(fd))
	}
	defer func() {
		runErr = errors.Join(runErr, closeFilesystemWakeFD(wakeFDs[0]), closeFilesystemWakeFD(wakeFDs[1]))
	}()

	reconcileRequests := make(chan struct{}, 1)
	watcher := &inotifyFilesystemWatcher{
		fd:                fd,
		wakeRead:          wakeFDs[0],
		wakeWrite:         wakeFDs[1],
		completion:        s.Completion,
		triggers:          triggers,
		reconcileRequests: reconcileRequests,
		triggerReady:      make(chan struct{}, 1),
		wdToWatch:         make(map[int]*filesystemWatch),
		dirToWD:           make(map[string]int),
		ignoredPending:    make(map[int]int),
		libraries:         make(map[domain.LibraryName]filesystemLibrary),
		pendingTriggers:   make(map[domain.LibraryName]ScanTrigger),
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	watcher.reconcile(runCtx, cfgProvider(), true)

	dispatchDone := make(chan struct{})
	go func() {
		defer close(dispatchDone)
		watcher.dispatchTriggers(runCtx)
	}()

	readDone := make(chan error, 1)
	go func() {
		readDone <- watcher.readEvents(runCtx)
	}()

	interval := s.ReconcileInterval
	if interval <= 0 {
		interval = DefaultConfigReconcileInterval
	}
	repairTimer := time.NewTicker(15 * time.Minute)
	defer repairTimer.Stop()
	reconcileTimer := time.NewTimer(interval)
	defer reconcileTimer.Stop()

	for {
		select {
		case <-ctx.Done():
			cancel()
			// Wake the reader through the pipe and wait for it to exit before
			// closing the inotify descriptor. Closing first could let another
			// goroutine reuse the descriptor number while the reader still has it.
			wakeErr := wakeFilesystemReader(wakeFDs[1])
			if wakeErr != nil {
				// A failed wake must not hang shutdown; closing the descriptor is
				// the only remaining chance to unblock the reader.
				wakeErr = errors.Join(wakeErr, closeFilesystemInotifyFD(fd))
			}
			readErr := <-readDone
			<-dispatchDone
			return errors.Join(ctx.Err(), wakeErr, closeFilesystemInotifyFD(fd), readErr)
		case readErr := <-readDone:
			cancel()
			<-dispatchDone
			if readErr == nil {
				readErr = errors.New("filesystem event reader stopped")
			}
			return errors.Join(readErr, closeFilesystemInotifyFD(fd))
		case <-reconcileRequests:
			stopTimer(reconcileTimer)
			watcher.reconcile(runCtx, cfgProvider(), false)
			reconcileTimer.Reset(interval)
		case <-s.Reconfigured:
			stopTimer(reconcileTimer)
			watcher.reconcile(runCtx, cfgProvider(), false)
			reconcileTimer.Reset(interval)
		case <-repairTimer.C:
			watcher.reconcile(runCtx, cfgProvider(), true)
		case <-reconcileTimer.C:
			watcher.reconcile(runCtx, cfgProvider(), false)
			reconcileTimer.Reset(interval)
		}
	}
}

func closeFilesystemInotifyFD(fd int) error {
	if err := unix.Close(fd); err != nil && !errors.Is(err, unix.EBADF) {
		return fmt.Errorf("close filesystem watcher: %w", err)
	}
	return nil
}

func closeFilesystemWakeFD(fd int) error {
	if err := unix.Close(fd); err != nil && !errors.Is(err, unix.EBADF) {
		return fmt.Errorf("close filesystem watcher wake pipe: %w", err)
	}
	return nil
}

func wakeFilesystemReader(fd int) error {
	if _, err := unix.Write(fd, []byte{1}); err != nil && !errors.Is(err, unix.EAGAIN) {
		return fmt.Errorf("wake filesystem watcher: %w", err)
	}
	return nil
}

func (w *inotifyFilesystemWatcher) readEvents(ctx context.Context) error {
	buffer := make([]byte, 64*1024)
	pollFDs := []unix.PollFd{
		{Fd: int32(w.fd), Events: unix.POLLIN},
		{Fd: int32(w.wakeRead), Events: unix.POLLIN},
	}
	for {
		if _, err := unix.Poll(pollFDs, -1); err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return fmt.Errorf("poll filesystem events: %w", err)
		}
		if ctx.Err() != nil {
			return nil
		}
		if pollFDs[1].Revents != 0 {
			var wake [256]byte
			for {
				_, err := unix.Read(w.wakeRead, wake[:])
				if errors.Is(err, unix.EINTR) {
					continue
				}
				if errors.Is(err, unix.EAGAIN) {
					break
				}
				if err != nil {
					return fmt.Errorf("read filesystem wake: %w", err)
				}
				break
			}
		}
		if pollFDs[0].Revents&unix.POLLIN == 0 && pollFDs[1].Revents == 0 {
			return fmt.Errorf("poll filesystem events returned flags %#x", pollFDs[0].Revents)
		}
		// Take ready repairs before draining inotify. A repair added during this
		// drain stays queued for the next pass through the same ordering barrier.
		w.mu.Lock()
		ready := w.readyCompletions
		w.readyCompletions = nil
		w.mu.Unlock()

		batch := make(filesystemTriggerBatch)
		for {
			// A continuously busy inotify fd may never reach EAGAIN. Check
			// cancellation between reads so shutdown cannot be starved by an
			// event producer that fills the queue as quickly as it is drained.
			if ctx.Err() != nil {
				return nil
			}
			n, err := unix.Read(w.fd, buffer)
			if errors.Is(err, unix.EINTR) {
				continue
			}
			if errors.Is(err, unix.EAGAIN) {
				break
			}
			if err != nil {
				if ctx.Err() != nil && (errors.Is(err, unix.EBADF) || errors.Is(err, unix.EINVAL)) {
					return nil
				}
				return fmt.Errorf("read filesystem events: %w", err)
			}
			if n == 0 {
				return errors.New("filesystem event stream closed")
			}
			if err := w.parseEvents(ctx, buffer[:n], batch); err != nil {
				w.publishTriggers(batch)
				return err
			}
		}
		for root, completion := range ready {
			if w.completion.completeDirectory(root, completion.at, completion.generation) {
				for _, library := range w.librariesFor(root) {
					queueFilesystemTrigger(batch, ScanTrigger{LibraryName: library.name, Reason: "transfer-complete", Path: root, Completed: true})
				}
			}
		}
		// Publish only after draining events already queued in the kernel. This
		// lets a later mutation invalidate an earlier close before a scan can use
		// the completion confidence, while dispatch remains free to block.
		w.publishTriggers(batch)
	}
}

func (w *inotifyFilesystemWatcher) parseEvents(ctx context.Context, buffer []byte, batch filesystemTriggerBatch) error {
	offset := 0
	for offset+unix.SizeofInotifyEvent <= len(buffer) {
		event := (*unix.InotifyEvent)(unsafe.Pointer(&buffer[offset]))
		offset += unix.SizeofInotifyEvent
		nameEnd := offset + int(event.Len)
		if nameEnd > len(buffer) {
			return errors.New("parse filesystem event: truncated name")
		}
		name := string(bytes.TrimRight(buffer[offset:nameEnd], "\x00"))
		offset = nameEnd
		w.handleEvent(ctx, int(event.Wd), event.Mask, name, batch)
	}
	if offset != len(buffer) {
		return errors.New("parse filesystem event: truncated event")
	}
	return nil
}

func (w *inotifyFilesystemWatcher) handleEvent(ctx context.Context, wd int, mask uint32, name string, batch filesystemTriggerBatch) {
	if mask&unix.IN_Q_OVERFLOW != 0 {
		w.handleOverflow(batch)
		return
	}
	if mask&unix.IN_IGNORED != 0 {
		w.handleIgnored(wd)
		return
	}

	aliases := w.aliasesForDescriptor(wd)
	if len(aliases) == 0 {
		return
	}
	targets := filesystemEventPaths(aliases, name)
	isDir := mask&unix.IN_ISDIR != 0

	// Mutation events are ordered after close events on the same inotify fd.
	// Invalidate every lexical alias before any trigger from this event can be
	// published; a later close will establish confidence again. Paths the
	// library ignores, Anvil's own transient files among them, are exempt: a
	// generation bump fences pending directory completions in every library,
	// so an encode writing an artifact must not invalidate another transfer.
	if mask&(unix.IN_CREATE|unix.IN_MODIFY|unix.IN_MOVED_FROM|unix.IN_DELETE) != 0 {
		for _, path := range targets {
			if len(w.relevantLibraries(path, isDir, false)) == 0 {
				continue
			}
			w.completion.Invalidate(path)
		}
	}
	if mask&(unix.IN_DELETE_SELF|unix.IN_MOVE_SELF) != 0 {
		w.requestRepairAll()
	}
	if isDir && mask&(unix.IN_CREATE|unix.IN_MOVED_TO) != 0 {
		w.markDirty(targets)
	}
	// Directory completion marks avoid walking the tree in the event reader.
	if mask&filesystemTriggerMask == 0 {
		return
	}

	movedIn := mask&unix.IN_MOVED_TO != 0
	completionEvent := movedIn || (!isDir && mask&unix.IN_CLOSE_WRITE != 0)
	markedAt := time.Now().UTC()
	for _, path := range targets {
		libraries := w.relevantLibraries(path, isDir, isDir && movedIn)
		if completionEvent && len(libraries) > 0 {
			w.markCompletion(path, isDir, markedAt)
		}
		for _, library := range libraries {
			trigger := ScanTrigger{LibraryName: library.name, Reason: "filesystem", Path: path}
			if isDir && !library.config.GroupsPackages() {
				trigger.Path = ""
			}
			if completionEvent && w.completion != nil {
				trigger.Reason = "transfer-complete"
				trigger.Completed = true
			}
			queueFilesystemTrigger(batch, trigger)
		}
	}
}

// handleOverflow recovers from lost events: completion confidence is gone and
// every watch has to be checked again.
func (w *inotifyFilesystemWatcher) handleOverflow(batch filesystemTriggerBatch) {
	slog.Warn("filesystem event queue overflow", "action", "clear completion confidence and reconcile watches")
	w.completion.Reset()
	// Dropped IN_IGNORED events leave stale counts that would swallow the
	// notifications of the descriptors the kernel reuses for the watches the
	// repair below installs.
	w.mu.Lock()
	clear(w.ignoredPending)
	w.mu.Unlock()
	w.clearPendingTriggers()
	w.requestRepairAll()
	for _, libraryName := range w.libraryNames() {
		// Ordering was lost, so replace stronger completion events from this
		// batch with a full-library scan that cannot bypass stability.
		batch[libraryName] = ScanTrigger{LibraryName: libraryName, Reason: "filesystem"}
	}
}

func (w *inotifyFilesystemWatcher) requestRepairAll() {
	w.mu.Lock()
	w.repairAll = true
	w.mu.Unlock()
	w.requestReconcile()
}

// markDirty queues new directories for watch repair, falling back to a full
// repair once scanPathLimit paths are pending.
func (w *inotifyFilesystemWatcher) markDirty(paths []string) {
	w.mu.Lock()
	if w.dirty == nil {
		w.dirty = make(map[string]struct{})
	}
	for _, path := range paths {
		if len(w.dirty) < scanPathLimit {
			w.dirty[path] = struct{}{}
		} else {
			w.repairAll = true
		}
	}
	w.mu.Unlock()
	w.requestReconcile()
}

// relevantLibraries is every library an event path matters to. A directory
// moved in can contain library roots, which then see the event too.
func (w *inotifyFilesystemWatcher) relevantLibraries(path string, isDir, includeNestedRoots bool) []filesystemLibrary {
	libraries := w.librariesFor(path)
	if includeNestedRoots {
		w.mu.Lock()
		for _, library := range w.libraries {
			if library.root != path && pathWithinRoot(library.root, path) {
				libraries = append(libraries, library)
			}
		}
		w.mu.Unlock()
	}
	return slices.DeleteFunc(libraries, func(library filesystemLibrary) bool {
		return !filesystemPathRelevant(library, path, isDir)
	})
}

// markCompletion records a finished transfer. A file is marked directly; a
// directory is marked once reconcile has watched its tree.
func (w *inotifyFilesystemWatcher) markCompletion(path string, isDir bool, at time.Time) {
	if !isDir {
		w.completion.Mark(path, at)
		return
	}
	w.mu.Lock()
	if w.directoryCompletions == nil {
		w.directoryCompletions = make(map[string]directoryCompletion)
	}
	if len(w.directoryCompletions) < scanPathLimit {
		w.directoryCompletions[path] = directoryCompletion{at: at, generation: w.completion.currentGeneration()}
	}
	w.mu.Unlock()
	w.requestReconcile()
}

func (w *inotifyFilesystemWatcher) reconcile(ctx context.Context, cfg config.Config, full bool) {
	names, next := configuredFilesystemLibraries(cfg)

	w.mu.Lock()
	changed := len(next) != len(w.libraries)
	for name, library := range next {
		if previous, ok := w.libraries[name]; !ok || !reflect.DeepEqual(previous.config, library.config) {
			changed = true
		}
	}
	dirty := w.dirty
	w.dirty = nil
	completions := w.directoryCompletions
	w.directoryCompletions = nil
	for path := range completions {
		if dirty == nil {
			dirty = make(map[string]struct{})
		}
		dirty[path] = struct{}{}
	}
	full = full || changed || w.repairAll
	w.repairAll = false
	w.mu.Unlock()

	w.replaceLibraries(next)
	if full {
		w.removeUnneededWatches(next)
	}
	w.repairDirectories(ctx, dirty, completions)
	w.watchLibraryRoots(ctx, names, next, full)
}

// configuredFilesystemLibraries resolves each configured library's watch root
// and ignore patterns. Names come back sorted so roots are watched in a stable
// order.
func configuredFilesystemLibraries(cfg config.Config) ([]string, map[domain.LibraryName]filesystemLibrary) {
	names := make([]string, 0, len(cfg.Libraries))
	for name, library := range cfg.Libraries {
		if library.Disabled {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)

	libraries := make(map[domain.LibraryName]filesystemLibrary, len(names))
	for _, name := range names {
		library := cfg.Libraries[name]
		configured := filesystemLibrary{
			name:   domain.LibraryName(name),
			config: library,
		}
		if root := strings.TrimSpace(library.Path); root != "" {
			absRoot, err := filepath.Abs(root)
			if err != nil {
				slog.Warn("resolve library filesystem watch path", "library", name, "path", root, "error", err)
			} else {
				configured.root = filepath.Clean(absRoot)
			}
		}
		// Rules that do not compile fail every scan with the reason; the
		// watcher just stops filtering events by them.
		var err error
		configured.rules, err = config.CompileRules(library.Rules, library.RuleFallback)
		if err != nil {
			slog.Warn("compile library rules for filesystem events", "library", name, "error", err)
		}
		libraries[configured.name] = configured
	}
	return names, libraries
}

// repairDirectories watches new directory trees. A completed directory
// transfer is marked ready only after its whole tree is watched. A repaired
// directory also triggers a scan: a file can be created and closed inside it
// while its watches are being installed, and without the trigger that close
// would only be noticed at the next full scan interval.
func (w *inotifyFilesystemWatcher) repairDirectories(ctx context.Context, dirty map[string]struct{}, completions map[string]directoryCompletion) {
	batch := make(filesystemTriggerBatch)
	for root := range dirty {
		added, err := w.addRecursive(ctx, root)
		if err != nil && ctx.Err() == nil {
			slog.Warn("repair directory watches", "path", root, "error", err)
		}
		if added && err == nil {
			for _, library := range w.librariesFor(root) {
				trigger := ScanTrigger{LibraryName: library.name, Reason: "filesystem", Path: root}
				if !library.config.GroupsPackages() {
					trigger.Path = ""
				}
				queueFilesystemTrigger(batch, trigger)
			}
		}
		completion, ok := completions[root]
		if !ok || !added || err != nil {
			continue
		}
		w.mu.Lock()
		if w.readyCompletions == nil {
			w.readyCompletions = make(map[string]directoryCompletion)
		}
		if len(w.readyCompletions) < scanPathLimit {
			w.readyCompletions[root] = completion
		}
		w.mu.Unlock()
		if err := wakeFilesystemReader(w.wakeWrite); err != nil {
			slog.Warn("wake filesystem reader after repair", "error", err)
		}
	}
	w.publishTriggers(batch)
}

// watchLibraryRoots makes sure every library root is watched. Outside a full
// repair, a root whose watch still matches its identity is left alone.
func (w *inotifyFilesystemWatcher) watchLibraryRoots(ctx context.Context, names []string, libraries map[domain.LibraryName]filesystemLibrary, full bool) {
	seenRoots := make(map[string]struct{}, len(libraries))
	for _, name := range names {
		library := libraries[domain.LibraryName(name)]
		if library.root == "" {
			continue
		}
		if _, ok := seenRoots[library.root]; ok {
			continue
		}
		seenRoots[library.root] = struct{}{}
		if !full && w.rootWatchIntact(library.root) {
			continue
		}
		added, err := w.addRecursive(ctx, library.root)
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("add library filesystem watches", "library", library.name, "path", library.root, "error", err)
			}
			continue
		}
		if !added {
			slog.Warn("library path unavailable for filesystem watch", "library", library.name, "path", library.root)
		}
	}
}

func (w *inotifyFilesystemWatcher) rootWatchIntact(root string) bool {
	w.mu.Lock()
	wd, exists := w.dirToWD[root]
	var alias filesystemWatchAlias
	if watch := w.wdToWatch[wd]; watch != nil {
		alias = watch.aliases[root]
	}
	w.mu.Unlock()
	return exists && filesystemWatchIdentityMatches(alias)
}

func (w *inotifyFilesystemWatcher) replaceLibraries(libraries map[domain.LibraryName]filesystemLibrary) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.triggerMu.Lock()
	defer w.triggerMu.Unlock()

	w.libraries = libraries
	for name := range w.pendingTriggers {
		if _, ok := libraries[name]; !ok {
			delete(w.pendingTriggers, name)
		}
	}
}

func (w *inotifyFilesystemWatcher) removeUnneededWatches(libraries map[domain.LibraryName]filesystemLibrary) {
	roots := make([]string, 0, len(libraries))
	for _, library := range libraries {
		if library.root != "" {
			roots = append(roots, library.root)
		}
	}
	sort.Strings(roots)

	w.mu.Lock()
	aliases := make(map[int][]filesystemWatchAlias, len(w.wdToWatch))
	for wd, watch := range w.wdToWatch {
		aliases[wd] = sortedWatchAliases(watch)
	}
	w.mu.Unlock()
	for wd, entries := range aliases {
		for _, alias := range entries {
			keep := false
			for _, root := range roots {
				if pathWithinRoot(alias.path, root) {
					keep = true
					break
				}
			}
			if keep {
				keep = filesystemWatchIdentityMatches(alias)
			}
			if keep {
				continue
			}
			w.mu.Lock()
			if watch := w.wdToWatch[wd]; watch != nil && watch.aliases[alias.path] == alias {
				w.deleteAliasLocked(wd, alias.path)
				if err := w.removeEmptyWatchLocked(wd); err != nil {
					slog.Debug("remove unneeded filesystem watch", "wd", wd, "error", err)
				}
			}
			w.mu.Unlock()
		}
	}
}

func (w *inotifyFilesystemWatcher) addRecursive(ctx context.Context, root string) (bool, error) {
	root = filepath.Clean(root)
	// Only the library root itself may be a symlink. A symlink below it is an
	// entry the walk visits but never descends into, so a dirty directory that
	// happens to be a symlink stays unwatched rather than escaping the
	// library.
	walkRoot := root
	if w.isLibraryRoot(root) {
		resolved, err := filepath.EvalSymlinks(root)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return false, nil
			}
			return false, err
		}
		walkRoot = filepath.Clean(resolved)
	}
	info, err := os.Stat(walkRoot)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if !info.IsDir() {
		return false, errors.New("filesystem watch path is not a directory")
	}

	addedAny := false
	var repairErr error
	err = filepath.WalkDir(walkRoot, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			repairErr = errors.Join(repairErr, walkErr)
			if entry != nil && entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !entry.IsDir() {
			return nil
		}
		watchPath, err := watchedPath(root, walkRoot, path)
		if err != nil {
			repairErr = errors.Join(repairErr, err)
			return filepath.SkipDir
		}
		relevant := false
		for _, library := range w.librariesFor(watchPath) {
			if filesystemPathRelevant(library, watchPath, true) {
				relevant = true
				break
			}
		}
		if !relevant {
			return filepath.SkipDir
		}
		if err := w.addWatch(watchPath); err != nil {
			repairErr = errors.Join(repairErr, err)
			return filepath.SkipDir
		}
		addedAny = true
		return nil
	})
	if err != nil {
		return addedAny, err
	}
	return addedAny, repairErr
}

// watchedPath maps a directory under the resolved walk target back to the
// configured library root, so every watch alias and the events it reports use
// the path the operator configured.
func watchedPath(root, walkRoot, path string) (string, error) {
	if root == walkRoot {
		return path, nil
	}
	rel, err := filepath.Rel(walkRoot, path)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, rel), nil
}

// isLibraryRoot reports whether path is one of the configured library roots.
func (w *inotifyFilesystemWatcher) isLibraryRoot(path string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, library := range w.libraries {
		if library.root == path {
			return true
		}
	}
	return false
}

func (w *inotifyFilesystemWatcher) addWatch(dir string) error {
	dir = filepath.Clean(dir)
	var stat unix.Stat_t
	if err := unix.Stat(dir, &stat); err != nil {
		return err
	}
	alias := filesystemWatchAlias{path: dir, device: stat.Dev, inode: stat.Ino}

	w.mu.Lock()
	defer w.mu.Unlock()
	oldWD := -1
	if wd, ok := w.dirToWD[dir]; ok {
		watch := w.wdToWatch[wd]
		if watch != nil {
			if current, exists := watch.aliases[dir]; exists && current.device == stat.Dev && current.inode == stat.Ino {
				return nil
			}
			w.deleteAliasLocked(wd, dir)
		} else {
			delete(w.dirToWD, dir)
		}
		oldWD = wd
	}

	wd, err := unix.InotifyAddWatch(w.fd, dir, filesystemWatchMask)
	if err != nil {
		if oldWD >= 0 {
			err = errors.Join(err, w.removeEmptyWatchLocked(oldWD))
		}
		return err
	}

	watch := w.wdToWatch[wd]
	if watch != nil && (watch.device != stat.Dev || watch.inode != stat.Ino) {
		// The kernel reused a descriptor whose automatic IN_IGNORED is still
		// queued. Retire only the stale userspace aliases and consume that old
		// notification without dropping the newly installed watch.
		w.deleteWatchStateLocked(wd)
		w.ignoredPending[wd]++
		watch = nil
	}
	if watch == nil {
		watch = &filesystemWatch{
			device:  stat.Dev,
			inode:   stat.Ino,
			aliases: make(map[string]filesystemWatchAlias),
		}
		w.wdToWatch[wd] = watch
	}
	watch.aliases[dir] = alias
	w.dirToWD[dir] = wd

	if oldWD >= 0 && oldWD != wd {
		if err := w.removeEmptyWatchLocked(oldWD); err != nil {
			return fmt.Errorf("remove replaced filesystem watch: %w", err)
		}
	}
	return nil
}

func (w *inotifyFilesystemWatcher) aliasesForDescriptor(wd int) []filesystemWatchAlias {
	w.mu.Lock()
	defer w.mu.Unlock()
	return sortedWatchAliases(w.wdToWatch[wd])
}

func (w *inotifyFilesystemWatcher) handleIgnored(wd int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if pending := w.ignoredPending[wd]; pending > 0 {
		if pending == 1 {
			delete(w.ignoredPending, wd)
		} else {
			w.ignoredPending[wd] = pending - 1
		}
		return
	}
	w.deleteWatchStateLocked(wd)
}

func (w *inotifyFilesystemWatcher) deleteAliasLocked(wd int, path string) {
	watch := w.wdToWatch[wd]
	if watch != nil {
		delete(watch.aliases, path)
	}
	if currentWD, ok := w.dirToWD[path]; ok && currentWD == wd {
		delete(w.dirToWD, path)
	}
}

func (w *inotifyFilesystemWatcher) deleteWatchStateLocked(wd int) {
	watch := w.wdToWatch[wd]
	if watch == nil {
		return
	}
	for path := range watch.aliases {
		if currentWD, ok := w.dirToWD[path]; ok && currentWD == wd {
			delete(w.dirToWD, path)
		}
	}
	delete(w.wdToWatch, wd)
}

func (w *inotifyFilesystemWatcher) removeEmptyWatchLocked(wd int) error {
	watch := w.wdToWatch[wd]
	if watch == nil || len(watch.aliases) != 0 {
		return nil
	}
	delete(w.wdToWatch, wd)
	_, err := unix.InotifyRmWatch(w.fd, uint32(wd))
	if err == nil || errors.Is(err, unix.EINVAL) {
		// IN_IGNORED is queued by both explicit and automatic removal. Remember
		// it in case the kernel reuses wd before the reader reaches that event.
		w.ignoredPending[wd]++
		return nil
	}
	if errors.Is(err, unix.EBADF) {
		return nil
	}
	return err
}

func filesystemWatchIdentityMatches(alias filesystemWatchAlias) bool {
	var stat unix.Stat_t
	return unix.Stat(alias.path, &stat) == nil && alias.device == stat.Dev && alias.inode == stat.Ino
}

func sortedWatchAliases(watch *filesystemWatch) []filesystemWatchAlias {
	if watch == nil {
		return nil
	}
	aliases := make([]filesystemWatchAlias, 0, len(watch.aliases))
	for _, alias := range watch.aliases {
		aliases = append(aliases, alias)
	}
	sort.Slice(aliases, func(i, j int) bool {
		return aliases[i].path < aliases[j].path
	})
	return aliases
}

func librariesForPath(roots map[domain.LibraryName]string, path string) []domain.LibraryName {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil
	}
	absPath = filepath.Clean(absPath)
	names := make([]domain.LibraryName, 0, len(roots))
	for name, root := range roots {
		if pathWithinRoot(absPath, root) {
			names = append(names, name)
		}
	}
	sort.Slice(names, func(i, j int) bool {
		return names[i] < names[j]
	})
	return names
}

func pathWithinRoot(path string, root string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(path))
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func filesystemEventPaths(aliases []filesystemWatchAlias, name string) []string {
	unique := make(map[string]struct{}, len(aliases))
	for _, alias := range aliases {
		path := alias.path
		if name != "" {
			path = filepath.Join(path, name)
		}
		unique[filepath.Clean(path)] = struct{}{}
	}
	paths := make([]string, 0, len(unique))
	for path := range unique {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths
}

func (w *inotifyFilesystemWatcher) librariesFor(path string) []filesystemLibrary {
	w.mu.Lock()
	roots := make(map[domain.LibraryName]string, len(w.libraries))
	libraries := make(map[domain.LibraryName]filesystemLibrary, len(w.libraries))
	for name, library := range w.libraries {
		if library.root != "" {
			roots[name] = library.root
		}
		libraries[name] = library
	}
	w.mu.Unlock()

	names := librariesForPath(roots, path)
	matched := make([]filesystemLibrary, 0, len(names))
	for _, name := range names {
		matched = append(matched, libraries[name])
	}
	return matched
}

func (w *inotifyFilesystemWatcher) libraryNames() []domain.LibraryName {
	w.mu.Lock()
	names := make([]domain.LibraryName, 0, len(w.libraries))
	for name := range w.libraries {
		names = append(names, name)
	}
	w.mu.Unlock()
	sort.Slice(names, func(i, j int) bool {
		return names[i] < names[j]
	})
	return names
}

func queueFilesystemTrigger(batch filesystemTriggerBatch, trigger ScanTrigger) {
	if trigger.LibraryName == "" {
		return
	}
	current, exists := batch[trigger.LibraryName]
	if !exists {
		batch[trigger.LibraryName] = trigger
		return
	}
	batch[trigger.LibraryName] = strongerFilesystemTrigger(current, trigger)
}

func strongerFilesystemTrigger(current ScanTrigger, next ScanTrigger) ScanTrigger {
	return mergeScanTrigger(current, next)
}

func (w *inotifyFilesystemWatcher) publishTriggers(batch filesystemTriggerBatch) {
	if len(batch) == 0 {
		return
	}

	w.mu.Lock()
	w.triggerMu.Lock()
	published := false
	for name, trigger := range batch {
		if _, configured := w.libraries[name]; !configured {
			continue
		}
		current, exists := w.pendingTriggers[name]
		if exists {
			trigger = strongerFilesystemTrigger(current, trigger)
		}
		w.pendingTriggers[name] = trigger
		published = true
	}
	w.triggerMu.Unlock()
	w.mu.Unlock()
	if !published {
		return
	}
	select {
	case w.triggerReady <- struct{}{}:
	default:
	}
}

func (w *inotifyFilesystemWatcher) dispatchTriggers(ctx context.Context) {
	for {
		trigger, ok := w.takePendingTrigger()
		if !ok {
			select {
			case <-ctx.Done():
				return
			case <-w.triggerReady:
			}
			continue
		}
		select {
		case <-ctx.Done():
			return
		case w.triggers <- trigger:
		}
	}
}

func (w *inotifyFilesystemWatcher) takePendingTrigger() (ScanTrigger, bool) {
	w.triggerMu.Lock()
	defer w.triggerMu.Unlock()
	if len(w.pendingTriggers) == 0 {
		return ScanTrigger{}, false
	}
	names := make([]domain.LibraryName, 0, len(w.pendingTriggers))
	for name := range w.pendingTriggers {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		return names[i] < names[j]
	})
	name := names[0]
	trigger := w.pendingTriggers[name]
	delete(w.pendingTriggers, name)
	return trigger, true
}

func (w *inotifyFilesystemWatcher) clearPendingTriggers() {
	w.triggerMu.Lock()
	defer w.triggerMu.Unlock()
	clear(w.pendingTriggers)
}

func (w *inotifyFilesystemWatcher) requestReconcile() {
	select {
	case w.reconcileRequests <- struct{}{}:
	default:
	}
}

// anvilTransientPath reports whether a path is one of Anvil's own transient
// files: an artifact being staged, a replacement backup, or a handoff work
// file. They are never media and their writes must not disturb completion
// tracking.
func anvilTransientPath(path string) bool {
	if strings.HasSuffix(path, replacepkg.PartSuffix) || strings.HasSuffix(path, ".anvil.bak") {
		return true
	}
	for _, segment := range strings.Split(filepath.ToSlash(path), "/") {
		if segment == replacepkg.HandoffWorkDir {
			return true
		}
	}
	return false
}

func filesystemPathRelevant(library filesystemLibrary, path string, isDir bool) bool {
	rel, err := filepath.Rel(library.root, path)
	if err != nil {
		return true
	}
	rel = filepath.ToSlash(rel)
	if anvilTransientPath(path) {
		return false
	}
	// A subtitle file is an event for the video it belongs to, once the
	// library's flow embeds such files. The rules and the residue globs
	// judge that video when it is scanned, not the name of its subtitle
	// file. A pruned directory stays out of the library with all it holds.
	if !isDir && library.config.EmbedsSubtitleFiles && sidecar.IsSubtitleFile(rel) {
		dir := filepath.ToSlash(filepath.Dir(rel))
		return dir == "." || !library.rules.Prunes(dir, true)
	}
	// Both checks look at the directories above the path too, since their
	// descendants can still have old watches.
	if library.rules.Prunes(rel, isDir) {
		return false
	}
	if ignorable, err := ignorablePath(ignorableGlobs(library.config), rel, isDir); err == nil && ignorable {
		return false
	}
	if isDir {
		return true
	}
	if library.config.GroupsPackages() {
		return true
	}
	return LikelyMediaFile(rel)
}
