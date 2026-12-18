package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/zekurio/anvil/internal/textout"
	"github.com/zekurio/anvil/pkg/config"
	"github.com/zekurio/anvil/pkg/controlapi"
	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/ffmpeg"
	"github.com/zekurio/anvil/pkg/metadata"
	"github.com/zekurio/anvil/pkg/scanner"
	"github.com/zekurio/anvil/pkg/scheduler"
	"github.com/zekurio/anvil/pkg/staging"
	"github.com/zekurio/anvil/pkg/store"
	"github.com/zekurio/anvil/pkg/webapi"
	"github.com/zekurio/anvil/pkg/worker"
)

// anvild owns the daemon and the two things that are intrinsically local and
// read-only: validating a config file and planning against it. Everything that
// touches live state moved to anvilctl, which asks the running daemon, because
// a second process writing the daemon's database is a data-safety problem, not
// a convenience.
const (
	commandRun         = "run"
	commandCheckConfig = "check-config"
	commandPreflight   = "preflight"
	commandHelp        = "help"
)

// movedCommands maps every operator command anvild used to run directly against
// SQLite to its anvilctl replacement. They are still recognized so an operator
// who types the old form is told exactly what to run, instead of getting
// "unknown command" or, far worse, a second writer on a live database.
var movedCommands = map[string]string{
	"scan":             "anvilctl scan [LIBRARY]",
	"jobs":             "anvilctl jobs [--library NAME] [--state STATE,...]",
	"stats":            "anvilctl stats [LIBRARY]",
	"inspect":          "anvilctl show JOB_ID_OR_SLUG",
	"retry":            "anvilctl retry JOB_ID_OR_SLUG... | anvilctl retry --failed",
	"recover":          "anvilctl recover",
	"cleanup-staging":  "anvilctl staging cleanup [--older-than DURATION] [--dry-run]",
	"backup":           "anvilctl backup DESTINATION",
	"prune-jobs":       "anvilctl prune [--library NAME] [--state STATE,...] [--apply]",
	"force-occurrence": "anvilctl requeue --library NAME RELATIVE_PATH",
}

var activeLogLevel slog.LevelVar

type options struct {
	command         string
	configPath      string
	daemonMode      bool
	checkConfig     bool
	shutdownPolicy  string
	shutdownTimeout string
	libraryName     string
	preflightLimit  int
	jsonOutput      bool
	showConfig      bool
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		slog.Error("anvild failed", "error", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	return runWithContext(context.Background(), args)
}

func runWithContext(ctx context.Context, args []string) error {
	opts, err := parseOptions(args)
	if err != nil {
		return err
	}
	if opts.command == commandHelp {
		return writeUsage(os.Stdout)
	}

	cfg, err := loadRuntimeConfig(opts.configPath, opts)
	if err != nil {
		return err
	}
	if err := configureLogging(cfg.Daemon.LogLevel); err != nil {
		return err
	}

	return dispatchCommand(ctx, cfg, opts)
}

func dispatchCommand(ctx context.Context, cfg config.Config, opts options) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	switch opts.command {
	case commandRun:
		return runDaemon(ctx, cfg, opts)
	case commandCheckConfig:
		return runCheckConfig(cfg, opts)
	case commandPreflight:
		return runPreflightCommand(ctx, cfg, opts)
	default:
		return fmt.Errorf("unknown command %q", opts.command)
	}
}

// movedCommandError explains where a command went. It is an error rather than a
// silent forward so nothing keeps depending on anvild for live state.
func movedCommandError(command string, replacement string) error {
	return fmt.Errorf("%q moved to the control client, because the running daemon owns the database: use %q", command, replacement)
}

func parseOptions(args []string) (options, error) {
	opts := options{command: commandRun}
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		opts.command = commandHelp
		return opts, nil
	}

	globals := flag.NewFlagSet("anvild", flag.ContinueOnError)
	globals.SetOutput(os.Stderr)
	addGlobalFlags(globals, &opts)
	globals.BoolVar(&opts.checkConfig, "check-config", false, "load and validate config, then exit")
	if err := globals.Parse(args); err != nil {
		return options{}, err
	}
	remaining := globals.Args()
	if opts.checkConfig {
		if len(remaining) > 0 {
			return options{}, fmt.Errorf("--check-config does not accept arguments: %v", remaining)
		}
		opts.command = commandCheckConfig
		return opts, nil
	}
	if len(remaining) == 0 {
		return opts, nil
	}
	if replacement, moved := movedCommands[remaining[0]]; moved {
		return options{}, movedCommandError(remaining[0], replacement)
	}
	if !isCommand(remaining[0]) {
		return options{}, fmt.Errorf("unexpected arguments: %v", remaining)
	}
	opts.command = remaining[0]
	return parseCommandOptions(opts, remaining[1:])
}

func parseCommandOptions(opts options, args []string) (options, error) {
	flags := flag.NewFlagSet("anvild "+opts.command, flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	addConfigFlag(flags, &opts)

	switch opts.command {
	case commandRun:
		flags.BoolVar(&opts.daemonMode, "daemon", opts.daemonMode, "run in daemon mode")
		addShutdownFlags(flags, &opts)
	case commandCheckConfig:
		flags.BoolVar(&opts.showConfig, "show", false, "write the effective config as TOML")
	case commandPreflight:
		flags.StringVar(&opts.libraryName, "library", "", "preflight one configured library")
		flags.IntVar(&opts.preflightLimit, "limit", 0, "maximum candidates to show; 0 means no limit")
		flags.BoolVar(&opts.jsonOutput, "json", false, "write JSON output")
	case commandHelp:
	default:
		return options{}, fmt.Errorf("unknown command %q", opts.command)
	}
	if err := flags.Parse(args); err != nil {
		return options{}, err
	}

	if opts.command == commandPreflight && opts.preflightLimit < 0 {
		return options{}, errors.New("preflight --limit must be non-negative")
	}
	if flags.NArg() > 0 {
		return options{}, fmt.Errorf("%s does not accept arguments: %v", opts.command, flags.Args())
	}
	return opts, nil
}

func addGlobalFlags(flags *flag.FlagSet, opts *options) {
	addConfigFlag(flags, opts)
	flags.BoolVar(&opts.daemonMode, "daemon", false, "run in daemon mode")
	addShutdownFlags(flags, opts)
}

func addConfigFlag(flags *flag.FlagSet, opts *options) {
	flags.StringVar(&opts.configPath, "config", opts.configPath, "path to TOML config file")
}

func addShutdownFlags(flags *flag.FlagSet, opts *options) {
	flags.StringVar(&opts.shutdownPolicy, "shutdown-policy", opts.shutdownPolicy, "override shutdown policy: drain or cancel")
	flags.StringVar(&opts.shutdownTimeout, "shutdown-timeout", opts.shutdownTimeout, "override maximum graceful shutdown wait; 0s waits indefinitely")
}

type shutdownRequest struct {
	signal os.Signal
	err    error
}

func runDaemon(ctx context.Context, cfg config.Config, opts options) error {
	startedAt := time.Now().UTC()
	serviceCtx, stopServices, workerCtx, stopWorkers := daemonContexts(ctx)
	defer stopServices()
	defer stopWorkers()

	shutdownSignals := make(chan os.Signal, 2)
	reloadSignals := make(chan os.Signal, 1)
	signal.Notify(shutdownSignals, os.Interrupt, syscall.SIGTERM)
	signal.Notify(reloadSignals, syscall.SIGHUP)
	defer signal.Stop(shutdownSignals)
	defer signal.Stop(reloadSignals)
	stopSignalWatcher := make(chan struct{})
	defer close(stopSignalWatcher)
	shutdown := watchShutdown(ctx, shutdownSignals, stopSignalWatcher, stopServices)

	mode := "foreground"
	if opts.daemonMode {
		mode = "daemon"
	}

	// Ownership is claimed before anything else, and the control socket is
	// claimed before any start-up side effect. A second daemon on the same
	// store used to recover stale jobs and sweep staging directories out from
	// under the running one, and only then discover the live socket and exit.
	ownership, err := acquireDaemonOwnership(cfg.Daemon.StorePath)
	if err != nil {
		return err
	}
	defer func() {
		if err := ownership.release(); err != nil {
			slog.Error("release daemon ownership", "error", err)
		}
	}()
	listener, releaseSocket, err := controlapi.ListenUnix(cfg.Daemon.ControlSocket)
	if err != nil {
		return err
	}
	defer func() {
		if err := releaseSocket(); err != nil {
			slog.Error("clean up control socket", "error", err)
		}
	}()

	// The web UI's address and password are the last things that can fail
	// for reasons outside the store, so they are settled before the store is
	// opened: a start that fails on them leaves the store as it was, without
	// a migration. Nothing is served until the snapshot exists, further down.
	var webClaimed webClaim
	if cfg.Web.Enabled {
		webClaimed, err = claimWeb(serviceCtx, cfg)
		if err != nil {
			return err
		}
		defer func() {
			if err := webClaimed.release(); err != nil {
				slog.Error("release web listener", "error", err)
			}
		}()
	}

	if cfg.Daemon.StoreOnScratch() {
		slog.Warn(config.StoreOnScratchWarning, "store_path", cfg.Daemon.StorePath)
	}
	state, err := openStore(serviceCtx, cfg)
	if err != nil {
		return err
	}
	defer closeStore(state)

	// loaded is what anvil.toml and the command line say. The daemon settings
	// saved in the web UI apply from here on, before recovery reads
	// max_attempts and the sweep reads staging_cleanup_age.
	loaded := cfg
	if cfg, err = withStoredDaemonSettings(serviceCtx, loaded, state); err != nil {
		return err
	}
	if _, err := applyLogLevel(&activeLogLevel, cfg.Daemon.LogLevel); err != nil {
		return err
	}

	// Recovery goes through the job service even this early, so a job it ends
	// has its part file reclaimed like one the recovery loop ends later. It
	// needs nothing of the service but the store and the attempt limit.
	//
	// Every lease is released, not only the expired ones: the ownership lock
	// says no other daemon uses the store, and no worker runs yet, so each
	// lease belongs to a process that is gone.
	recovered, err := controlapi.Service{Store: state, Config: func() config.Config { return cfg }}.RecoverAllLeasedJobs(serviceCtx)
	if err != nil {
		return err
	}

	runConfiguredStagingCleanup(serviceCtx, cfg, state)

	// Libraries, flows, and arr connections live in the store. An installation
	// that still has them in anvil.toml gets them moved over once, and only
	// then is the snapshot built that every loop below reads.
	if err := importLegacyConfig(serviceCtx, cfg, state); err != nil {
		return err
	}
	warnLegacySections(cfg)
	runtimeCfg := newRuntimeConfig(state, &activeLogLevel)
	runtimeCfg.probeEncoders = (ffmpeg.EncoderProber{}).Probe
	defer func() {
		stopServices()
		runtimeCfg.probeWorkers.Wait()
	}()
	if err := runtimeCfg.Reload(serviceCtx, loaded); err != nil {
		return err
	}
	cfg = runtimeCfg.Get()
	monitorReconfigured, watcherReconfigured, schedulerReconfigured := runtimeCfg.Reconfigured(), runtimeCfg.Reconfigured(), runtimeCfg.Reconfigured()

	slog.Info("starting anvild", "mode", mode, "config", configPathLabel(opts.configPath), "temp_dir", cfg.Daemon.TempDir, "store", cfg.Daemon.StorePath, "control_socket", cfg.Daemon.ControlSocket, "workers", cfg.Daemon.WorkerCount, "threads", cfg.Daemon.TotalThreads, "filesystem_event_debounce", cfg.FilesystemEventDebounce(), "shutdown_policy", cfg.Daemon.ShutdownPolicy, "shutdown_timeout", cfg.Daemon.ShutdownTimeout, "log_level", cfg.Daemon.LogLevel, "recovered_jobs", recovered)
	logConfiguredWork(cfg)

	var wg sync.WaitGroup
	var plannerRef atomic.Pointer[scheduler.Scheduler]
	completion := &scanner.CompletionTracker{}
	progress := &worker.ProgressTracker{}
	jobs := newControlService(controlServiceDeps{
		store:      state,
		config:     runtimeCfg.Get,
		startedAt:  startedAt,
		completion: completion,
		activeWorkers: func() int {
			planner := plannerRef.Load()
			if planner == nil {
				return 0
			}
			return planner.ActiveCount()
		},
		cancelJob: func(jobID domain.JobID) bool {
			planner := plannerRef.Load()
			if planner == nil {
				return false
			}
			return planner.CancelJob(jobID)
		},
		cancelLease: func(workerID string) bool {
			planner := plannerRef.Load()
			if planner == nil {
				return false
			}
			return planner.CancelWorker(workerID, scheduler.ErrLeaseRecovered)
		},
		runningJobs: func(library domain.LibraryName) []domain.JobID {
			planner := plannerRef.Load()
			if planner == nil {
				return nil
			}
			return planner.RunningJobs(library)
		},
	})

	// The address was bound before the store was opened. Serving starts only
	// here, once the store is open, recovered, and imported into, and the
	// snapshot the UI is served from exists.
	var webServer *webapi.Server
	if cfg.Web.Enabled {
		webServer = newWebServer(webClaimed.password, webServiceDeps{
			store: state, jobs: jobs, runtime: runtimeCfg, progress: progress, configPath: opts.configPath,
			basePath: cfg.Web.BasePath,
		})
		startWebService(serviceCtx, &wg, webClaimed.listener, webServer, cfg)
	} else {
		slog.Info("web UI is disabled (web.enabled = false)")
	}

	control := startControlService(serviceCtx, &wg, listener, jobs)
	startReloadLoop(serviceCtx, &wg, opts, runtimeCfg, webServer, reloadSignals)
	initialStableAt := runInitialScan(serviceCtx, runtimeCfg.Get(), state, completion, jobs)
	startRecoveryLoop(serviceCtx, &wg, runtimeCfg.Get, jobs)
	planner := startSchedulerLoop(serviceCtx, workerCtx, &wg, runtimeCfg, state, progress, schedulerReconfigured)
	plannerRef.Store(planner)
	startScannerLoop(serviceCtx, &wg, runtimeCfg.Get, state, completion, jobs, planner.ActiveCount, initialStableAt, monitorReconfigured, watcherReconfigured)

	request := awaitShutdown(shutdown, control, stopServices)
	shutdownCfg := runtimeCfg.Get()
	if request.err != nil {
		slog.Info("stopping anvild", "reason", request.err, "policy", shutdownCfg.Daemon.ShutdownPolicy)
	} else {
		slog.Info("stopping anvild", "signal", request.signal.String(), "policy", shutdownCfg.Daemon.ShutdownPolicy)
	}
	if shutdownCfg.Daemon.ShutdownPolicy == "cancel" {
		stopWorkers()
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		wg.Wait()
		planner.Wait()
	}()

	if err := waitForShutdown(done, shutdownSignals, shutdownCfg.ShutdownTimeout(), stopWorkers); err != nil {
		return err
	}
	return nil
}

// watchShutdown turns the first shutdown signal or parent cancellation into a
// shutdown request and stops the services. Closing stop ends the watch
// without a request.
func watchShutdown(ctx context.Context, signals <-chan os.Signal, stop <-chan struct{}, stopServices context.CancelFunc) <-chan shutdownRequest {
	shutdown := make(chan shutdownRequest, 1)
	go func() {
		var request shutdownRequest
		select {
		case sig := <-signals:
			request.signal = sig
		case <-ctx.Done():
			request.err = ctx.Err()
		case <-stop:
			return
		}
		shutdown <- request
		stopServices()
	}()
	return shutdown
}

// awaitShutdown blocks until the daemon has to stop, either by request or
// because the control service failed.
func awaitShutdown(shutdown <-chan shutdownRequest, control <-chan error, stopServices context.CancelFunc) shutdownRequest {
	select {
	case request := <-shutdown:
		return request
	case err, ok := <-control:
		if !ok || err == nil {
			// The control service only stops cleanly because the service
			// context was canceled, and whoever canceled it has already queued
			// the real shutdown reason. Reporting the stop itself would replace
			// that reason with a nil error.
			return <-shutdown
		}
		stopServices()
		return shutdownRequest{err: fmt.Errorf("control service stopped: %w", err)}
	}
}

func daemonContexts(ctx context.Context) (context.Context, context.CancelFunc, context.Context, context.CancelFunc) {
	serviceCtx, stopServices := context.WithCancel(ctx)
	workerCtx, stopWorkers := context.WithCancel(context.WithoutCancel(ctx))
	return serviceCtx, stopServices, workerCtx, stopWorkers
}

func waitForShutdown(done <-chan struct{}, signals <-chan os.Signal, timeout time.Duration, stopWorkers context.CancelFunc) error {
	var timeoutC <-chan time.Time
	var timer *time.Timer
	if timeout > 0 {
		timer = time.NewTimer(timeout)
		timeoutC = timer.C
		defer timer.Stop()
	}

	workersCanceled := false
	for {
		select {
		case <-done:
			slog.Info("anvild stopped")
			return nil
		case sig := <-signals:
			if !workersCanceled {
				slog.Warn("forcing active workers to cancel after additional shutdown signal", "signal", sig.String())
				stopWorkers()
				workersCanceled = true
			}
		case <-timeoutC:
			if !workersCanceled {
				slog.Warn("shutdown timeout elapsed; canceling active workers")
				stopWorkers()
				workersCanceled = true
			}
			timeoutC = nil
		}
	}
}

func openStore(ctx context.Context, cfg config.Config) (*store.SQLiteStore, error) {
	return store.Open(ctx, cfg.Daemon.StorePath)
}

func closeStore(state *store.SQLiteStore) {
	if err := state.Close(); err != nil {
		slog.Error("close store", "error", err)
	}
}

func logConfiguredWork(cfg config.Config) {
	if len(cfg.Libraries) == 0 {
		slog.Info("no libraries yet; scanner and scheduler stay idle until one is added in the web UI")
		return
	}

	for name, library := range cfg.Libraries {
		slog.Info("library loaded", "id", library.ID, "name", name, "path", library.Path, "flow_id", library.FlowID, "paused", library.Paused, "disabled", library.Disabled, "scan_interval", cfg.ScanIntervalForLibrary(domain.LibraryName(name)))
	}
	slog.Info("scanner, scheduler, worker, and built-in media pipeline are enabled")
}

// runInitialScan scans every library once, reclaims part files of jobs it
// skipped, and returns per-library stability deadlines so the monitor can
// rescan unstable files on time instead of waiting a full scan_interval.
func runInitialScan(ctx context.Context, cfg config.Config, state *store.SQLiteStore, completion *scanner.CompletionTracker, jobs controlapi.Service) map[string]time.Time {
	result, err := scanner.Scanner{Store: state, Completion: completion}.Scan(ctx, cfg)
	jobs.ReclaimEndedJobs(ctx, result.ReclaimJobs())
	if err != nil {
		slog.Error("initial scan failed", "error", err)
		return result.LibraryNextStableAt
	}
	logScanComplete("initial scan complete", "", "", result)
	return result.LibraryNextStableAt
}

func logScanComplete(message string, library string, reason string, result scanner.ScanResult) {
	args := []any{
		"libraries", result.Libraries,
		"sources", result.Sources,
		"assets", result.Assets,
		"enqueued_jobs", result.EnqueuedJobs,
		"existing_jobs", result.ExistingJobs,
		"skipped_ignored", result.SkippedIgnored,
		"skipped_unstable", result.SkippedUnstable,
		"denied_jobs", len(result.DeniedJobs),
	}
	if library != "" {
		args = append([]any{"library", library}, args...)
	}
	if reason != "" {
		args = append([]any{"reason", reason}, args...)
	}
	if !result.NextStableAt.IsZero() {
		args = append(args, "next_stable_at", result.NextStableAt)
	}
	slog.Info(message, args...)
}

func startReloadLoop(ctx context.Context, wg *sync.WaitGroup, opts options, runtimeCfg *runtimeConfig, webServer *webapi.Server, reloadSignals <-chan os.Signal) {
	wg.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-reloadSignals:
				current := runtimeCfg.Get()
				next, err := loadRuntimeConfig(opts.configPath, opts)
				if err != nil {
					slog.Error("config reload failed", "error", err)
					continue
				}
				if err := validateReload(current, next); err != nil {
					slog.Error("config reload rejected", "error", err)
					continue
				}
				// The password is read before anything is applied: a password
				// file that went missing rejects the whole reload and leaves
				// the old password in force.
				password := ""
				if webServer != nil {
					if password, err = next.Web.LoadPassword(); err != nil {
						slog.Error("config reload rejected", "error", err)
						continue
					}
				}
				// SIGHUP re-reads both halves: the process settings from
				// anvil.toml and, merged into them, the daemon settings, the
				// libraries, and the Arr connections from the store. A value
				// saved in the web UI therefore survives a reload, and the
				// merged log level is the one that applies.
				if err := runtimeCfg.Reload(ctx, next); err != nil {
					slog.Error("config reload failed", "error", err)
					continue
				}
				if webServer != nil {
					webServer.SetPassword(password)
				}
				warnLegacySections(next)
				reloaded := runtimeCfg.Get()
				slog.Info("config reloaded", "config", configPathLabel(opts.configPath), "libraries", len(reloaded.Libraries), "workers", reloaded.Daemon.WorkerCount, "threads", reloaded.Daemon.TotalThreads, "filesystem_event_debounce", reloaded.FilesystemEventDebounce(), "log_level", reloaded.Daemon.LogLevel)
			}
		}
	})
}

func configureLogging(logLevel string) error {
	if _, err := applyLogLevel(&activeLogLevel, logLevel); err != nil {
		return err
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: &activeLogLevel})))
	return nil
}

func applyLogLevel(levelVar *slog.LevelVar, logLevel string) (string, error) {
	level, normalized, err := parseLogLevel(logLevel)
	if err != nil {
		return "", err
	}
	levelVar.Set(level)
	return normalized, nil
}

func parseLogLevel(logLevel string) (slog.Level, string, error) {
	normalized, ok := config.NormalizeLogLevel(logLevel)
	if !ok {
		return 0, "", fmt.Errorf("daemon.log_level %q is invalid (must be debug, info, warn, or error)", logLevel)
	}

	switch normalized {
	case "debug":
		return slog.LevelDebug, normalized, nil
	case "info":
		return slog.LevelInfo, normalized, nil
	case "warn":
		return slog.LevelWarn, normalized, nil
	case "error":
		return slog.LevelError, normalized, nil
	default:
		return 0, "", fmt.Errorf("daemon.log_level %q is invalid (must be debug, info, warn, or error)", logLevel)
	}
}

func startScannerLoop(ctx context.Context, wg *sync.WaitGroup, cfgProvider func() config.Config, state *store.SQLiteStore, completion *scanner.CompletionTracker, jobs controlapi.Service, activeWorkers func() int, initialStableAt map[string]time.Time, monitorReconfigured, watcherReconfigured <-chan struct{}) {
	monitor := &scanner.Monitor{
		Scanner:         scanner.Scanner{Store: state, Completion: completion},
		ConfigProvider:  cfgProvider,
		EventSource:     &scanner.FilesystemEventSource{Completion: completion, Reconfigured: watcherReconfigured},
		Reconfigured:    monitorReconfigured,
		InitialStableAt: initialStableAt,
		OnScan: func(library config.LibraryConfig, reason string, result scanner.ScanResult, err error) {
			jobs.ReclaimEndedJobs(ctx, result.ReclaimJobs())
			if err != nil {
				slog.Error("scan failed", "library", library.Name, "reason", reason, "error", err)
				return
			}
			logScanComplete("scan complete", library.Name, reason, result)
			observeQueueHealth(ctx, state, library.Name, reason, result, activeWorkers())
		},
		OnEventError: func(err error) {
			if !errors.Is(err, context.Canceled) {
				slog.Error("filesystem scanner stopped", "error", err)
			}
		},
	}

	wg.Go(func() {
		if err := monitor.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			slog.Error("scanner monitor stopped", "error", err)
		}
	})
}

func startRecoveryLoop(ctx context.Context, wg *sync.WaitGroup, cfgProvider func() config.Config, jobs controlapi.Service) {
	wg.Go(func() {
		for {
			cfg := cfgProvider()
			timer := time.NewTimer(cfg.SchedulerInterval())
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
				recovered, err := jobs.RecoverStaleJobs(ctx)
				if err != nil {
					slog.Error("stale job recovery failed", "error", err)
					continue
				}
				if recovered > 0 {
					slog.Info("stale jobs recovered", "count", recovered)
				}
			}
		}
	})
}

func startSchedulerLoop(ctx context.Context, workerCtx context.Context, wg *sync.WaitGroup, runtime *runtimeConfig, state *store.SQLiteStore, progress *worker.ProgressTracker, reconfigured <-chan struct{}) *scheduler.Scheduler {
	cfgProvider := runtime.Get
	runner := worker.Runner{
		Store:            state,
		ConfigProvider:   cfgProvider,
		MetadataResolver: metadata.Resolver{},
		Pipeline:         worker.DefaultPipeline(cfgProvider().Daemon.TempDir, state, runtime.Encoders, state),
		Progress:         progress,
		TempDir:          cfgProvider().Daemon.TempDir,
	}
	planner := &scheduler.Scheduler{
		Store:          state,
		Worker:         runner,
		ConfigProvider: cfgProvider,
		WorkerContext:  workerCtx,
		Reconfigured:   reconfigured,
	}

	wg.Go(func() {
		if err := planner.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			slog.Error("scheduler stopped", "error", err)
		}
	})
	return planner
}

func loadRuntimeConfig(path string, opts options) (config.Config, error) {
	cfg, err := config.Load(path)
	if err != nil {
		return config.Config{}, err
	}
	// An option pins its key like the file does, and wins over it: a value
	// saved in the web UI must not override what the operator started with.
	sources := maps.Clone(cfg.DaemonSources)
	if sources == nil {
		sources = map[string]string{}
	}
	if opts.shutdownPolicy != "" {
		cfg.Daemon.ShutdownPolicy = opts.shutdownPolicy
		sources["shutdown_policy"] = config.SourceFlag
	}
	if opts.shutdownTimeout != "" {
		timeout, err := time.ParseDuration(opts.shutdownTimeout)
		if err != nil {
			return config.Config{}, fmt.Errorf("parse --shutdown-timeout: %w", err)
		}
		cfg.Daemon.ShutdownTimeout = config.Duration{Duration: timeout}
		sources["shutdown_timeout"] = config.SourceFlag
	}
	cfg.DaemonSources = sources
	if err := cfg.Validate(); err != nil {
		return config.Config{}, err
	}
	return cfg, nil
}

func validateReload(current config.Config, next config.Config) error {
	if current.Daemon.StorePath != next.Daemon.StorePath {
		return fmt.Errorf("daemon.store_path changes require restart: %q -> %q", current.Daemon.StorePath, next.Daemon.StorePath)
	}
	if current.Daemon.TempDir != next.Daemon.TempDir {
		return fmt.Errorf("daemon.temp_dir changes require restart: %q -> %q", current.Daemon.TempDir, next.Daemon.TempDir)
	}
	if current.Daemon.ControlSocket != next.Daemon.ControlSocket {
		return fmt.Errorf("daemon.control_socket changes require restart: %q -> %q", current.Daemon.ControlSocket, next.Daemon.ControlSocket)
	}
	if current.Web.Enabled != next.Web.Enabled {
		return fmt.Errorf("web.enabled changes require restart: %t -> %t", current.Web.Enabled, next.Web.Enabled)
	}
	if next.Web.Enabled && current.Web.Listen != next.Web.Listen {
		return fmt.Errorf("web.listen changes require restart: %q -> %q", current.Web.Listen, next.Web.Listen)
	}
	if next.Web.Enabled && current.Web.BasePath != next.Web.BasePath {
		return fmt.Errorf("web.base_path changes require restart: %q -> %q", current.Web.BasePath, next.Web.BasePath)
	}
	return nil
}

// runConfiguredStagingCleanup sweeps leftovers from a previous run at start-up.
// It goes through the same protected sweep the control command uses, so the two
// can never disagree about which staging directories belong to work that is
// still alive: a crash can leave both the directory and the job that owns it
// behind, and recovery needs the staged artifact the publish journal names.
func runConfiguredStagingCleanup(ctx context.Context, cfg config.Config, state *store.SQLiteStore) {
	age := cfg.StagingCleanupAge()
	if age <= 0 {
		return
	}
	result, err := controlapi.SweepStaging(ctx, state, staging.Root(cfg.Daemon.TempDir), controlapi.StagingSweep{
		OlderThan: age,
		Now:       time.Now().UTC(),
	})
	if err != nil {
		slog.Error("staging cleanup skipped", "error", err)
		return
	}
	slog.Info("staging cleanup complete", "candidates", result.Candidates, "removed", result.Removed, "skipped", result.Skipped, "protected", result.Protected, "errors", len(result.Errors))
	for _, message := range result.Errors {
		slog.Error("staging cleanup error", "error", message)
	}
}

func isCommand(value string) bool {
	switch value {
	case commandRun, commandCheckConfig, commandPreflight, commandHelp:
		return true
	default:
		return false
	}
}

func writeUsage(out io.Writer) error {
	return textout.Write(out, func(w *textout.Writer) {
		w.Println(`Usage:
  anvild [--config PATH] [--daemon] [--shutdown-policy drain|cancel] [--shutdown-timeout DURATION]
  anvild run [--config PATH] [--daemon] [--shutdown-policy drain|cancel] [--shutdown-timeout DURATION]
  anvild check-config [--config PATH] [--show]
  anvild preflight [--config PATH] [--library NAME] [--limit N] [--json]

anvild is the service binary: it owns the config it is running, the SQLite
store, staging, and publication, and it serves the web UI (web.listen,
127.0.0.1:8484 unless configured), where libraries, flows, and Arr connections
are managed. check-config and preflight stay here because both are local,
read-only, and useful before a daemon exists.

Every live operation is asked of the running daemon with anvilctl:

  anvilctl status
  anvilctl version
  anvilctl libraries
  anvilctl flows
  anvilctl jobs
  anvilctl show JOB_ID_OR_SLUG
  anvilctl cancel [JOB_ID_OR_SLUG...]
  anvilctl retry JOB_ID_OR_SLUG... | anvilctl retry --failed
  anvilctl prune [--library NAME] [--state STATE,...] [--apply]
  anvilctl recover
  anvilctl scan [LIBRARY]
  anvilctl stats [LIBRARY]
  anvilctl requeue --library NAME RELATIVE_PATH
  anvilctl staging cleanup [--older-than DURATION] [--dry-run] [--legacy-parts]
  anvilctl backup DESTINATION
  anvilctl help [COMMAND]

Legacy --check-config is still accepted.`)
	})
}

func configPathLabel(path string) string {
	if path == "" {
		return "<defaults>"
	}
	return path
}
