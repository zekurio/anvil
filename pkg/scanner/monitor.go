package scanner

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zekurio/anvil/pkg/config"
	"github.com/zekurio/anvil/pkg/domain"
)

const (
	DefaultFilesystemEventDebounce = 2 * time.Second
	DefaultConfigReconcileInterval = 30 * time.Second
)

type LibraryScanner interface {
	ScanLibrary(context.Context, config.LibraryConfig) (ScanResult, error)
}

type pathScanner interface {
	ScanPaths(context.Context, config.LibraryConfig, []string) (ScanResult, error)
}

type ConfigProvider func() config.Config

type ScanTrigger struct {
	LibraryName domain.LibraryName
	Reason      string
	Path        string
	Paths       []string
	Completed   bool
}

type EventSource interface {
	Run(context.Context, ConfigProvider, chan<- ScanTrigger) error
}

type Monitor struct {
	pending map[domain.LibraryName]ScanTrigger
	fullDue map[domain.LibraryName]time.Time
	// stableDue is when a library needs its next stability rescan because its
	// last scan left files younger than stable_for. It is kept apart from
	// fullDue: an unrelated targeted scan must not postpone it back to the
	// scan interval.
	stableDue map[domain.LibraryName]time.Time
	// known is what the monitor last saw of every library, so it can tell a
	// library that was added or changed at runtime from one it already scans.
	known          map[domain.LibraryName]scanIdentity
	Scanner        LibraryScanner
	ConfigProvider ConfigProvider
	EventSource    EventSource
	// Reconfigured wakes the monitor as soon as the set of libraries changed,
	// instead of at its next reconcile tick. A nil channel never fires.
	Reconfigured      <-chan struct{}
	Debounce          time.Duration
	ReconcileInterval time.Duration
	Now               func() time.Time
	OnScan            func(config.LibraryConfig, string, ScanResult, error)
	OnEventError      func(error)
	// InitialStableAt seeds the next stability rescan of libraries that were
	// already scanned before the monitor started, such as the start-up scan.
	// Keys are library names; Run reads it once and ignores unknown ones.
	InitialStableAt map[string]time.Time
}

// scanIdentity is everything about a library that decides what a scan finds.
// Pausing a library or reassigning its flow changes none of it.
type scanIdentity struct {
	Path           string
	Rules          []config.Rule
	RuleFallback   string
	StableFor      config.Duration
	PackageMode    string
	IgnorableGlobs []string
	// EmbedsSubtitleFiles changes with the library's flow, not with the
	// library: a flow that starts to embed subtitle files makes every scan
	// look for them.
	EmbedsSubtitleFiles bool
}

func scanIdentityOf(library config.LibraryConfig) scanIdentity {
	return scanIdentity{
		Path:           library.Path,
		Rules:          library.Rules,
		RuleFallback:   config.NormalizeRuleFallback(library.RuleFallback),
		StableFor:      library.StableFor,
		PackageMode:    library.PackageMode,
		IgnorableGlobs: library.IgnorableGlobs,

		EmbedsSubtitleFiles: library.EmbedsSubtitleFiles,
	}
}

// resetState prepares the per-library scheduling state for Run. Stability
// deadlines handed over from a scan that ran before the monitor, such as the
// start-up scan, are adopted here so their rescan is not deferred to the scan
// interval.
func (m *Monitor) resetState() {
	m.pending = make(map[domain.LibraryName]ScanTrigger)
	m.fullDue = make(map[domain.LibraryName]time.Time)
	m.stableDue = make(map[domain.LibraryName]time.Time)
	for name, at := range m.InitialStableAt {
		if at.IsZero() {
			continue
		}
		m.stableDue[domain.LibraryName(name)] = at.UTC()
	}
	m.known = nil
}

func (m *Monitor) Run(ctx context.Context) error {
	if m.Scanner == nil {
		return errors.New("scanner monitor scanner is required")
	}
	if m.ConfigProvider == nil {
		return errors.New("scanner monitor config provider is required")
	}

	triggers := make(chan ScanTrigger, 256)
	eventSource := m.EventSource
	if eventSource == nil {
		eventSource = FilesystemEventSource{}
	}

	watcherCtx, stopWatcher := context.WithCancel(ctx)
	var watcherWG sync.WaitGroup
	watcherWG.Go(func() {
		err := eventSource.Run(watcherCtx, m.ConfigProvider, triggers)
		if err != nil && watcherCtx.Err() == nil {
			m.eventError(err)
		}
	})
	defer func() {
		stopWatcher()
		watcherWG.Wait()
	}()

	m.resetState()
	schedules := make(map[domain.LibraryName]time.Time)
	reasons := make(map[domain.LibraryName]string)
	cfg := m.reconcileSchedules(schedules, reasons)

	for {
		nextDue, hasDue := nextScheduledScan(schedules)
		var scanTimer *time.Timer
		var scanC <-chan time.Time
		if hasDue {
			scanTimer = time.NewTimer(durationUntil(m.now(), nextDue))
			scanC = scanTimer.C
		}
		reconcileTimer := time.NewTimer(m.reconcileInterval(cfg))

		select {
		case <-ctx.Done():
			stopTimer(scanTimer)
			stopTimer(reconcileTimer)
			return ctx.Err()
		case trigger := <-triggers:
			stopTimer(scanTimer)
			stopTimer(reconcileTimer)
			cfg = m.reconcileSchedules(schedules, reasons)
			m.scheduleTrigger(cfg, schedules, reasons, trigger)
		case <-reconcileTimer.C:
			stopTimer(scanTimer)
			cfg = m.reconcileSchedules(schedules, reasons)
		case <-m.Reconfigured:
			stopTimer(scanTimer)
			stopTimer(reconcileTimer)
			cfg = m.reconcileSchedules(schedules, reasons)
		case <-scanC:
			stopTimer(reconcileTimer)
			cfg = m.reconcileSchedules(schedules, reasons)
			if err := m.scanDue(ctx, cfg, schedules, reasons); err != nil {
				return err
			}
		}
	}
}

func (m *Monitor) reconcileSchedules(schedules map[domain.LibraryName]time.Time, reasons map[domain.LibraryName]string) config.Config {
	cfg := m.ConfigProvider()
	now := m.now()
	seen := make(map[domain.LibraryName]struct{}, len(cfg.Libraries))
	// The first reconcile only records what exists: whoever started the
	// monitor has already scanned those libraries.
	seeded := m.known != nil
	if !seeded {
		m.known = make(map[domain.LibraryName]scanIdentity, len(cfg.Libraries))
	}

	for name, library := range cfg.Libraries {
		if library.Disabled {
			continue
		}
		libraryName := domain.LibraryName(name)
		seen[libraryName] = struct{}{}
		next := now.Add(cfg.ScanIntervalForLibrary(libraryName))
		if m.fullDue != nil {
			if deadline, ok := m.fullDue[libraryName]; ok && deadline.Before(next) {
				next = deadline
			}
			m.fullDue[libraryName] = next
		}
		if deadline, ok := m.stableDue[libraryName]; ok && deadline.Before(next) {
			next = deadline
		}
		current, exists := schedules[libraryName]
		if !exists || current.IsZero() || current.After(next) {
			schedules[libraryName] = next
		}

		identity := scanIdentityOf(library)
		previous, known := m.known[libraryName]
		m.known[libraryName] = identity
		switch {
		case !seeded:
		case !known:
			m.scheduleFullScan(cfg, schedules, reasons, libraryName, "library-added")
		case !reflect.DeepEqual(previous, identity):
			m.scheduleFullScan(cfg, schedules, reasons, libraryName, "library-changed")
		}
	}
	for name := range schedules {
		if _, ok := seen[name]; !ok {
			delete(schedules, name)
			delete(reasons, name)
			delete(m.pending, name)
			delete(m.fullDue, name)
			delete(m.stableDue, name)
		}
	}
	for name := range m.stableDue {
		if _, ok := seen[name]; !ok {
			delete(m.stableDue, name)
		}
	}
	for name := range m.known {
		if _, ok := seen[name]; !ok {
			delete(m.known, name)
		}
	}

	return cfg
}

// scheduleFullScan brings a library's next scan forward to one debounce from
// now and makes it a full one. A library that was just created has never been
// scanned, and one whose path or rules changed needs every file judged again;
// neither can wait for the scan interval.
func (m *Monitor) scheduleFullScan(cfg config.Config, schedules map[domain.LibraryName]time.Time, reasons map[domain.LibraryName]string, name domain.LibraryName, reason string) {
	due := m.now().Add(m.debounce(cfg))
	if current, exists := schedules[name]; !exists || current.After(due) {
		schedules[name] = due
	}
	if m.fullDue != nil {
		m.fullDue[name] = due
	}
	// Paths collected for a targeted scan are covered by the full one.
	delete(m.pending, name)
	reasons[name] = reason
}

func (m *Monitor) scheduleTrigger(cfg config.Config, schedules map[domain.LibraryName]time.Time, reasons map[domain.LibraryName]string, trigger ScanTrigger) {
	if trigger.LibraryName == "" {
		return
	}
	library, ok := cfg.FindLibrary(trigger.LibraryName)
	if !ok || library.Disabled {
		return
	}
	if m.pending != nil {
		if current, exists := m.pending[trigger.LibraryName]; exists {
			trigger = mergeScanTrigger(current, trigger)
		}
		m.pending[trigger.LibraryName] = trigger
	}
	due := m.triggerDue(cfg, library, trigger)
	current, exists := schedules[trigger.LibraryName]
	if !exists || current.After(due) {
		schedules[trigger.LibraryName] = due
	}
	reason := strings.TrimSpace(trigger.Reason)
	if reason == "" {
		reason = "filesystem"
	}
	// A weaker event can follow a completion event before the debounced scan.
	// Keep the stronger reason while retaining the earliest scheduled time. The
	// reason affects scheduling and reporting only: Scanner still consults the
	// completion tracker, so a stale completion cannot make a changed file stable.
	if reasons[trigger.LibraryName] == "transfer-complete" && !trigger.Completed {
		return
	}
	reasons[trigger.LibraryName] = reason
}

func (m *Monitor) scanDue(ctx context.Context, cfg config.Config, schedules map[domain.LibraryName]time.Time, reasons map[domain.LibraryName]string) error {
	now := m.now()
	names := make([]domain.LibraryName, 0, len(schedules))
	for name, due := range schedules {
		if !due.After(now) {
			names = append(names, name)
		}
	}
	sort.Slice(names, func(i, j int) bool {
		return names[i] < names[j]
	})

	for _, name := range names {
		library, ok := cfg.FindLibrary(name)
		if !ok || library.Disabled {
			delete(schedules, name)
			delete(reasons, name)
			delete(m.pending, name)
			delete(m.fullDue, name)
			delete(m.stableDue, name)
			continue
		}
		reason := reasons[name]
		if reason == "" {
			reason = "timer"
		}
		trigger, pending := m.pending[name]
		paths := triggerPaths(trigger)
		targeted, supportsPaths := m.Scanner.(pathScanner)
		full := !pending || len(paths) == 0 || !supportsPaths
		if deadline, ok := m.fullDue[name]; !ok || !deadline.After(now) {
			full = true
		}
		stableDue, stableScheduled := m.stableDue[name]
		stableDueNow := stableScheduled && !stableDue.After(now)
		var result ScanResult
		var err error
		if full {
			result, err = m.Scanner.ScanLibrary(ctx, library)
		} else {
			result, err = targeted.ScanPaths(ctx, library, paths)
		}
		switch {
		case err != nil && !full:
			// A failed targeted scan must not lose the paths the event source
			// collected: the next scan of this library tries them again
			// instead of waiting for the scan interval to rediscover them.
			if m.pending != nil {
				m.pending[name] = trigger
			}
		default:
			delete(m.pending, name)
		}
		if err != nil && stableDueNow {
			// The stability rescan ran and failed. Dropping the deadline keeps
			// the monitor from retrying it in a tight loop; the next scan of
			// the library computes it again from what it finds.
			delete(m.stableDue, name)
		}
		if m.OnScan != nil {
			m.OnScan(library, reason, result, err)
		}
		if err != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		nextDue := m.now().Add(cfg.ScanIntervalForLibrary(name))
		if full && m.fullDue != nil {
			m.fullDue[name] = nextDue
		}
		if deadline, ok := m.fullDue[name]; ok && deadline.Before(nextDue) {
			nextDue = deadline
		}
		nextReason := ""
		if err == nil {
			if retryDue, ok := m.stabilityRetryDue(cfg, library, result); ok {
				// A targeted scan saw only its own paths, so keep the earliest
				// deadline already known: another unstable file may become
				// stable sooner than the one this scan saw. A full scan saw
				// everything and its result is authoritative.
				if !full {
					if earlier, exists := m.stableDue[name]; exists && earlier.Before(retryDue) {
						retryDue = earlier
					}
				}
				if m.stableDue == nil {
					m.stableDue = make(map[domain.LibraryName]time.Time)
				}
				m.stableDue[name] = retryDue
				if retryDue.Before(nextDue) {
					nextDue = retryDue
					nextReason = "stability"
					if filesystemReason(reason) {
						nextReason = "filesystem-stability"
					}
					slog.Info("scheduled stability rescan", "library", library.Name, "reason", nextReason, "due", nextDue, "skipped_unstable", result.SkippedUnstable)
				}
				if !full && m.pending != nil {
					m.pending[name] = trigger
				}
			} else if full || stableDueNow {
				// Only a full scan that saw everything stable, or the stability
				// rescan itself finishing clean, proves the deadline is met. An
				// unrelated targeted scan must leave another file's deadline
				// alone.
				delete(m.stableDue, name)
			}
		}
		if deadline, ok := m.stableDue[name]; ok && deadline.Before(nextDue) {
			nextDue = deadline
		}
		schedules[name] = nextDue
		if nextReason == "" {
			delete(reasons, name)
		} else {
			reasons[name] = nextReason
		}
	}

	return nil
}

func (m *Monitor) triggerDue(cfg config.Config, library config.LibraryConfig, trigger ScanTrigger) time.Time {
	// Discovery computes stability from all source files. Do not stat each
	// incoming event, which can repeat thousands of times during a write.
	return m.now().Add(m.debounce(cfg))
}

func (m *Monitor) stabilityRetryDue(cfg config.Config, library config.LibraryConfig, result ScanResult) (time.Time, bool) {
	if result.SkippedUnstable <= 0 {
		return time.Time{}, false
	}
	now := m.now()
	due := result.NextStableAt
	if due.IsZero() {
		stableFor := library.StableFor.Duration
		if stableFor <= 0 {
			return time.Time{}, false
		}
		due = now.Add(stableFor)
	}
	due = due.Add(m.debounce(cfg))
	if due.Before(now) {
		due = now
	}
	return due, true
}

func (m *Monitor) debounce(cfg config.Config) time.Duration {
	if m.Debounce > 0 {
		return m.Debounce
	}
	debounce := cfg.FilesystemEventDebounce()
	if debounce < 0 {
		return DefaultFilesystemEventDebounce
	}
	return debounce
}

func filesystemReason(reason string) bool {
	reason = strings.TrimSpace(reason)
	return reason == "filesystem" || strings.HasPrefix(reason, "filesystem-")
}

func (m *Monitor) reconcileInterval(cfg config.Config) time.Duration {
	if m.ReconcileInterval > 0 {
		return m.ReconcileInterval
	}
	interval := cfg.SchedulerInterval()
	if interval <= 0 {
		return DefaultConfigReconcileInterval
	}
	if interval > DefaultConfigReconcileInterval {
		return DefaultConfigReconcileInterval
	}
	return interval
}

func (m *Monitor) now() time.Time {
	if m.Now != nil {
		return m.Now().UTC()
	}
	return time.Now().UTC()
}

func (m *Monitor) eventError(err error) {
	if m.OnEventError != nil {
		m.OnEventError(err)
		return
	}
	slog.Error("filesystem event source stopped", "error", err)
}

type FilesystemEventSource struct {
	ReconcileInterval time.Duration
	Completion        *CompletionTracker
	// Reconfigured makes the source re-read the libraries at once, so the
	// root of a new library is watched and the watches of a deleted one are
	// dropped without waiting for the reconcile tick. A nil channel never
	// fires.
	Reconfigured <-chan struct{}
}

func nextScheduledScan(schedules map[domain.LibraryName]time.Time) (time.Time, bool) {
	var next time.Time
	for _, due := range schedules {
		if next.IsZero() || due.Before(next) {
			next = due
		}
	}
	return next, !next.IsZero()
}

func durationUntil(now time.Time, due time.Time) time.Duration {
	delay := due.Sub(now)
	if delay < 0 {
		return 0
	}
	return delay
}

func stopTimer(timer *time.Timer) {
	if timer == nil {
		return
	}
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
}

const scanPathLimit = 256

func triggerPaths(trigger ScanTrigger) []string {
	if len(trigger.Paths) > 0 {
		return trigger.Paths
	}
	if trigger.Path != "" {
		return []string{trigger.Path}
	}
	return nil
}

// Keep every changed path. A full scan bounds memory during event bursts.
func mergeScanTrigger(current, next ScanTrigger) ScanTrigger {
	left, right := triggerPaths(current), triggerPaths(next)
	if len(left) == 0 || len(right) == 0 {
		return ScanTrigger{LibraryName: current.LibraryName, Reason: "filesystem"}
	}
	paths := make(map[string]struct{}, len(left)+len(right))
	for _, path := range left {
		paths[path] = struct{}{}
	}
	for _, path := range right {
		paths[path] = struct{}{}
	}
	if len(paths) > scanPathLimit {
		return ScanTrigger{LibraryName: current.LibraryName, Reason: "filesystem"}
	}
	result := current
	if next.Completed {
		result = next
	}
	result.Paths = make([]string, 0, len(paths))
	for path := range paths {
		result.Paths = append(result.Paths, path)
	}
	sort.Strings(result.Paths)
	return result
}
