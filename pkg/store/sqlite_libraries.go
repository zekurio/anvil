package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zekurio/anvil/pkg/config"
	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/flow"
	replacepkg "github.com/zekurio/anvil/pkg/replace"
)

// Library is a stored library: its settings in the shape every loop of the
// daemon reads them in, plus when the row was last written. When it was
// created is part of the settings (config.LibraryConfig.CreatedAt), because
// the runtime snapshot carries it as the row's identity.
type Library struct {
	config.LibraryConfig
	UpdatedAt time.Time
}

// librarySettings is the JSON kept in libraries.settings_json: everything
// about a library no query filters, joins, or sorts on.
type librarySettings struct {
	ScanInterval     string        `json:"scan_interval"`
	Priority         int           `json:"priority"`
	ConcurrencyLimit int           `json:"concurrency_limit"`
	Rules            []config.Rule `json:"rules"`
	RuleFallback     string        `json:"rule_fallback"`
	StableFor        string        `json:"stable_for"`
	PackageMode      string        `json:"package_mode"`
	IgnorableGlobs   []string      `json:"ignorable_globs"`
}

const libraryColumns = `id, name, path, flow_id, arr_name, paused, disabled, settings_json, created_at, updated_at`

func (s *SQLiteStore) ListLibraries(ctx context.Context) ([]Library, error) {
	return listLibraries(ctx, s.db)
}

// listLibraries reads every library through a *sql.DB or a *sql.Tx.
func listLibraries(ctx context.Context, q rowsQuerier) (libraries []Library, err error) {
	rows, err := q.QueryContext(ctx, `SELECT `+libraryColumns+` FROM libraries ORDER BY name COLLATE NOCASE, id`)
	if err != nil {
		return nil, fmt.Errorf("list libraries: %w", err)
	}
	defer closeRows(rows, &err, "close libraries")
	libraries = []Library{}
	for rows.Next() {
		item, err := scanLibrary(rows)
		if err != nil {
			return nil, err
		}
		libraries = append(libraries, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate libraries: %w", err)
	}
	return libraries, nil
}

func (s *SQLiteStore) GetLibrary(ctx context.Context, name string) (Library, error) {
	return getLibrary(ctx, s.db, name)
}

func getLibrary(ctx context.Context, q rowQuerier, name string) (Library, error) {
	return scanLibrary(q.QueryRowContext(ctx, `SELECT `+libraryColumns+` FROM libraries WHERE name = ?`, name))
}

func (s *SQLiteStore) GetLibraryByID(ctx context.Context, id int64) (Library, error) {
	return getLibraryByID(ctx, s.db, id)
}

func getLibraryByID(ctx context.Context, q rowQuerier, id int64) (Library, error) {
	return scanLibrary(q.QueryRowContext(ctx, `SELECT `+libraryColumns+` FROM libraries WHERE id = ?`, id))
}

func libraryNameFreeTx(ctx context.Context, tx *sql.Tx, name string, exceptID int64) error {
	var taken int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM libraries WHERE name = ? AND id != ?`, name, exceptID).Scan(&taken); err != nil {
		return fmt.Errorf("check library name: %w", err)
	}
	if taken > 0 {
		return fmt.Errorf("%w: a library named %q already exists", ErrNameTaken, name)
	}
	return nil
}

func (s *SQLiteStore) CreateLibrary(ctx context.Context, library config.LibraryConfig, now time.Time) (Library, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Library{}, fmt.Errorf("begin library creation: %w", err)
	}
	defer rollback(tx)
	created, err := createLibraryTx(ctx, tx, library, defaultNow(now))
	if err != nil {
		return Library{}, err
	}
	if err := tx.Commit(); err != nil {
		return Library{}, fmt.Errorf("commit library creation: %w", err)
	}
	return created, nil
}

func createLibraryTx(ctx context.Context, tx *sql.Tx, library config.LibraryConfig, now time.Time) (Library, error) {
	name := strings.TrimSpace(library.Name)
	if name == "" {
		return Library{}, errors.New("library name is required")
	}
	library.Name = name
	if err := libraryNameFreeTx(ctx, tx, name, 0); err != nil {
		return Library{}, err
	}
	if err := libraryReferencesExistTx(ctx, tx, library); err != nil {
		return Library{}, err
	}
	settings, err := encodeLibrarySettings(library)
	if err != nil {
		return Library{}, err
	}
	result, err := tx.ExecContext(ctx, `
INSERT INTO libraries (name, path, flow_id, arr_name, paused, disabled, settings_json, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
`, name, library.Path, library.FlowID, nullableName(library.Arr), library.Paused, library.Disabled, settings, encodeTime(now), encodeTime(now))
	if err != nil {
		return Library{}, fmt.Errorf("create library %q: %w", name, err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return Library{}, fmt.Errorf("library id: %w", err)
	}
	return getLibraryByID(ctx, tx, id)
}

// UpdateLibrary replaces a library's settings, including its name. Renaming
// carries every table row that stores the library's name and rewrites any
// check.library flow node that references it, all in the same transaction.
func (s *SQLiteStore) UpdateLibrary(ctx context.Context, id int64, library config.LibraryConfig, now time.Time) (Library, error) {
	now = defaultNow(now)
	name := strings.TrimSpace(library.Name)
	if name == "" {
		return Library{}, errors.New("library name is required")
	}
	library.Name = name
	settings, err := encodeLibrarySettings(library)
	if err != nil {
		return Library{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Library{}, fmt.Errorf("begin library update: %w", err)
	}
	defer rollback(tx)
	current, err := getLibraryByID(ctx, tx, id)
	if err != nil {
		return Library{}, err
	}
	if err := libraryNameFreeTx(ctx, tx, name, id); err != nil {
		return Library{}, err
	}
	if err := libraryReferencesExistTx(ctx, tx, library); err != nil {
		return Library{}, err
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE libraries
SET name = ?, path = ?, flow_id = ?, arr_name = ?, paused = ?, disabled = ?, settings_json = ?, updated_at = ?
WHERE id = ?
`, name, library.Path, library.FlowID, nullableName(library.Arr), library.Paused, library.Disabled, settings, encodeTime(now), id); err != nil {
		return Library{}, fmt.Errorf("update library %d: %w", id, err)
	}
	if current.Name != name {
		if err := renameLibraryReferencesTx(ctx, tx, current.Name, name, now); err != nil {
			return Library{}, err
		}
	}
	// A job carries the priority its library had when the scan enqueued it,
	// and the scheduler leases by that column. Without this a new priority
	// would only reach files found from now on, and the queue the operator
	// wanted to reorder would stay as it was. Jobs that are done follow too,
	// so that one retried later runs at the library's priority. updated_at is
	// left alone: nothing happened to the job.
	if current.Priority != library.Priority {
		if _, err := tx.ExecContext(ctx, `UPDATE jobs SET priority = ? WHERE library_name = ? AND priority != ?`, library.Priority, name, library.Priority); err != nil {
			return Library{}, fmt.Errorf("update job priority of library %q: %w", name, err)
		}
	}
	updated, err := getLibraryByID(ctx, tx, id)
	if err != nil {
		return Library{}, err
	}
	if err := tx.Commit(); err != nil {
		return Library{}, fmt.Errorf("commit library update: %w", err)
	}
	return updated, nil
}

// renameLibraryReferencesTx moves every table that stores library_name and
// every check.library flow node from oldName to newName in one transaction.
func renameLibraryReferencesTx(ctx context.Context, tx *sql.Tx, oldName, newName string, now time.Time) error {
	for _, statement := range []string{
		`UPDATE jobs SET library_name = ? WHERE library_name = ?`,
		`UPDATE media_sources SET library_name = ? WHERE library_name = ?`,
		`UPDATE library_scans SET library_name = ? WHERE library_name = ?`,
		`UPDATE source_scans SET library_name = ? WHERE library_name = ?`,
		`UPDATE published_outputs SET library_name = ? WHERE library_name = ?`,
	} {
		if _, err := tx.ExecContext(ctx, statement, newName, oldName); err != nil {
			return fmt.Errorf("rename library %q to %q: %w", oldName, newName, err)
		}
	}
	type flowUpdate struct {
		id    int64
		graph []byte
	}
	var updates []flowUpdate
	rows, err := tx.QueryContext(ctx, `SELECT `+flowColumns+` FROM flows`)
	if err != nil {
		return fmt.Errorf("list flows for library rename: %w", err)
	}
	for rows.Next() {
		item, err := scanFlow(rows)
		if err != nil {
			return errors.Join(err, rows.Close())
		}
		renamed, changed := flow.RenameLibrary(item.Graph, oldName, newName)
		if !changed {
			continue
		}
		encoded, err := encodeGraph(renamed)
		if err != nil {
			return errors.Join(err, rows.Close())
		}
		updates = append(updates, flowUpdate{id: item.ID, graph: encoded})
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return fmt.Errorf("iterate flows for library rename: %w", err)
	}
	for _, update := range updates {
		if _, err := tx.ExecContext(ctx, `
UPDATE flows SET graph_json = ?, revision = revision + 1, updated_at = ? WHERE id = ?
`, update.graph, encodeTime(now), update.id); err != nil {
			return fmt.Errorf("update flow %d for library rename: %w", update.id, err)
		}
	}
	return nil
}

// DeletedJob is a job that went away, with its library or because a requeue
// superseded it, as it stood in the
// transaction that deleted it. Once the rows are gone this is the only record
// of what the job left on disk: its scratch under the temp dir, and possibly
// a part file beside a destination.
type DeletedJob struct {
	ID   domain.JobID
	Slug string
	// Staged is set for a job that ran an attempt and did not complete. Only
	// such a job can have left an unpublished artifact: a completed one
	// published it or never wrote one.
	Staged *StagedJob
}

// StagedJob is what it takes to find the artifacts a job's attempts may have
// staged: the job and its occurrence, which plan the destination, the
// attempts, whose library snapshots decide where each one staged, and the
// publish journal.
type StagedJob struct {
	Job    domain.Job
	Source domain.MediaSource
	// Asset is the zero asset for a job without one.
	Asset    domain.MediaAsset
	Attempts []domain.Attempt
	// Journal is the job's publish journal, nil when it has none.
	Journal *replacepkg.PublishOperation
}

// LibraryBusyError is why DeleteLibrary refused, in counts. It wraps
// ErrActiveWork.
type LibraryBusyError struct {
	Library string
	// Running counts jobs a worker holds, by the job row (leased, running,
	// validating, or replacing) or by the worker's own account of the
	// attempts it still runs, whichever says so.
	Running int64
	// Publishing counts jobs whose publish was interrupted part-way and has
	// not been resumed yet, whatever their state: the journal is at prepared,
	// published, or source_cleaned. A publish that stopped in conflict is not
	// counted; see DeleteLibrary.
	Publishing int64
}

func (e *LibraryBusyError) Error() string {
	const resume = "an interrupted publish finishes the next time its job runs (retry a failed job, resume a paused library)"
	switch {
	case e.Running > 0 && e.Publishing > 0:
		return fmt.Sprintf("%v: library %q has %d running job(s) and %d job(s) with an interrupted publish; cancel the running ones or let them finish, and %s", ErrActiveWork, e.Library, e.Running, e.Publishing, resume)
	case e.Running > 0:
		return fmt.Sprintf("%v: library %q has %d running job(s); cancel them or let them finish, then delete it", ErrActiveWork, e.Library, e.Running)
	default:
		return fmt.Sprintf("%v: library %q has %d job(s) with an interrupted publish; %s, then delete it", ErrActiveWork, e.Library, e.Publishing, resume)
	}
}

func (e *LibraryBusyError) Unwrap() error {
	return ErrActiveWork
}

// DeleteLibrary removes a library together with every source, asset, job,
// attempt, and scan record it owns, in one transaction, and returns the jobs
// that went with it. The media files are not touched.
//
// Jobs that only wait go with the library: a pending job has never run, and
// one waiting to retry holds nothing a worker is using. The delete is refused
// with a *LibraryBusyError in exactly two cases, and nothing is deleted then:
//
//   - a worker holds one of the library's jobs: the row is leased, running,
//     validating, or replacing, or inFlight names it. Its attempt writes a
//     part file and may be about to replace a media file; deleting the row
//     under it would leave that work without a record. inFlight is the
//     worker's own account and covers what the row cannot: a canceled job is
//     terminal the moment the cancel commits, while its attempt may still be
//     stopping ffmpeg and cleaning up.
//   - the publish of a job was interrupted part-way: its journal is at
//     prepared, published, or source_cleaned. The journal names a destination
//     file and possibly a backup on disk that only the job's next attempt can
//     finish with, and deleting the row would strand them. This holds whatever
//     the job's state, so a job waiting to retry an interrupted publish keeps
//     its library.
//
// A publish that stopped in conflict does not refuse the delete. No attempt
// can move a conflict, so it would keep its library forever; it waits for the
// operator, like it does for a cancel (see cancelSkipReasonTx), and deleting
// the library is the operator letting go of it. What the conflict left on
// disk stays there; the returned journal says which files those are.
//
// The checks, the read of what the deleted jobs staged, and the delete share
// one transaction, and the store has a single connection, so between them no
// job can be leased, start an attempt, stage, or fail into the queue. inFlight
// is called inside the transaction for the same reason: a worker registers
// its attempt before it asks the store to start it, so one that is not
// registered by then cannot start one of these jobs any more. A nil inFlight
// leaves the rows to speak alone.
func (s *SQLiteStore) DeleteLibrary(ctx context.Context, id int64, inFlight func() []domain.JobID) ([]DeletedJob, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin library deletion: %w", err)
	}
	defer rollback(tx)
	current, err := getLibraryByID(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	name := current.Name

	held := []domain.JobState{domain.JobStateLeased, domain.JobStateRunning, domain.JobStateValidating, domain.JobStateReplacing}
	args := []any{name}
	for _, state := range held {
		args = append(args, string(state))
	}
	running, err := jobIDsTx(ctx, tx, `SELECT id FROM jobs WHERE library_name = ? AND state IN (`+placeholders(len(held))+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("list running jobs of library %q: %w", name, err)
	}
	busyJobs := make(map[domain.JobID]struct{}, len(running))
	for _, jobID := range running {
		busyJobs[jobID] = struct{}{}
	}
	if inFlight != nil {
		for _, jobID := range inFlight() {
			busyJobs[jobID] = struct{}{}
		}
	}
	busy := LibraryBusyError{Library: name, Running: int64(len(busyJobs))}
	if err := tx.QueryRowContext(ctx, `
SELECT count(*) FROM jobs j WHERE j.library_name = ? AND `+publishInFlightCondition,
		append([]any{name}, settledPublishStages()...)...).Scan(&busy.Publishing); err != nil {
		return nil, fmt.Errorf("count journaled jobs of library %q: %w", name, err)
	}
	if busy.Running > 0 || busy.Publishing > 0 {
		return nil, &busy
	}

	deleted, err := deletedJobsTx(ctx, tx, `j.library_name = ?`, name)
	if err != nil {
		return nil, fmt.Errorf("jobs of library %q: %w", name, err)
	}

	// Jobs go first by name: a job row always carries its library, also when
	// the source it points at was recorded under another one by mistake.
	// Attempts, attempt events, publish journals, and assets follow by cascade.
	for _, statement := range []string{
		`DELETE FROM jobs WHERE library_name = ?`,
		`DELETE FROM media_sources WHERE library_name = ?`,
		`DELETE FROM source_scans WHERE library_name = ?`,
		`DELETE FROM library_scans WHERE library_name = ?`,
	} {
		if _, err := tx.ExecContext(ctx, statement, name); err != nil {
			return nil, fmt.Errorf("delete library %q: %w", name, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM libraries WHERE id = ?`, id); err != nil {
		return nil, fmt.Errorf("delete library %q: %w", name, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit library deletion: %w", err)
	}
	return deleted, nil
}

// deletedJobsTx reads the jobs (alias j) that meet condition, as the
// transaction that is about to delete them returns them.
func deletedJobsTx(ctx context.Context, tx *sql.Tx, condition string, args ...any) ([]DeletedJob, error) {
	rows, err := tx.QueryContext(ctx, `SELECT j.id, COALESCE(j.slug, ''), j.state, j.attempt_count FROM jobs j WHERE `+condition+` ORDER BY j.id`, args...)
	if err != nil {
		return nil, fmt.Errorf("list jobs to delete: %w", err)
	}
	var deleted []DeletedJob
	var staged []int
	for rows.Next() {
		var job DeletedJob
		var state domain.JobState
		var attempts int
		if err := rows.Scan(&job.ID, &job.Slug, &state, &attempts); err != nil {
			return nil, errors.Join(fmt.Errorf("scan job to delete: %w", err), rows.Close())
		}
		if attempts > 0 && state != domain.JobStateComplete {
			staged = append(staged, len(deleted))
		}
		deleted = append(deleted, job)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("list jobs to delete: %w", err)
	}
	for _, index := range staged {
		job, err := stagedJobTx(ctx, tx, deleted[index].ID)
		if err != nil {
			return nil, fmt.Errorf("read what job %d staged: %w", deleted[index].ID, err)
		}
		deleted[index].Staged = &job
	}
	return deleted, nil
}

func stagedJobTx(ctx context.Context, tx *sql.Tx, id domain.JobID) (StagedJob, error) {
	job, err := getJobTx(ctx, tx, id)
	if err != nil {
		return StagedJob{}, err
	}
	staged := StagedJob{Job: job}
	if staged.Source, err = getMediaSourceTx(ctx, tx, job.SourceID); err != nil {
		return StagedJob{}, fmt.Errorf("get source: %w", err)
	}
	if job.AssetID != 0 {
		if staged.Asset, err = getMediaAssetTx(ctx, tx, job.AssetID); err != nil {
			return StagedJob{}, fmt.Errorf("get asset: %w", err)
		}
	}
	if staged.Attempts, err = listAttemptsForJob(ctx, tx, id); err != nil {
		return StagedJob{}, err
	}
	operation, journaled, err := getPublishOperation(ctx, tx, id)
	if err != nil {
		return StagedJob{}, err
	}
	if journaled {
		staged.Journal = &operation
	}
	return staged, nil
}

// jobIDsTx runs a query that selects job ids.
func jobIDsTx(ctx context.Context, tx *sql.Tx, query string, args ...any) (ids []domain.JobID, err error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer closeRows(rows, &err, "close job ids")
	for rows.Next() {
		var id domain.JobID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// LibraryOverview summarizes one library: what a scan last found, how its
// jobs stand, and what completed jobs saved.
type LibraryOverview struct {
	// Files and TotalBytes cover the media files a scan currently knows.
	Files      int64
	TotalBytes int64
	// Jobs counts the library's jobs by state.
	Jobs map[domain.JobState]int64
	// SavedBytes is input minus output size over completed jobs that
	// recorded both.
	SavedBytes int64
	// MeasuredInputBytes covers the same jobs, including those whose output grew.
	MeasuredInputBytes int64
	LastScanAt         *time.Time
}

// LibraryOverviews returns the overview of every library that has anything
// recorded, keyed by name. A library absent from the result has no files, no
// jobs, and no finished scan.
func (s *SQLiteStore) LibraryOverviews(ctx context.Context) (map[string]LibraryOverview, error) {
	overviews := make(map[string]LibraryOverview)
	entry := func(name string) LibraryOverview {
		overview := overviews[name]
		if overview.Jobs == nil {
			overview.Jobs = make(map[domain.JobState]int64)
		}
		return overview
	}
	err := s.eachRow(ctx, "library file totals", `
SELECT s.library_name, count(*), COALESCE(sum(a.size_bytes), 0)
FROM media_sources s
JOIN media_assets a ON a.source_id = s.id AND a.is_current = 1 AND a.status != 'missing'
WHERE s.is_current = 1 AND s.status != 'missing'
GROUP BY s.library_name`, nil, func(rows *sql.Rows) error {
		var name string
		var files, bytes int64
		if err := rows.Scan(&name, &files, &bytes); err != nil {
			return err
		}
		overview := entry(name)
		overview.Files, overview.TotalBytes = files, bytes
		overviews[name] = overview
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.eachRow(ctx, "library job totals", `
SELECT library_name, state, count(*),
	COALESCE(sum(input_size_bytes - output_size_bytes) FILTER (WHERE state = 'complete' AND input_size_bytes > 0 AND output_size_bytes > 0), 0),
	COALESCE(sum(input_size_bytes) FILTER (WHERE state = 'complete' AND input_size_bytes > 0 AND output_size_bytes > 0), 0)
FROM jobs
GROUP BY library_name, state`, nil, func(rows *sql.Rows) error {
		var name string
		var state domain.JobState
		var count, saved, measured int64
		if err := rows.Scan(&name, &state, &count, &saved, &measured); err != nil {
			return err
		}
		overview := entry(name)
		overview.Jobs[state] = count
		overview.SavedBytes += saved
		overview.MeasuredInputBytes += measured
		overviews[name] = overview
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.eachRow(ctx, "library scan times", `
SELECT library_name, applied_at FROM library_scans WHERE applied_at IS NOT NULL`, nil, func(rows *sql.Rows) error {
		var name string
		var appliedAt sql.NullString
		if err := rows.Scan(&name, &appliedAt); err != nil {
			return err
		}
		overview := entry(name)
		overview.LastScanAt = parseNullTimePtr(appliedAt)
		overviews[name] = overview
		return nil
	})
	if err != nil {
		return nil, err
	}
	return overviews, nil
}

// eachRow runs a query and hands every row to scan.
func (s *SQLiteStore) eachRow(ctx context.Context, what, query string, args []any, scan func(*sql.Rows) error) (err error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("query %s: %w", what, err)
	}
	defer closeRows(rows, &err, "close "+what)
	for rows.Next() {
		if err := scan(rows); err != nil {
			return fmt.Errorf("scan %s: %w", what, err)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate %s: %w", what, err)
	}
	return nil
}

// libraryNamesTx lists the libraries matching a condition, sorted.
func libraryNamesTx(ctx context.Context, tx *sql.Tx, condition string, args ...any) (names []string, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT name FROM libraries WHERE `+condition+` ORDER BY name COLLATE NOCASE, id`, args...)
	if err != nil {
		return nil, fmt.Errorf("list libraries: %w", err)
	}
	defer closeRows(rows, &err, "close library names")
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("scan library name: %w", err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate library names: %w", err)
	}
	return names, nil
}

// libraryReferencesExistTx turns a dangling flow or Arr reference into a
// worded error instead of a foreign-key failure.
func libraryReferencesExistTx(ctx context.Context, tx *sql.Tx, library config.LibraryConfig) error {
	if _, err := getFlow(ctx, tx, library.FlowID); errors.Is(err, ErrNotFound) {
		return fmt.Errorf("library %q: flow %d: %w", library.Name, library.FlowID, ErrNotFound)
	} else if err != nil {
		return err
	}
	if library.Arr == "" {
		return nil
	}
	if _, err := getArr(ctx, tx, library.Arr); errors.Is(err, ErrNotFound) {
		return fmt.Errorf("library %q: arr %q: %w", library.Name, library.Arr, ErrNotFound)
	} else if err != nil {
		return err
	}
	return nil
}

func nullableName(name string) any {
	if name == "" {
		return nil
	}
	return name
}

func encodeLibrarySettings(library config.LibraryConfig) ([]byte, error) {
	settings := librarySettings{
		Priority:         library.Priority,
		ConcurrencyLimit: library.ConcurrencyLimit,
		Rules:            library.Rules,
		RuleFallback:     config.NormalizeRuleFallback(library.RuleFallback),
		PackageMode:      library.PackageMode,
		IgnorableGlobs:   library.IgnorableGlobs,
	}
	if library.ScanInterval.Duration > 0 {
		settings.ScanInterval = library.ScanInterval.String()
	}
	if library.StableFor.Duration > 0 {
		settings.StableFor = library.StableFor.String()
	}
	if settings.Rules == nil {
		settings.Rules = []config.Rule{}
	}
	if settings.IgnorableGlobs == nil {
		settings.IgnorableGlobs = []string{}
	}
	data, err := json.Marshal(settings)
	if err != nil {
		return nil, fmt.Errorf("encode settings of library %q: %w", library.Name, err)
	}
	return data, nil
}

func scanLibrary(row scanner) (Library, error) {
	var item Library
	var arr sql.NullString
	var raw []byte
	var createdAt, updatedAt string
	err := row.Scan(&item.ID, &item.Name, &item.Path, &item.FlowID, &arr, &item.Paused, &item.Disabled, &raw, &createdAt, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Library{}, ErrNotFound
	}
	if err != nil {
		return Library{}, fmt.Errorf("scan library: %w", err)
	}
	var settings librarySettings
	if err := json.Unmarshal(raw, &settings); err != nil {
		return Library{}, fmt.Errorf("decode settings of library %q: %w", item.Name, err)
	}
	scanInterval, err := parseStoredDuration(settings.ScanInterval)
	if err != nil {
		return Library{}, fmt.Errorf("library %q scan_interval: %w", item.Name, err)
	}
	stableFor, err := parseStoredDuration(settings.StableFor)
	if err != nil {
		return Library{}, fmt.Errorf("library %q stable_for: %w", item.Name, err)
	}
	item.Arr = arr.String
	item.ScanInterval = config.Duration{Duration: scanInterval}
	item.Priority = settings.Priority
	item.ConcurrencyLimit = settings.ConcurrencyLimit
	item.Rules = settings.Rules
	if item.Rules == nil {
		item.Rules = []config.Rule{}
	}
	item.RuleFallback = config.NormalizeRuleFallback(settings.RuleFallback)
	item.StableFor = config.Duration{Duration: stableFor}
	item.PackageMode = settings.PackageMode
	item.IgnorableGlobs = settings.IgnorableGlobs
	if item.IgnorableGlobs == nil {
		item.IgnorableGlobs = []string{}
	}
	item.CreatedAt = parseTime(createdAt)
	item.UpdatedAt = parseTime(updatedAt)
	return item, nil
}

func parseStoredDuration(text string) (time.Duration, error) {
	if text == "" {
		return 0, nil
	}
	return time.ParseDuration(text)
}
