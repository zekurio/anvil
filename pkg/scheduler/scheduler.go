package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zekurio/anvil/pkg/config"
	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/resources"
)

type Store interface {
	LeaseNextJobForLibraries(ctx context.Context, workerID string, leaseDeadline time.Time, now time.Time, allowedLibraries []domain.LibraryName) (*domain.Job, error)
	ReleaseLeasedJob(ctx context.Context, jobID domain.JobID, workerID string, now time.Time) (domain.Job, error)
}

type Worker interface {
	Run(ctx context.Context, assignment Assignment) error
}

type ConfigProvider func() config.Config

// ErrJobCanceled is the cancellation cause attached to a dispatched worker's
// context when an operator cancels that job. Workers use it to tell an
// operator cancel apart from daemon shutdown.
var ErrJobCanceled = errors.New("job canceled by operator")

// ErrLeaseRecovered is the cancellation cause attached to a dispatched
// worker's context when stale-lease recovery released its lease. The job is
// no longer the worker's: recovery already recorded its outcome, and another
// worker may hold it now.
var ErrLeaseRecovered = errors.New("job lease was recovered")

type Assignment struct {
	Job       domain.Job
	WorkerID  string
	Resources domain.ResourceAllocation
}

type Scheduler struct {
	Store          Store
	Worker         Worker
	ConfigProvider ConfigProvider
	WorkerContext  context.Context
	Allocator      resources.Allocator
	WorkerCount    int
	LeaseDuration  time.Duration
	Interval       time.Duration
	WorkerIDPrefix string
	Now            func() time.Time
	// Reconfigured fires after the libraries changed. A library that was just
	// resumed, or given more room to run, may have work waiting that no new
	// job will announce.
	Reconfigured <-chan struct{}

	mu         sync.Mutex
	active     map[string]activeAssignment
	wake       chan struct{}
	workerWG   sync.WaitGroup
	nextWorker atomic.Uint64
}

type activeAssignment struct {
	jobID     domain.JobID
	label     string
	libraryID int64
	library   domain.LibraryName
	threads   int
	cancel    context.CancelCauseFunc
}

type activeSnapshot struct {
	count       int
	threads     int
	byLibrary   map[domain.LibraryName]int
	byLibraryID map[int64]int
}

type leasedAssignment struct {
	job           domain.Job
	workerID      string
	leaseDeadline time.Time
}

func (s *Scheduler) Run(ctx context.Context) error {
	if err := s.validate(); err != nil {
		return err
	}

	wake := s.wakeChannel()
	var workAvailable <-chan struct{}
	if source, ok := s.Store.(interface{ WorkAvailable() <-chan struct{} }); ok {
		workAvailable = source.WorkAvailable()
	}
	for {
		// A failed pass, a busy store during a backup or a scan, is not the
		// end of scheduling: the next tick or wake-up tries again. Only the
		// end of ctx, or of the context workers run under, stops the loop.
		if _, err := s.ScheduleAvailable(ctx); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			if workerErr := s.workerContextError(ctx); workerErr != nil {
				return workerErr
			}
			slog.Error("scheduling pass failed; retrying on the next tick", "error", err)
		}
		timer := time.NewTimer(s.interval())
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		case <-wake:
			timer.Stop()
		case <-workAvailable:
			timer.Stop()
		case <-s.Reconfigured:
			timer.Stop()
		}
	}
}

func (s *Scheduler) ScheduleAvailable(ctx context.Context) (int, error) {
	return s.scheduleAvailable(ctx, 0)
}

func (s *Scheduler) scheduleAvailable(ctx context.Context, limit int) (int, error) {
	if err := s.validate(); err != nil {
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	cfg := s.ConfigProvider()
	active := s.activeSnapshot()
	workerCount := s.workerCountForConfig(cfg)
	slots := workerCount - active.count
	if slots <= 0 {
		slog.Debug("scheduler has no available worker slots", "active_workers", active.count, "worker_count", workerCount)
		return 0, nil
	}
	allocator := s.allocator(cfg)
	availableThreads := allocator.AvailableThreads(active.threads)
	if availableThreads <= 0 {
		slog.Debug("scheduler has no available worker threads", "active_workers", active.count, "allocated_threads", active.threads, "total_threads", allocator.TotalThreads)
		return 0, nil
	}

	maxJobs := slots
	if availableThreads < maxJobs {
		maxJobs = availableThreads
	}
	if limit > 0 && limit < maxJobs {
		maxJobs = limit
	}
	if maxJobs <= 0 {
		return 0, nil
	}

	leased, err := s.leaseAvailable(ctx, cfg, active, maxJobs)
	if ctxErr := ctx.Err(); ctxErr != nil {
		releaseErr := s.releaseLeased(context.WithoutCancel(ctx), leased)
		return 0, errors.Join(err, ctxErr, releaseErr)
	}
	if workerErr := s.workerContextError(ctx); workerErr != nil {
		releaseErr := s.releaseLeased(context.WithoutCancel(ctx), leased)
		return 0, errors.Join(err, workerErr, releaseErr)
	}

	threadCap := cfg.Daemon.MaxThreadsPerJob
	if threadCap == 0 {
		// Reserve a share for later arrivals. Allocations stay fixed while an
		// external encoder runs, so one early job must not claim every thread.
		threadCap = 1 + (allocator.TotalThreads-1)/workerCount
	}
	started, dispatchErr := s.dispatchLeased(ctx, cfg, leased, allocator, availableThreads, active.count, threadCap)
	if err != nil || dispatchErr != nil {
		return started, errors.Join(err, dispatchErr)
	}
	return started, nil
}

func (s *Scheduler) ScheduleOnce(ctx context.Context) (bool, error) {
	started, err := s.scheduleAvailable(ctx, 1)
	if err != nil {
		return false, err
	}
	return started > 0, nil
}

func (s *Scheduler) ActiveCount() int {
	return s.activeCount()
}

// RunningJobs lists the jobs of a library a worker is running right now. A
// worker is registered before it starts, which is before its attempt asks the
// store to start, and unregistered only once Worker.Run has returned, which
// is after the attempt's cleanup. So a job is listed for the whole life of
// its attempt, also when the job row already says it is over: a canceled job
// is terminal the moment the cancel commits, while its worker may still be
// stopping ffmpeg and removing its part file.
func (s *Scheduler) RunningJobs(library domain.LibraryName) []domain.JobID {
	var libraryID int64
	if s.ConfigProvider != nil {
		if cfgLib, ok := s.ConfigProvider().FindLibrary(library); ok {
			libraryID = cfgLib.ID
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var jobs []domain.JobID
	for _, assignment := range s.active {
		if assignment.library == library || (libraryID > 0 && assignment.libraryID == libraryID) {
			jobs = append(jobs, assignment.jobID)
		}
	}
	return jobs
}

// CancelJob signals every worker currently running jobID and reports whether
// any worker was signaled. It is safe to call for unknown or already finished
// jobs, which makes operator cancellation idempotent.
func (s *Scheduler) CancelJob(jobID domain.JobID) bool {
	label := domain.Job{ID: jobID}.Label()
	s.mu.Lock()
	cancels := make([]context.CancelCauseFunc, 0, 1)
	for _, assignment := range s.active {
		if assignment.jobID != jobID || assignment.cancel == nil {
			continue
		}
		if assignment.label != "" {
			label = assignment.label
		}
		cancels = append(cancels, assignment.cancel)
	}
	s.mu.Unlock()
	for _, cancel := range cancels {
		cancel(ErrJobCanceled)
	}
	if len(cancels) > 0 {
		slog.Info("worker cancellation requested", "job", label, "workers", len(cancels))
	}
	return len(cancels) > 0
}

// CancelWorker signals the worker with the given id, with cause as the
// cancellation cause, and reports whether it was running. Unlike CancelJob it
// leaves every other worker of the same job alone: a lease recovery stops the
// worker that lost the lease, not one that leased the job again since.
func (s *Scheduler) CancelWorker(workerID string, cause error) bool {
	s.mu.Lock()
	assignment, ok := s.active[workerID]
	s.mu.Unlock()
	if !ok || assignment.cancel == nil {
		return false
	}
	assignment.cancel(cause)
	slog.Info("worker cancellation requested", "job", assignment.label, "worker", workerID, "reason", cause)
	return true
}

func (s *Scheduler) Wait() {
	s.workerWG.Wait()
}

func (s *Scheduler) WaitContext(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Wait()
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
		return nil
	}
}

func (s *Scheduler) validate() error {
	if s.Store == nil {
		return errors.New("scheduler store is required")
	}
	if s.Worker == nil {
		return errors.New("scheduler worker is required")
	}
	if s.ConfigProvider == nil {
		return errors.New("scheduler config provider is required")
	}
	return nil
}

func (s *Scheduler) interval() time.Duration {
	if s.Interval > 0 {
		return s.Interval
	}
	if s.ConfigProvider != nil {
		return s.ConfigProvider().SchedulerInterval()
	}
	return config.DefaultSchedulerTick
}

func (s *Scheduler) allocator(cfg config.Config) resources.Allocator {
	if s.Allocator.TotalThreads > 0 {
		return s.Allocator
	}
	return resources.NewAllocator(cfg.Daemon.TotalThreads)
}

// eligibleLibrariesForCounts lists the libraries a job may be leased from
// right now. A paused or disabled library is left out, so its jobs stay
// pending while the ones already running finish; so is a library at its
// concurrency limit.
func eligibleLibrariesForCounts(cfg config.Config, activeByLibrary map[domain.LibraryName]int, activeByID map[int64]int) []domain.LibraryName {
	allowed := make([]domain.LibraryName, 0, len(cfg.Libraries))
	for libraryName, library := range cfg.Libraries {
		name := domain.LibraryName(libraryName)
		if library.Paused || library.Disabled {
			continue
		}
		active := activeByLibrary[name]
		if library.ID > 0 && activeByID[library.ID] > active {
			active = activeByID[library.ID]
		}
		if library.ConcurrencyLimit > 0 && active >= library.ConcurrencyLimit {
			continue
		}
		allowed = append(allowed, name)
	}
	return allowed
}

func (s *Scheduler) leaseAvailable(ctx context.Context, cfg config.Config, active activeSnapshot, maxJobs int) ([]leasedAssignment, error) {
	counts := make(map[domain.LibraryName]int, len(active.byLibrary))
	for library, count := range active.byLibrary {
		counts[library] = count
	}
	countsByID := make(map[int64]int, len(active.byLibraryID))
	for id, count := range active.byLibraryID {
		countsByID[id] = count
	}
	leaseDuration := s.LeaseDuration
	if leaseDuration <= 0 {
		leaseDuration = cfg.LeaseDuration()
	}

	leased := make([]leasedAssignment, 0, maxJobs)
	for len(leased) < maxJobs {
		if err := ctx.Err(); err != nil {
			return leased, err
		}

		allowed := eligibleLibrariesForCounts(cfg, counts, countsByID)
		if len(allowed) == 0 {
			if len(leased) == 0 {
				slog.Debug("scheduler has no eligible libraries")
			}
			return leased, nil
		}

		workerID := s.newWorkerID()
		now := s.now()
		leaseDeadline := now.Add(leaseDuration)
		job, err := s.Store.LeaseNextJobForLibraries(ctx, workerID, leaseDeadline, now, allowed)
		if err != nil {
			return leased, fmt.Errorf("lease next job: %w", err)
		}
		if job == nil {
			slog.Debug("scheduler found no pending jobs", "allowed_libraries", allowed)
			return leased, nil
		}

		leased = append(leased, leasedAssignment{
			job:           *job,
			workerID:      workerID,
			leaseDeadline: leaseDeadline,
		})
		counts[job.LibraryName]++
		if library, ok := cfg.FindLibrary(job.LibraryName); ok && library.ID > 0 {
			countsByID[library.ID]++
		}
	}
	return leased, nil
}

func (s *Scheduler) dispatchLeased(ctx context.Context, cfg config.Config, leased []leasedAssignment, allocator resources.Allocator, availableThreads int, activeBefore int, threadCap int) (int, error) {
	if len(leased) == 0 {
		return 0, nil
	}
	workerCtx := ctx
	if s.WorkerContext != nil {
		workerCtx = s.WorkerContext
	}
	started := 0
	for i, leasedAssignment := range leased {
		if err := ctx.Err(); err != nil {
			releaseErr := s.releaseLeased(context.WithoutCancel(ctx), leased[i:])
			return started, errors.Join(err, releaseErr)
		}
		allocation := allocator.AllocateFrom(leasedAssignment.workerID, availableThreads, len(leased)-i)
		allocation.Threads = min(allocation.Threads, threadCap)
		availableThreads -= allocation.Threads
		assignment := Assignment{
			Job:       leasedAssignment.job,
			WorkerID:  leasedAssignment.workerID,
			Resources: allocation,
		}
		var libraryID int64
		if library, ok := cfg.FindLibrary(assignment.Job.LibraryName); ok {
			libraryID = library.ID
		}
		slog.Info("worker scheduled", "worker", assignment.WorkerID, "job", assignment.Job.Label(), "library", string(assignment.Job.LibraryName), "threads", allocation.Threads, "active_workers", activeBefore+i+1, "lease_deadline", leasedAssignment.leaseDeadline)
		jobCtx, cancel := context.WithCancelCause(workerCtx)
		s.register(assignment, libraryID, cancel)
		s.workerWG.Add(1)
		go s.runWorker(jobCtx, cancel, assignment)
		started++
	}
	return started, nil
}

func (s *Scheduler) workerContextError(ctx context.Context) error {
	workerCtx := ctx
	if s.WorkerContext != nil {
		workerCtx = s.WorkerContext
	}
	return workerCtx.Err()
}

func (s *Scheduler) releaseLeased(ctx context.Context, leased []leasedAssignment) error {
	var errs []error
	for _, assignment := range leased {
		if _, err := s.Store.ReleaseLeasedJob(ctx, assignment.job.ID, assignment.workerID, s.now()); err != nil {
			errs = append(errs, fmt.Errorf("release leased job %d for worker %q: %w", assignment.job.ID, assignment.workerID, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Scheduler) runWorker(ctx context.Context, cancel context.CancelCauseFunc, assignment Assignment) {
	started := time.Now()
	defer s.workerWG.Done()
	// Releasing the per-job context after unregistering keeps the cancel func
	// reachable for the whole run and prevents it from leaking afterwards.
	defer cancel(context.Canceled)
	defer s.unregister(assignment.WorkerID)
	slog.Info("worker started", "worker", assignment.WorkerID, "job", assignment.Job.Label(), "library", string(assignment.Job.LibraryName), "threads", assignment.Resources.Threads)
	if err := s.Worker.Run(ctx, assignment); err != nil {
		slog.Warn("worker exited with error", "worker", assignment.WorkerID, "job", assignment.Job.Label(), "library", string(assignment.Job.LibraryName), "duration", time.Since(started), "error", err)
		return
	}
	slog.Info("worker finished", "worker", assignment.WorkerID, "job", assignment.Job.Label(), "library", string(assignment.Job.LibraryName), "duration", time.Since(started))
}

func (s *Scheduler) register(assignment Assignment, libraryID int64, cancel context.CancelCauseFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active == nil {
		s.active = make(map[string]activeAssignment)
	}
	s.active[assignment.WorkerID] = activeAssignment{
		jobID:     assignment.Job.ID,
		label:     assignment.Job.Label(),
		libraryID: libraryID,
		library:   assignment.Job.LibraryName,
		threads:   assignment.Resources.Threads,
		cancel:    cancel,
	}
}

func (s *Scheduler) unregister(workerID string) {
	s.mu.Lock()
	delete(s.active, workerID)
	wake := s.wake
	s.mu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (s *Scheduler) wakeChannel() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.wake == nil {
		s.wake = make(chan struct{}, 1)
	}
	return s.wake
}

func (s *Scheduler) activeCount() int {
	return s.activeSnapshot().count
}

func (s *Scheduler) activeSnapshot() activeSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	snapshot := activeSnapshot{
		count:       len(s.active),
		byLibrary:   make(map[domain.LibraryName]int, len(s.active)),
		byLibraryID: make(map[int64]int, len(s.active)),
	}
	for _, assignment := range s.active {
		snapshot.byLibrary[assignment.library]++
		if assignment.libraryID > 0 {
			snapshot.byLibraryID[assignment.libraryID]++
		}
		snapshot.threads += assignment.threads
	}
	return snapshot
}

func (s *Scheduler) newWorkerID() string {
	prefix := s.WorkerIDPrefix
	if prefix == "" {
		prefix = "anvil-worker"
	}
	return fmt.Sprintf("%s-%d", prefix, s.nextWorker.Add(1))
}

func (s *Scheduler) workerCountForConfig(cfg config.Config) int {
	if s.WorkerCount > 0 {
		return s.WorkerCount
	}
	if cfg.Daemon.WorkerCount > 0 {
		return cfg.Daemon.WorkerCount
	}
	return 1
}

func (s *Scheduler) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}
