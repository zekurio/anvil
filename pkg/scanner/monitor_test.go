package scanner

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/zekurio/anvil/pkg/config"
	"github.com/zekurio/anvil/pkg/domain"
)

type scriptedScanner struct {
	fullResults []ScanResult
	pathResults []ScanResult
	fullErr     error
	pathErr     error
	fullCalls   int
	pathCalls   int
}

func (s *scriptedScanner) ScanLibrary(_ context.Context, _ config.LibraryConfig) (ScanResult, error) {
	s.fullCalls++
	if s.fullErr != nil {
		return ScanResult{}, s.fullErr
	}
	if len(s.fullResults) == 0 {
		return ScanResult{}, nil
	}
	result := s.fullResults[0]
	s.fullResults = s.fullResults[1:]
	return result, nil
}

func (s *scriptedScanner) ScanPaths(_ context.Context, _ config.LibraryConfig, _ []string) (ScanResult, error) {
	s.pathCalls++
	if s.pathErr != nil {
		return ScanResult{}, s.pathErr
	}
	if len(s.pathResults) == 0 {
		return ScanResult{}, nil
	}
	result := s.pathResults[0]
	s.pathResults = s.pathResults[1:]
	return result, nil
}

func stabilityMonitor(now time.Time, cfg config.Config, scanner LibraryScanner) *Monitor {
	return &Monitor{
		Scanner:        scanner,
		ConfigProvider: func() config.Config { return cfg },
		Debounce:       time.Second,
		Now:            func() time.Time { return now },
	}
}

// A targeted scan for one changed file must not postpone another file's
// stability rescan back to the scan interval.
func TestMonitorKeepsStabilityDeadlineAcrossTargetedScan(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	cfg := config.Default()
	cfg.Libraries = map[string]config.LibraryConfig{
		"downloads": {Name: "downloads", Path: "/downloads", StableFor: config.Duration{Duration: 5 * time.Minute}},
	}
	scanner := &scriptedScanner{pathResults: []ScanResult{{}}}
	monitor := stabilityMonitor(now, cfg, scanner)
	stableAt := now.Add(5 * time.Minute)
	monitor.pending = map[domain.LibraryName]ScanTrigger{
		"downloads": {LibraryName: "downloads", Reason: "filesystem", Path: "/downloads/b.mkv"},
	}
	monitor.fullDue = map[domain.LibraryName]time.Time{"downloads": now.Add(30 * time.Minute)}
	monitor.stableDue = map[domain.LibraryName]time.Time{"downloads": stableAt}
	schedules := map[domain.LibraryName]time.Time{"downloads": now}
	reasons := map[domain.LibraryName]string{"downloads": "filesystem"}

	if err := monitor.scanDue(context.Background(), cfg, schedules, reasons); err != nil {
		t.Fatal(err)
	}
	if scanner.pathCalls != 1 || scanner.fullCalls != 0 {
		t.Fatalf("scans: %d targeted, %d full; want 1 and 0", scanner.pathCalls, scanner.fullCalls)
	}
	if got := monitor.stableDue["downloads"]; !got.Equal(stableAt) {
		t.Fatalf("stability deadline = %v, want %v", got, stableAt)
	}
	if got := schedules["downloads"]; !got.Equal(stableAt) {
		t.Fatalf("next scan = %v, want the stability deadline %v", got, stableAt)
	}
	if len(monitor.pending) != 0 {
		t.Fatalf("stable targeted scan left paths pending: %+v", monitor.pending)
	}
}

func TestMonitorClearsStabilityDeadlineOnlyWhenProven(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	cfg := config.Default()
	cfg.Libraries = map[string]config.LibraryConfig{
		"downloads": {Name: "downloads", Path: "/downloads", StableFor: config.Duration{Duration: 5 * time.Minute}},
	}

	// A full scan that still finds unstable files keeps a retry deadline.
	unstable := &scriptedScanner{fullResults: []ScanResult{{SkippedUnstable: 2, NextStableAt: now.Add(10 * time.Minute)}}}
	monitor := stabilityMonitor(now, cfg, unstable)
	monitor.stableDue = map[domain.LibraryName]time.Time{"downloads": now.Add(5 * time.Minute)}
	schedules := map[domain.LibraryName]time.Time{"downloads": now}
	reasons := map[domain.LibraryName]string{"downloads": "filesystem"}
	if err := monitor.scanDue(context.Background(), cfg, schedules, reasons); err != nil {
		t.Fatal(err)
	}
	retryAt := now.Add(10*time.Minute + time.Second)
	if got := monitor.stableDue["downloads"]; !got.Equal(retryAt) {
		t.Fatalf("retry deadline = %v, want %v", got, retryAt)
	}
	if got := schedules["downloads"]; !got.Equal(retryAt) || reasons["downloads"] != "filesystem-stability" {
		t.Fatalf("next scan = %v (%q), want %v (filesystem-stability)", got, reasons["downloads"], retryAt)
	}

	// A full scan that finds everything stable clears it.
	stable := &scriptedScanner{fullResults: []ScanResult{{}}}
	monitor = stabilityMonitor(now, cfg, stable)
	monitor.stableDue = map[domain.LibraryName]time.Time{"downloads": now}
	schedules = map[domain.LibraryName]time.Time{"downloads": now}
	reasons = map[domain.LibraryName]string{"downloads": "stability"}
	if err := monitor.scanDue(context.Background(), cfg, schedules, reasons); err != nil {
		t.Fatal(err)
	}
	if _, ok := monitor.stableDue["downloads"]; ok {
		t.Fatal("a clean full scan kept a stability deadline")
	}
	if got := schedules["downloads"]; !got.Equal(now.Add(config.DefaultScanInterval)) {
		t.Fatalf("next scan = %v, want the scan interval", got)
	}

	// The targeted rescan of the unstable paths itself clears its deadline
	// once it finds them stable.
	cleanTarget := &scriptedScanner{pathResults: []ScanResult{{}}}
	monitor = stabilityMonitor(now, cfg, cleanTarget)
	monitor.pending = map[domain.LibraryName]ScanTrigger{
		"downloads": {LibraryName: "downloads", Reason: "filesystem", Path: "/downloads/a.mkv"},
	}
	monitor.fullDue = map[domain.LibraryName]time.Time{"downloads": now.Add(30 * time.Minute)}
	monitor.stableDue = map[domain.LibraryName]time.Time{"downloads": now}
	schedules = map[domain.LibraryName]time.Time{"downloads": now}
	reasons = map[domain.LibraryName]string{"downloads": "stability"}
	if err := monitor.scanDue(context.Background(), cfg, schedules, reasons); err != nil {
		t.Fatal(err)
	}
	if cleanTarget.pathCalls != 1 {
		t.Fatalf("targeted scans = %d, want 1", cleanTarget.pathCalls)
	}
	if _, ok := monitor.stableDue["downloads"]; ok {
		t.Fatal("a clean stability rescan kept its deadline")
	}
}

func TestMonitorRetainsPendingPathsAfterTargetedError(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	cfg := config.Default()
	cfg.Libraries = map[string]config.LibraryConfig{
		"downloads": {Name: "downloads", Path: "/downloads"},
	}
	scanner := &scriptedScanner{pathErr: errors.New("temporary failure")}
	monitor := stabilityMonitor(now, cfg, scanner)
	trigger := ScanTrigger{LibraryName: "downloads", Reason: "filesystem", Path: "/downloads/a.mkv"}
	monitor.pending = map[domain.LibraryName]ScanTrigger{"downloads": trigger}
	monitor.fullDue = map[domain.LibraryName]time.Time{"downloads": now.Add(30 * time.Minute)}
	schedules := map[domain.LibraryName]time.Time{"downloads": now}
	reasons := map[domain.LibraryName]string{"downloads": "filesystem"}

	if err := monitor.scanDue(context.Background(), cfg, schedules, reasons); err != nil {
		t.Fatal(err)
	}
	if scanner.pathCalls != 1 {
		t.Fatalf("targeted scans = %d, want 1", scanner.pathCalls)
	}
	kept, ok := monitor.pending["downloads"]
	if !ok {
		t.Fatal("a failed targeted scan dropped its pending paths")
	}
	if len(triggerPaths(kept)) != 1 || triggerPaths(kept)[0] != "/downloads/a.mkv" {
		t.Fatalf("pending paths = %v, want the failed path", triggerPaths(kept))
	}
}

// The start-up scan runs before the monitor. Its stability deadline is handed
// over so the rescan happens when the files become stable, not one scan
// interval later.
func TestMonitorSeedsInitialStabilityDeadline(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	cfg := config.Default()
	cfg.Libraries = map[string]config.LibraryConfig{
		"downloads": {Name: "downloads", Path: "/downloads"},
	}
	stableAt := now.Add(5 * time.Minute)
	monitor := &Monitor{
		ConfigProvider: func() config.Config { return cfg },
		Now:            func() time.Time { return now },
		InitialStableAt: map[string]time.Time{
			"downloads": stableAt,
			"deleted":   stableAt,
		},
	}
	monitor.resetState()
	if got := monitor.stableDue["downloads"]; !got.Equal(stableAt) {
		t.Fatalf("seeded stability deadline = %v, want %v", got, stableAt)
	}
	schedules := make(map[domain.LibraryName]time.Time)
	reasons := make(map[domain.LibraryName]string)
	monitor.reconcileSchedules(schedules, reasons)
	if got := schedules["downloads"]; !got.Equal(stableAt) {
		t.Fatalf("next scan = %v, want the seeded deadline %v", got, stableAt)
	}
	if got := monitor.fullDue["downloads"]; !got.Equal(now.Add(config.DefaultScanInterval)) {
		t.Fatalf("full scan deadline = %v, want the scan interval", got)
	}
	if _, ok := monitor.stableDue["deleted"]; ok {
		t.Fatal("a stability deadline for an unknown library was kept")
	}
}

func TestMonitorSkipsAndEvictsDisabledLibrary(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	cfg := config.Default()
	cfg.Libraries = map[string]config.LibraryConfig{
		"movies": {ID: 1, Name: "movies", Path: "/movies", Disabled: false},
	}
	scanner := &scriptedScanner{}
	monitor := stabilityMonitor(now, cfg, scanner)
	schedules := make(map[domain.LibraryName]time.Time)
	reasons := make(map[domain.LibraryName]string)
	monitor.reconcileSchedules(schedules, reasons)
	if _, ok := schedules["movies"]; !ok {
		t.Fatal("active library was not scheduled")
	}

	// Disabling evicts schedules and ignores filesystem triggers.
	cfg.Libraries["movies"] = config.LibraryConfig{ID: 1, Name: "movies", Path: "/movies", Disabled: true}
	monitor.reconcileSchedules(schedules, reasons)
	if _, ok := schedules["movies"]; ok {
		t.Fatal("disabled library stayed scheduled")
	}
	monitor.scheduleTrigger(cfg, schedules, reasons, ScanTrigger{LibraryName: "movies", Reason: "filesystem", Path: "/movies/a.mkv"})
	if _, ok := schedules["movies"]; ok {
		t.Fatal("filesystem trigger scheduled a disabled library")
	}
	if err := monitor.scanDue(context.Background(), cfg, schedules, reasons); err != nil {
		t.Fatal(err)
	}
	if scanner.fullCalls != 0 || scanner.pathCalls != 0 {
		t.Fatalf("disabled library was scanned: full=%d path=%d", scanner.fullCalls, scanner.pathCalls)
	}

	// Re-enabling schedules a fresh scan after the debounce window.
	cfg.Libraries["movies"] = config.LibraryConfig{ID: 1, Name: "movies", Path: "/movies", Disabled: false}
	monitor.reconcileSchedules(schedules, reasons)
	wantDue := now.Add(monitor.Debounce)
	if due, ok := schedules["movies"]; !ok || !due.Equal(wantDue) {
		t.Fatalf("re-enabled library schedule = %v (ok=%t), want %v", due, ok, wantDue)
	}
}
