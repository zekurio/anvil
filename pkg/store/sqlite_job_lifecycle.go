package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zekurio/anvil/pkg/config"
	"github.com/zekurio/anvil/pkg/domain"
	replacepkg "github.com/zekurio/anvil/pkg/replace"
)

// activeOccurrenceTargetSQL selects, inside a query over jobs, a job that may
// still run: its occurrence is current and active, or it owns a publish
// journal that is not committed. The second half matters when a scan retires
// the occurrence mid-publish (the replace or move itself makes the input
// disappear): the job must still be leased, recovered, and retried so its
// recovery can finish the journal or move it to conflict.
const activeOccurrenceTargetSQL = `(EXISTS (
	SELECT 1
	FROM media_sources AS s
	LEFT JOIN media_assets AS a ON a.id = jobs.asset_id
	WHERE s.id = jobs.source_id
		AND s.is_current = 1 AND s.status = 'active'
		AND (jobs.asset_id IS NULL OR (
			a.source_id = s.id AND a.is_current = 1 AND a.status = 'active'
		))
) OR ` + jobOwnsUnresolvedPublishSQL + `)`

const inactiveOccurrenceJobError = "input occurrence is no longer current and active"

const defaultCancelReason = "canceled by operator"

// RetryRefusedError reports a job a retry left alone, and which of the
// reasons applies. A caller that retries many jobs uses it to tell a refusal,
// which concerns one job, from a failure of the store.
type RetryRefusedError struct {
	JobID domain.JobID
	State domain.JobState
	// InputChanged is set when the state would allow a retry but the file the
	// job was created for has changed or gone since: its occurrence is no
	// longer current and active.
	InputChanged bool
	// Denied is set when a scan took the job off the queue because a rule of
	// its library denies the file. Otherwise the state itself refuses.
	Denied bool
}

func (e *RetryRefusedError) Error() string {
	switch {
	case e.InputChanged:
		return fmt.Sprintf("cannot retry job %d: %s", e.JobID, inactiveOccurrenceJobError)
	case e.Denied:
		return fmt.Sprintf("cannot retry job %d: a rule of its library denies the file; a scan queues it again once the rules allow it", e.JobID)
	}
	return fmt.Sprintf("cannot retry job %d from state %q", e.JobID, e.State)
}

// deniedByRules reports whether a scan skipped the job because the rules of
// its library deny the file (scanApplication.skipDeniedJobs): it is skipped,
// and its reason is a rule's.
func deniedByRules(job domain.Job) bool {
	return job.State == domain.JobStateSkipped && config.DeniedByRules(job.LastError)
}

func (s *SQLiteStore) EnqueueJob(ctx context.Context, input EnqueueJobInput) (domain.Job, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Job{}, false, fmt.Errorf("begin enqueue transaction: %w", err)
	}
	defer rollback(tx)
	job, inserted, err := enqueueJobTx(ctx, tx, input)
	if err != nil {
		return domain.Job{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return domain.Job{}, false, fmt.Errorf("commit enqueue transaction: %w", err)
	}
	if inserted {
		s.notifyWork()
	}
	return job, inserted, nil
}

func (s *SQLiteStore) RetryJob(ctx context.Context, id domain.JobID, now time.Time) (domain.Job, error) {
	result, err := s.RetryJobs(ctx, RetryJobsInput{IDs: []domain.JobID{id}, Now: now})
	if err != nil {
		return domain.Job{}, err
	}
	return result.Jobs[0], nil
}

func retryJobTx(ctx context.Context, tx *sql.Tx, id domain.JobID, now time.Time) (domain.Job, error) {
	job, err := getJobTx(ctx, tx, id)
	if err != nil {
		return domain.Job{}, err
	}
	switch job.State {
	case domain.JobStateFailed, domain.JobStateSkipped, domain.JobStateCanceled, domain.JobStateRetrying:
	default:
		return domain.Job{}, &RetryRefusedError{JobID: id, State: job.State}
	}
	active, err := jobTargetActiveTx(ctx, tx, id)
	if err != nil {
		return domain.Job{}, err
	}
	if !active {
		return domain.Job{}, &RetryRefusedError{JobID: id, State: job.State, InputChanged: true}
	}
	// Queued by hand, the job would be leased against the rules, or skipped
	// again by the next scan, whichever came first. The rules decide: once
	// they allow the file, the scan puts the job back by itself.
	if deniedByRules(job) {
		return domain.Job{}, &RetryRefusedError{JobID: id, State: job.State, Denied: true}
	}

	_, err = tx.ExecContext(ctx, `
UPDATE jobs
SET state = ?, lease_owner = '', lease_deadline = NULL, heartbeat_at = NULL,
	last_error = '', updated_at = ?, completed_at = NULL
WHERE id = ?
`, string(domain.JobStatePending), encodeTime(now), int64(id))
	if err != nil {
		return domain.Job{}, fmt.Errorf("retry job: %w", err)
	}
	return getJobTx(ctx, tx, id)
}

// CancelJobs terminally cancels every requested job that is still cancelable.
// It is idempotent and never fails the batch for one job: an already terminal
// job, a job whose state no longer matches the requested filter, a job that
// disappeared, and a job with a journaled publish are all reported with
// Canceled=false and a SkipReason. Refusing a journaled publish is the
// data-safety rule that matters most: canceling clears the lease, so a job
// terminated between preparing and committing a publish could never be
// re-leased, recovered, or rescanned, and its destination file, backup, and
// journal row would be stranded. Attempts still marked running are canceled in
// the same transaction, because a canceled job clears its lease and would
// otherwise never be visited by stale-job recovery.
func (s *SQLiteStore) CancelJobs(ctx context.Context, input CancelJobsInput) ([]CancelJobResult, error) {
	now := defaultNow(input.Now)
	reason := strings.TrimSpace(input.Reason)
	if reason == "" {
		reason = defaultCancelReason
	}
	if len(input.IDs) == 0 {
		return nil, errors.New("at least one job id is required")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin cancel transaction: %w", err)
	}
	defer rollback(tx)

	seen := make(map[domain.JobID]struct{}, len(input.IDs))
	results := make([]CancelJobResult, 0, len(input.IDs))
	for _, id := range input.IDs {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		job, err := getJobTx(ctx, tx, id)
		if errors.Is(err, ErrNotFound) {
			results = append(results, CancelJobResult{JobID: id, SkipReason: CancelSkipMissing})
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("load job %d for cancel: %w", id, err)
		}
		result := CancelJobResult{
			JobID: job.ID, Slug: job.Slug, LibraryName: job.LibraryName,
			PreviousState: job.State, State: job.State,
		}
		skip, err := cancelSkipReasonTx(ctx, tx, job, input.States)
		if err != nil {
			return nil, err
		}
		if skip != "" {
			result.SkipReason = skip
			results = append(results, result)
			continue
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE attempts
SET state = ?, finished_at = ?, error = ?
WHERE job_id = ? AND state = ?
`, string(domain.AttemptStateCanceled), encodeTime(now), reason, int64(job.ID), string(domain.AttemptStateRunning)); err != nil {
			return nil, fmt.Errorf("cancel attempts for job %d: %w", job.ID, err)
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE jobs
SET state = ?, lease_owner = '', lease_deadline = NULL, heartbeat_at = NULL,
	last_error = ?, updated_at = ?, completed_at = ?
WHERE id = ? AND state = ?
`, string(domain.JobStateCanceled), reason, encodeTime(now), encodeTime(now), int64(job.ID), string(job.State)); err != nil {
			return nil, fmt.Errorf("cancel job %d: %w", job.ID, err)
		}
		result.State = domain.JobStateCanceled
		result.Canceled = true
		results = append(results, result)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit cancel transaction: %w", err)
	}
	return results, nil
}

// cancelSkipReasonTx reports why a job must not be canceled, or an empty reason
// when canceling it is safe.
func cancelSkipReasonTx(ctx context.Context, tx *sql.Tx, job domain.Job, states []domain.JobState) (CancelSkipReason, error) {
	if !job.State.Cancelable() {
		return CancelSkipAlreadyTerminal, nil
	}
	if len(states) > 0 && !slices.Contains(states, job.State) {
		return CancelSkipStateChanged, nil
	}
	var stage string
	err := tx.QueryRowContext(ctx, `
SELECT stage FROM publish_operations WHERE job_id = ?
`, int64(job.ID)).Scan(&stage)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("check publish operation for job %d: %w", job.ID, err)
	}
	// A conflicted publish has already stopped making progress and needs an
	// operator, so refusing the cancel would only trap the job. Note the
	// destination may already be published and the original may already be a
	// .anvil-backup: a conflict can be raised from the published stage during
	// cleanup. Canceling leaves that residue in place, exactly as the conflict
	// did; `anvild retry` re-queues the job and re-runs publish recovery.
	//
	// Every other stage means the destination is being written or has been
	// written and the job still owes its completion bookkeeping, so only the
	// job itself can finish it.
	if stage == string(replacepkg.PublishStageConflict) {
		return "", nil
	}
	return CancelSkipPublishInFlight, nil
}

func (s *SQLiteStore) RecordJobFileSizes(ctx context.Context, jobID domain.JobID, inputSizeBytes int64, outputSizeBytes int64, now time.Time) (domain.Job, error) {
	now = defaultNow(now)
	if inputSizeBytes < 0 {
		inputSizeBytes = 0
	}
	if outputSizeBytes < 0 {
		outputSizeBytes = 0
	}
	result, err := s.db.ExecContext(ctx, `
UPDATE jobs
SET input_size_bytes = ?, output_size_bytes = ?, updated_at = ?
WHERE id = ?
`, inputSizeBytes, outputSizeBytes, encodeTime(now), int64(jobID))
	if err != nil {
		return domain.Job{}, fmt.Errorf("record job file sizes: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return domain.Job{}, fmt.Errorf("record job file sizes rows affected: %w", err)
	}
	if rows == 0 {
		return domain.Job{}, ErrNotFound
	}
	return s.GetJob(ctx, jobID)
}

func (s *SQLiteStore) CompleteJobOccurrence(ctx context.Context, input CompleteJobOccurrenceInput) (domain.Job, error) {
	now := defaultNow(input.CompletedAt)
	if input.InputSizeBytes < 0 {
		input.InputSizeBytes = 0
	}
	if input.OutputSizeBytes < 0 {
		input.OutputSizeBytes = 0
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Job{}, fmt.Errorf("begin occurrence completion: %w", err)
	}
	defer rollback(tx)

	job, err := getJobTx(ctx, tx, input.JobID)
	if err != nil {
		return domain.Job{}, err
	}
	if !domain.CanTransitionJob(job.State, domain.JobStateComplete) {
		return domain.Job{}, fmt.Errorf("cannot complete occurrence job from state %q", job.State)
	}
	source, err := getMediaSourceTx(ctx, tx, job.SourceID)
	if err != nil {
		return domain.Job{}, err
	}
	result, err := tx.ExecContext(ctx, `
UPDATE attempts
SET state = ?, finished_at = ?, error = ''
WHERE id = ? AND job_id = ? AND state = ?
`, string(domain.AttemptStateSucceeded), encodeTime(now), int64(input.AttemptID), int64(input.JobID), string(domain.AttemptStateRunning))
	if err != nil {
		return domain.Job{}, fmt.Errorf("finish successful occurrence attempt: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return domain.Job{}, fmt.Errorf("finish occurrence attempt rows affected: %w", err)
	}
	if rows == 0 {
		return domain.Job{}, ErrNotFound
	}

	if _, err := tx.ExecContext(ctx, `
UPDATE jobs
SET state = ?, lease_owner = '', lease_deadline = NULL, heartbeat_at = NULL,
	last_error = '', input_size_bytes = ?, output_size_bytes = ?, updated_at = ?, completed_at = ?,
	video_result = CASE WHEN ? = '' THEN video_result ELSE ? END
WHERE id = ?
`, string(domain.JobStateComplete), input.InputSizeBytes, input.OutputSizeBytes, encodeTime(now), encodeTime(now),
		string(input.VideoResult), string(input.VideoResult), int64(input.JobID)); err != nil {
		return domain.Job{}, fmt.Errorf("complete occurrence job: %w", err)
	}
	if err := recordPublishedOutputTx(ctx, tx, job, now); err != nil {
		return domain.Job{}, err
	}
	if input.FinalInputFingerprint != nil {
		if job.AssetID != 0 {
			if err := updateAssetFingerprintTx(ctx, tx, job.AssetID, *input.FinalInputFingerprint, now); err != nil {
				return domain.Job{}, err
			}
		}
		if source.Kind == domain.SourceKindFile {
			if err := updateSourceFingerprintTx(ctx, tx, job.SourceID, *input.FinalInputFingerprint, now); err != nil {
				return domain.Job{}, err
			}
		}
	}
	if input.SourceMediaRemoved {
		// The job that removed the source is the one completing, and the
		// occurrence has no other job that waits, so retiring skips none.
		if source.Kind == domain.SourceKindFile {
			if _, err := retireSourceTx(ctx, tx, job.SourceID, now); err != nil {
				return domain.Job{}, err
			}
		} else {
			if job.AssetID != 0 {
				if _, err := retireAssetTx(ctx, tx, job.AssetID, now); err != nil {
					return domain.Job{}, err
				}
			}
			if err := refreshSourceLifecycleTx(ctx, tx, job.SourceID, now); err != nil {
				return domain.Job{}, err
			}
		}
	} else {
		if job.AssetID != 0 {
			if _, err := tx.ExecContext(ctx, `
UPDATE media_assets SET status = ?, updated_at = ? WHERE id = ? AND is_current = 1
`, string(domain.MediaAssetProcessed), encodeTime(now), int64(job.AssetID)); err != nil {
				return domain.Job{}, fmt.Errorf("mark asset occurrence processed: %w", err)
			}
			if input.SubtitleFiles != nil {
				// What the job saw and left, not what is there now: a file
				// that arrived while it ran is one the next scan must find
				// unaccounted for.
				if _, err := tx.ExecContext(ctx, `
UPDATE media_assets SET subtitle_files = ? WHERE id = ? AND is_current = 1
`, *input.SubtitleFiles, int64(job.AssetID)); err != nil {
					return domain.Job{}, fmt.Errorf("record subtitle files of asset occurrence: %w", err)
				}
			}
		}
		if err := refreshSourceLifecycleTx(ctx, tx, job.SourceID, now); err != nil {
			return domain.Job{}, err
		}
	}
	job, err = getJobTx(ctx, tx, input.JobID)
	if err != nil {
		return domain.Job{}, err
	}
	if err := tx.Commit(); err != nil {
		return domain.Job{}, fmt.Errorf("commit occurrence completion: %w", err)
	}
	return job, nil
}

func (s *SQLiteStore) RetryFailedJobs(ctx context.Context, libraryName domain.LibraryName, now time.Time) (int64, error) {
	result, err := s.RetryJobs(ctx, RetryJobsInput{Failed: true, LibraryName: libraryName, Now: now})
	if err != nil {
		return 0, err
	}
	return result.RetriedFailed, nil
}

// RetryJobsInput requeues jobs by id, in bulk over failed jobs, or both. Failed
// is a separate field rather than "no ids" so an empty id list can never turn
// into a queue-wide retry.
type RetryJobsInput struct {
	IDs         []domain.JobID
	Failed      bool
	LibraryName domain.LibraryName
	Now         time.Time
}

type RetryJobsResult struct {
	// RetriedFailed counts jobs requeued by the bulk form only, so an operator
	// can tell a broad retry from a targeted one in the same answer.
	RetriedFailed int64
	Jobs          []domain.Job
}

// RetryJobs applies every requested retry in one transaction. Doing the bulk
// form and the individual ids together is the point: an id that turns out to be
// unretryable must not leave a committed bulk retry behind while the operator
// is told the command failed, because that response is the only record they get
// of what the daemon actually did.
func (s *SQLiteStore) RetryJobs(ctx context.Context, input RetryJobsInput) (RetryJobsResult, error) {
	now := defaultNow(input.Now)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RetryJobsResult{}, fmt.Errorf("begin retry transaction: %w", err)
	}
	defer rollback(tx)

	var result RetryJobsResult
	if input.Failed {
		retried, err := retryFailedJobsTx(ctx, tx, input.LibraryName, now)
		if err != nil {
			return RetryJobsResult{}, err
		}
		result.RetriedFailed = retried
	}
	result.Jobs = make([]domain.Job, 0, len(input.IDs))
	for _, id := range input.IDs {
		job, err := retryJobTx(ctx, tx, id, now)
		if err != nil {
			return RetryJobsResult{}, err
		}
		result.Jobs = append(result.Jobs, job)
	}
	if err := tx.Commit(); err != nil {
		return RetryJobsResult{}, fmt.Errorf("commit retry transaction: %w", err)
	}
	if len(result.Jobs) > 0 || result.RetriedFailed > 0 {
		s.notifyWork()
	}
	return result, nil
}

func retryFailedJobsTx(ctx context.Context, tx *sql.Tx, libraryName domain.LibraryName, now time.Time) (int64, error) {
	query := `
UPDATE jobs
SET state = ?, lease_owner = '', lease_deadline = NULL, heartbeat_at = NULL,
	last_error = '', updated_at = ?, completed_at = NULL
WHERE state = ?
	AND ` + activeOccurrenceTargetSQL + `
`
	args := []any{string(domain.JobStatePending), encodeTime(now), string(domain.JobStateFailed)}
	if libraryName != "" {
		query += " AND library_name = ?"
		args = append(args, string(libraryName))
	}
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, fmt.Errorf("retry failed jobs: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("retry failed rows affected: %w", err)
	}
	return rows, nil
}

func (s *SQLiteStore) LeaseNextJob(ctx context.Context, workerID string, leaseDeadline time.Time, now time.Time) (*domain.Job, error) {
	return s.LeaseNextJobForLibraries(ctx, workerID, leaseDeadline, now, nil)
}

func (s *SQLiteStore) LeaseNextJobForLibraries(ctx context.Context, workerID string, leaseDeadline time.Time, now time.Time, allowedLibraries []domain.LibraryName) (*domain.Job, error) {
	if strings.TrimSpace(workerID) == "" {
		return nil, errors.New("worker id is required")
	}
	now = defaultNow(now)
	if leaseDeadline.IsZero() {
		return nil, errors.New("lease deadline is required")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin lease transaction: %w", err)
	}
	defer rollback(tx)

	var id int64
	query := `
SELECT jobs.id
FROM jobs
WHERE jobs.state = ?
	AND ` + activeOccurrenceTargetSQL + `
`
	args := []any{string(domain.JobStatePending)}
	if len(allowedLibraries) > 0 {
		query += " AND jobs.library_name IN (" + placeholders(len(allowedLibraries)) + ")\n"
		for _, library := range allowedLibraries {
			args = append(args, string(library))
		}
	}
	query += `
ORDER BY jobs.priority DESC, jobs.created_at ASC, jobs.id ASC
LIMIT 1
`
	err = tx.QueryRowContext(ctx, query, args...).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		if err := tx.Commit(); err != nil {
			return nil, fmt.Errorf("commit empty lease transaction: %w", err)
		}
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("select next job: %w", err)
	}

	result, err := tx.ExecContext(ctx, `
UPDATE jobs
SET state = ?, lease_owner = ?, lease_deadline = ?, heartbeat_at = ?, updated_at = ?
WHERE id = ? AND state = ?
`, string(domain.JobStateLeased), workerID, encodeTime(leaseDeadline), encodeTime(now), encodeTime(now),
		id, string(domain.JobStatePending))
	if err != nil {
		return nil, fmt.Errorf("lease job: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("lease rows affected: %w", err)
	}
	if rows == 0 {
		return nil, ErrNotFound
	}

	job, err := getJobTx(ctx, tx, domain.JobID(id))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit lease transaction: %w", err)
	}

	return &job, nil
}

func (s *SQLiteStore) ReleaseLeasedJob(ctx context.Context, jobID domain.JobID, workerID string, now time.Time) (domain.Job, error) {
	now = defaultNow(now)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Job{}, fmt.Errorf("begin release transaction: %w", err)
	}
	defer rollback(tx)

	job, err := getJobTx(ctx, tx, jobID)
	if err != nil {
		return domain.Job{}, err
	}
	if job.State != domain.JobStateLeased || job.LeaseOwner != workerID {
		return domain.Job{}, ErrNotFound
	}
	active, err := jobTargetActiveTx(ctx, tx, jobID)
	if err != nil {
		return domain.Job{}, err
	}
	state := domain.JobStatePending
	lastError := ""
	var completedAt any
	if !active {
		state = domain.JobStateSkipped
		lastError = inactiveOccurrenceJobError
		completedAt = encodeTime(now)
	}
	result, err := tx.ExecContext(ctx, `
UPDATE jobs
SET state = ?, lease_owner = '', lease_deadline = NULL, heartbeat_at = NULL,
	last_error = ?, updated_at = ?, completed_at = ?
WHERE id = ?
	AND lease_owner = ?
	AND state = ?
`, string(state), lastError, encodeTime(now), completedAt, int64(jobID), workerID, string(domain.JobStateLeased))
	if err != nil {
		return domain.Job{}, fmt.Errorf("release leased job: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return domain.Job{}, fmt.Errorf("release leased job rows affected: %w", err)
	}
	if rows == 0 {
		return domain.Job{}, ErrNotFound
	}
	job, err = getJobTx(ctx, tx, jobID)
	if err != nil {
		return domain.Job{}, err
	}
	if err := tx.Commit(); err != nil {
		return domain.Job{}, fmt.Errorf("commit release transaction: %w", err)
	}
	return job, nil
}

func (s *SQLiteStore) HeartbeatJob(ctx context.Context, jobID domain.JobID, workerID string, leaseDeadline time.Time, now time.Time) (domain.Job, error) {
	now = defaultNow(now)
	result, err := s.db.ExecContext(ctx, `
UPDATE jobs
SET lease_deadline = ?, heartbeat_at = ?, updated_at = ?
WHERE id = ?
	AND lease_owner = ?
	AND state IN (?, ?, ?, ?)
`, encodeTime(leaseDeadline), encodeTime(now), encodeTime(now), int64(jobID), workerID,
		string(domain.JobStateLeased), string(domain.JobStateRunning),
		string(domain.JobStateValidating), string(domain.JobStateReplacing))
	if err != nil {
		return domain.Job{}, fmt.Errorf("heartbeat job: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return domain.Job{}, fmt.Errorf("heartbeat rows affected: %w", err)
	}
	if rows == 0 {
		return domain.Job{}, ErrNotFound
	}
	return s.GetJob(ctx, jobID)
}

func (s *SQLiteStore) TransitionJob(ctx context.Context, jobID domain.JobID, to domain.JobState, now time.Time, lastError string) (domain.Job, error) {
	return s.transitionJob(ctx, jobID, "", to, now, lastError)
}

// TransitionLeasedJob is TransitionJob for the worker that holds the job's
// lease. It refuses with ErrNotFound when workerID no longer holds it:
// stale-lease recovery released the lease, an operator canceled the job, or
// another worker leased it since. The worker then has nothing to record, and
// must not overwrite what the store or the newer worker did.
func (s *SQLiteStore) TransitionLeasedJob(ctx context.Context, jobID domain.JobID, workerID string, to domain.JobState, now time.Time, lastError string) (domain.Job, error) {
	if strings.TrimSpace(workerID) == "" {
		return domain.Job{}, errors.New("worker id is required")
	}
	return s.transitionJob(ctx, jobID, workerID, to, now, lastError)
}

func (s *SQLiteStore) transitionJob(ctx context.Context, jobID domain.JobID, workerID string, to domain.JobState, now time.Time, lastError string) (domain.Job, error) {
	now = defaultNow(now)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Job{}, fmt.Errorf("begin transition transaction: %w", err)
	}
	defer rollback(tx)

	job, err := getJobTx(ctx, tx, jobID)
	if err != nil {
		return domain.Job{}, err
	}
	if workerID != "" && job.LeaseOwner != workerID {
		return domain.Job{}, fmt.Errorf("job %d is no longer leased to worker %q: %w", jobID, workerID, ErrNotFound)
	}
	if !domain.CanTransitionJob(job.State, to) {
		return domain.Job{}, fmt.Errorf("invalid job transition %q -> %q", job.State, to)
	}
	if job.State == to && to.Terminal() {
		// A terminal state is already final. Re-recording it keeps repeated
		// cancellations idempotent without rewriting the original outcome.
		if err := tx.Commit(); err != nil {
			return domain.Job{}, fmt.Errorf("commit transition transaction: %w", err)
		}
		return job, nil
	}
	if to == domain.JobStatePending {
		active, err := jobTargetActiveTx(ctx, tx, jobID)
		if err != nil {
			return domain.Job{}, err
		}
		if !active {
			to = domain.JobStateSkipped
			lastError = inactiveOccurrenceJobError
		}
	}

	leaseOwner := job.LeaseOwner
	var leaseDeadline any
	var heartbeatAt any
	completedAt := nullableTimePtr(job.CompletedAt)
	if to.Terminal() || to == domain.JobStatePending {
		leaseOwner = ""
		leaseDeadline = nil
		heartbeatAt = nil
	} else {
		leaseDeadline = nullableTimePtr(job.LeaseDeadline)
		heartbeatAt = nullableTimePtr(job.HeartbeatAt)
	}
	if to.Terminal() && job.CompletedAt == nil {
		completedAt = encodeTime(now)
	}

	_, err = tx.ExecContext(ctx, `
UPDATE jobs
SET state = ?, lease_owner = ?, lease_deadline = ?, heartbeat_at = ?,
	last_error = ?, updated_at = ?, completed_at = ?
WHERE id = ?
`, string(to), leaseOwner, leaseDeadline, heartbeatAt, lastError, encodeTime(now), completedAt, int64(jobID))
	if err != nil {
		return domain.Job{}, fmt.Errorf("transition job: %w", err)
	}

	job, err = getJobTx(ctx, tx, jobID)
	if err != nil {
		return domain.Job{}, err
	}
	if err := tx.Commit(); err != nil {
		return domain.Job{}, fmt.Errorf("commit transition transaction: %w", err)
	}

	if job.State == domain.JobStatePending {
		s.notifyWork()
	}
	return job, nil
}

// StaleRecovery reports what RecoverStaleJobs or RecoverAllLeasedJobs did.
type StaleRecovery struct {
	// Recovered counts every job whose lease was released.
	Recovered int64
	// Released lists every lease that was released, whatever became of its
	// job. The worker that held one may still be running, stuck long enough
	// to miss its heartbeats, and the caller has to stop it
	// (controlapi.Service.RecoverStaleJobs). It is named by its worker id,
	// not by its job: a job put back in the queue can be leased to a new
	// worker before the caller gets to it.
	Released []ReleasedLease
	// Ended lists the jobs that became terminal, failed or skipped, instead
	// of going back to the queue. A worker that ends a job reclaims the part
	// file it wrote on the destination filesystem; these jobs ended without
	// one, and will never run an attempt that would overwrite it, so the
	// caller has to reclaim it.
	Ended []domain.JobID
}

// ReleasedLease names one lease recovery released.
type ReleasedLease struct {
	JobID    domain.JobID
	WorkerID string
}

// RecoverStaleJobs releases every lease whose deadline has passed.
func (s *SQLiteStore) RecoverStaleJobs(ctx context.Context, maxAttempts int, now time.Time) (StaleRecovery, error) {
	return s.recoverLeases(ctx, maxAttempts, now, false)
}

// RecoverAllLeasedJobs releases every lease, whatever its deadline. Only a
// daemon that holds the store's ownership lock and runs no worker yet may
// call it: at start-up every lease is left over from a process that is gone,
// and waiting for the deadline would only keep its jobs stuck.
func (s *SQLiteStore) RecoverAllLeasedJobs(ctx context.Context, maxAttempts int, now time.Time) (StaleRecovery, error) {
	return s.recoverLeases(ctx, maxAttempts, now, true)
}

// recoverLeases releases leases, all of them or only the expired ones. A job
// goes back to the queue unless it is out of attempts or its occurrence is
// gone. Two kinds of job always go back:
//
//   - one that is still leased: no attempt started under the lease, so the
//     lease used up nothing, and a job an operator retried after its last
//     attempt must not fail without running;
//   - one whose publish journal is in flight: only its next attempt can
//     finish the publish or move it to conflict, and a terminal job is never
//     leased again.
func (s *SQLiteStore) recoverLeases(ctx context.Context, maxAttempts int, now time.Time, all bool) (StaleRecovery, error) {
	now = defaultNow(now)
	if maxAttempts < 1 {
		maxAttempts = 1
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return StaleRecovery{}, fmt.Errorf("begin recovery transaction: %w", err)
	}
	defer rollback(tx)

	staleWhere := `jobs.state IN (?, ?, ?, ?)`
	args := []any{
		string(domain.JobStateLeased), string(domain.JobStateRunning),
		string(domain.JobStateValidating), string(domain.JobStateReplacing),
	}
	attemptError := "job lease expired during daemon recovery"
	pendingError := "lease expired; job returned to pending"
	if all {
		attemptError = "daemon restarted while the attempt ran"
		pendingError = "daemon restarted; job returned to pending"
	} else {
		staleWhere += `
	AND jobs.lease_deadline IS NOT NULL
	AND jobs.lease_deadline < ?`
		args = append(args, encodeTime(now))
	}

	released, err := releasedLeasesTx(ctx, tx, staleWhere, args)
	if err != nil {
		return StaleRecovery{}, err
	}

	_, err = tx.ExecContext(ctx, `
UPDATE attempts
SET state = ?, finished_at = ?, error = ?
WHERE state = ?
	AND job_id IN (
		SELECT jobs.id FROM jobs WHERE `+staleWhere+`
	)
`, append([]any{
		string(domain.AttemptStateCanceled),
		encodeTime(now),
		attemptError,
		string(domain.AttemptStateRunning),
	}, args...)...)
	if err != nil {
		return StaleRecovery{}, fmt.Errorf("cancel stale attempts: %w", err)
	}

	// activeOccurrenceTargetSQL counts a job with an unresolved journal as
	// active, so none of those is skipped here.
	skipped, err := updatedJobIDsTx(ctx, tx, `
UPDATE jobs
SET state = ?, lease_owner = '', lease_deadline = NULL, heartbeat_at = NULL,
	last_error = ?, updated_at = ?, completed_at = ?
WHERE `+staleWhere+`
	AND NOT `+activeOccurrenceTargetSQL+`
RETURNING id
`, append([]any{
		string(domain.JobStateSkipped),
		inactiveOccurrenceJobError,
		encodeTime(now),
		encodeTime(now),
	}, args...)...)
	if err != nil {
		return StaleRecovery{}, fmt.Errorf("skip stale jobs with inactive occurrences: %w", err)
	}

	failed, err := updatedJobIDsTx(ctx, tx, `
UPDATE jobs
SET state = ?, lease_owner = '', lease_deadline = NULL, heartbeat_at = NULL,
	last_error = ?, updated_at = ?, completed_at = ?
WHERE `+staleWhere+`
	AND jobs.state != ?
	AND jobs.attempt_count >= ?
	AND NOT `+jobPublishInFlightSQL+`
RETURNING id
`, append([]any{
		string(domain.JobStateFailed),
		"lease expired and retry limit was reached",
		encodeTime(now),
		encodeTime(now),
	}, append(args, string(domain.JobStateLeased), maxAttempts)...)...)
	if err != nil {
		return StaleRecovery{}, fmt.Errorf("fail stale jobs: %w", err)
	}

	// Whatever is still stale goes back to the queue.
	pending, err := updatedJobIDsTx(ctx, tx, `
UPDATE jobs
SET state = ?, lease_owner = '', lease_deadline = NULL, heartbeat_at = NULL,
	last_error = ?, updated_at = ?, completed_at = NULL
WHERE `+staleWhere+`
RETURNING id
`, append([]any{
		string(domain.JobStatePending),
		pendingError,
		encodeTime(now),
	}, args...)...)
	if err != nil {
		return StaleRecovery{}, fmt.Errorf("requeue stale jobs: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return StaleRecovery{}, fmt.Errorf("commit recovery transaction: %w", err)
	}

	if len(pending) > 0 {
		s.notifyWork()
	}
	ended := append(skipped, failed...)
	return StaleRecovery{Recovered: int64(len(ended) + len(pending)), Released: released, Ended: ended}, nil
}

func releasedLeasesTx(ctx context.Context, tx *sql.Tx, where string, args []any) (released []ReleasedLease, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT jobs.id, jobs.lease_owner FROM jobs WHERE `+where+` ORDER BY jobs.id`, args...)
	if err != nil {
		return nil, fmt.Errorf("list stale leases: %w", err)
	}
	defer closeRows(rows, &err, "close stale leases")
	for rows.Next() {
		var lease ReleasedLease
		if err := rows.Scan(&lease.JobID, &lease.WorkerID); err != nil {
			return nil, fmt.Errorf("scan stale lease: %w", err)
		}
		released = append(released, lease)
	}
	return released, rows.Err()
}

// updatedJobIDsTx runs an UPDATE of jobs that ends in RETURNING id and
// returns the ids of the rows it changed.
func updatedJobIDsTx(ctx context.Context, tx *sql.Tx, query string, args ...any) (ids []domain.JobID, err error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer closeRows(rows, &err, "close updated job ids")
	for rows.Next() {
		var id domain.JobID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func jobTargetActiveTx(ctx context.Context, tx *sql.Tx, jobID domain.JobID) (bool, error) {
	var active bool
	err := tx.QueryRowContext(ctx, `
SELECT `+activeOccurrenceTargetSQL+`
FROM jobs
WHERE id = ?
`, int64(jobID)).Scan(&active)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, fmt.Errorf("check job occurrence lifecycle: %w", err)
	}
	return active, nil
}
