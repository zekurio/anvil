package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/zekurio/anvil/pkg/domain"
	replacepkg "github.com/zekurio/anvil/pkg/replace"
)

// journalJob gives a job a publish journal at stage, the way the publish
// block does while the job's worker holds it.
func journalJob(t *testing.T, s *SQLiteStore, id domain.JobID, stage replacepkg.PublishStage) {
	t.Helper()
	if _, err := s.db.ExecContext(context.Background(), `INSERT INTO publish_operations (job_id, stage, operation_json, created_at, updated_at) VALUES (?, ?, '{}', '', '')`, int64(id), string(stage)); err != nil {
		t.Fatal(err)
	}
}

func setJob(t *testing.T, s *SQLiteStore, id domain.JobID, state domain.JobState, attempts int, owner string, deadline time.Time) {
	t.Helper()
	var leaseDeadline any
	if !deadline.IsZero() {
		leaseDeadline = encodeTime(deadline)
	}
	if _, err := s.db.ExecContext(context.Background(), `UPDATE jobs SET state = ?, attempt_count = ?, lease_owner = ?, lease_deadline = ? WHERE id = ?`, string(state), attempts, owner, leaseDeadline, int64(id)); err != nil {
		t.Fatal(err)
	}
}

func jobOf(t *testing.T, s *SQLiteStore, path string) domain.Job {
	t.Helper()
	var id int64
	if err := s.db.QueryRowContext(context.Background(), `SELECT j.id FROM jobs j JOIN media_sources s ON s.id = j.source_id WHERE s.relative_path = ? ORDER BY j.id DESC LIMIT 1`, path).Scan(&id); err != nil {
		t.Fatal(err)
	}
	job, err := s.GetJob(context.Background(), domain.JobID(id))
	if err != nil {
		t.Fatal(err)
	}
	return job
}

// A replace or a move in flight is what makes a file disappear from its
// library. The scan that notices must leave the job waiting for the recovery
// that finishes the publish, and the job must still be leasable and
// retryable although its occurrence is gone.
func TestRetiredOccurrenceKeepsAJobThatOwnsAJournal(t *testing.T) {
	ctx := context.Background()
	s := scanStore(t)
	applyEntries(t, s, scanToken(t, s), nil, pathEntry("journaled.mkv", 1), pathEntry("plain.mkv", 1))
	journaled := jobOf(t, s, "journaled.mkv")
	plain := jobOf(t, s, "plain.mkv")
	setJob(t, s, journaled.ID, domain.JobStateRetrying, 1, "", time.Time{})
	setJob(t, s, plain.ID, domain.JobStateRetrying, 1, "", time.Time{})
	journalJob(t, s, journaled.ID, replacepkg.PublishStagePublished)

	result := applyEntries(t, s, scanToken(t, s), nil)
	if !slices.Equal(result.RetiredJobs, []domain.JobID{plain.ID}) {
		t.Fatalf("retired jobs = %v, want only %d", result.RetiredJobs, plain.ID)
	}
	if got := jobOf(t, s, "plain.mkv"); got.State != domain.JobStateSkipped {
		t.Errorf("job without a journal = %s, want skipped", got.State)
	}
	if got := jobOf(t, s, "journaled.mkv"); got.State != domain.JobStateRetrying {
		t.Fatalf("job with a journal = %s, want it still waiting", got.State)
	}

	if _, err := s.TransitionJob(ctx, journaled.ID, domain.JobStatePending, time.Now(), ""); err != nil {
		t.Fatal(err)
	}
	if got := jobOf(t, s, "journaled.mkv"); got.State != domain.JobStatePending {
		t.Fatalf("job with a journal after requeue = %s, want pending", got.State)
	}
	now := time.Now()
	leased, err := s.LeaseNextJob(ctx, "w1", now.Add(time.Hour), now)
	if err != nil || leased == nil || leased.ID != journaled.ID {
		t.Fatalf("LeaseNextJob = %+v, %v; want the job with the journal", leased, err)
	}

	// Failed for good, it can still be retried, and its recovery run.
	setJob(t, s, journaled.ID, domain.JobStateFailed, 3, "", time.Time{})
	if _, err := s.RetryJob(ctx, journaled.ID, now); err != nil {
		t.Fatalf("RetryJob of a job with a journal = %v", err)
	}
	if _, err := s.RetryJob(ctx, plain.ID, now); err == nil {
		t.Error("RetryJob of a retired job without a journal succeeded")
	}
}

func TestRecoveryKeepsAPublishInFlightRecoverable(t *testing.T) {
	ctx := context.Background()
	s := scanStore(t)
	paths := []string{"in-flight.mkv", "conflict.mkv", "exhausted.mkv", "leased.mkv", "fresh.mkv"}
	var entries []ScanEntry
	for _, path := range paths {
		entries = append(entries, pathEntry(path, 1))
	}
	applyEntries(t, s, scanToken(t, s), nil, entries...)
	now := time.Now().UTC()
	expired := now.Add(-time.Minute)
	ids := map[string]domain.JobID{}
	for i, path := range paths {
		ids[path] = jobOf(t, s, path).ID
		state := domain.JobStateRunning
		if path == "leased.mkv" {
			state = domain.JobStateLeased
		}
		deadline := expired
		if path == "fresh.mkv" {
			deadline = now.Add(time.Hour)
		}
		setJob(t, s, ids[path], state, 3, "worker-"+string(rune('a'+i)), deadline)
	}
	journalJob(t, s, ids["in-flight.mkv"], replacepkg.PublishStageSourceCleaned)
	journalJob(t, s, ids["conflict.mkv"], replacepkg.PublishStageConflict)
	// The in-flight job's input is gone too: the publish removed it.
	applyEntries(t, s, scanToken(t, s), nil, pathEntry("conflict.mkv", 1), pathEntry("exhausted.mkv", 1), pathEntry("leased.mkv", 1), pathEntry("fresh.mkv", 1))

	recovery, err := s.RecoverStaleJobs(ctx, 3, now)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]domain.JobState{
		"in-flight.mkv": domain.JobStatePending,
		"conflict.mkv":  domain.JobStateFailed,
		"exhausted.mkv": domain.JobStateFailed,
		// No attempt started under the lease, so it used none up.
		"leased.mkv": domain.JobStatePending,
		"fresh.mkv":  domain.JobStateRunning,
	}
	for path, state := range want {
		if got := jobOf(t, s, path).State; got != state {
			t.Errorf("job of %s = %s, want %s", path, got, state)
		}
	}
	if recovery.Recovered != 4 || len(recovery.Released) != 4 {
		t.Fatalf("recovery = %+v, want four leases released", recovery)
	}
	for _, lease := range recovery.Released {
		if lease.WorkerID == "" || lease.JobID == ids["fresh.mkv"] {
			t.Errorf("released lease %+v", lease)
		}
	}
	ended := slices.Clone(recovery.Ended)
	slices.Sort(ended)
	wantEnded := []domain.JobID{ids["conflict.mkv"], ids["exhausted.mkv"]}
	slices.Sort(wantEnded)
	if !slices.Equal(ended, wantEnded) {
		t.Errorf("ended = %v, want %v", ended, wantEnded)
	}

	// At start-up no worker runs, so a lease that has not expired is just as
	// abandoned.
	recovery, err = s.RecoverAllLeasedJobs(ctx, 3, now)
	if err != nil {
		t.Fatal(err)
	}
	if recovery.Recovered != 1 || len(recovery.Released) != 1 || recovery.Released[0].JobID != ids["fresh.mkv"] {
		t.Fatalf("start-up recovery = %+v, want the unexpired lease", recovery)
	}
	if got := jobOf(t, s, "fresh.mkv").State; got != domain.JobStateFailed {
		t.Errorf("job with an unexpired lease after start-up recovery = %s, want failed", got)
	}
}

func TestCreatePublishOperationNeedsAJobAWorkerHolds(t *testing.T) {
	ctx := context.Background()
	s, jobID := openPublishTestStore(t, ctx)
	artifact := filepath.Join(t.TempDir(), "movie.mkv.anvil-part")
	for state, want := range map[domain.JobState]error{
		domain.JobStatePending:  ErrNotFound,
		domain.JobStateRetrying: ErrNotFound,
		domain.JobStateFailed:   ErrNotFound,
		domain.JobStateComplete: ErrNotFound,
		domain.JobStateCanceled: ErrJobCanceled,
	} {
		setJob(t, s, jobID, state, 1, "", time.Time{})
		operation := replacepkg.PublishOperation{JobID: jobID, Stage: replacepkg.PublishStagePrepared, ArtifactPath: artifact}
		if err := s.CreatePublishOperation(ctx, operation); !errors.Is(err, want) {
			t.Errorf("CreatePublishOperation for a %s job = %v, want %v", state, err, want)
		}
	}
	setJob(t, s, jobID, domain.JobStateRunning, 1, "w1", time.Now().Add(time.Hour))
	createPublishTestOperation(t, ctx, s, jobID, replacepkg.PublishStagePrepared, artifact)
}

func TestTransitionLeasedJobRefusesAnotherWorker(t *testing.T) {
	ctx := context.Background()
	s := scanStore(t)
	applyEntries(t, s, scanToken(t, s), nil, pathEntry("film.mkv", 1))
	job := jobOf(t, s, "film.mkv")
	setJob(t, s, job.ID, domain.JobStateRunning, 1, "new-worker", time.Now().Add(time.Hour))
	if _, err := s.TransitionLeasedJob(ctx, job.ID, "old-worker", domain.JobStateFailed, time.Now(), "late"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("TransitionLeasedJob by a worker that lost the lease = %v, want ErrNotFound", err)
	}
	if got := jobOf(t, s, "film.mkv"); got.State != domain.JobStateRunning || got.LeaseOwner != "new-worker" {
		t.Fatalf("job = %s owned by %q, want it left to the new worker", got.State, got.LeaseOwner)
	}
	if _, err := s.TransitionLeasedJob(ctx, job.ID, "new-worker", domain.JobStateRetrying, time.Now(), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransitionLeasedJob(ctx, job.ID, "new-worker", domain.JobStatePending, time.Now(), ""); err != nil {
		t.Fatalf("a retrying job keeps its owner until it is pending: %v", err)
	}
}

func TestForceOccurrenceRefusesAPathWithAJournal(t *testing.T) {
	ctx := context.Background()
	s := scanStore(t)
	applyEntries(t, s, scanToken(t, s), nil, pathEntry("film.mkv", 2))
	job := jobOf(t, s, "film.mkv")
	setJob(t, s, job.ID, domain.JobStateComplete, 1, "", time.Time{})
	journalJob(t, s, job.ID, replacepkg.PublishStagePublished)
	_, err := s.ForceOccurrence(ctx, ForceOccurrenceInput{LibraryName: "test", LibraryCreatedAt: storedLibrary(t, s, "test").CreatedAt, SourceKind: domain.SourceKindFile, SourceRelativePath: "film.mkv", AssetRelativePath: "film.mkv", SourceFingerprint: domain.FileFingerprint{SizeBytes: 2}, AssetFingerprint: domain.FileFingerprint{SizeBytes: 2}})
	if !errors.Is(err, ErrActiveWork) {
		t.Fatalf("ForceOccurrence = %v, want ErrActiveWork", err)
	}
}

func TestJobSearchMatchesThePathOfAPackageAsset(t *testing.T) {
	ctx := context.Background()
	s := scanStore(t)
	entry := pathEntry("ep01.mkv", 1)
	entry.SourceKind = domain.SourceKindPackage
	entry.SourceRelativePath = "Show.S01"
	applyEntries(t, s, scanToken(t, s), nil, entry)
	for _, query := range []string{"Show.S01/ep01.mkv", "S01/ep01", "ep01.mkv"} {
		jobs, err := s.ListJobs(ctx, JobListFilter{Query: query})
		if err != nil || len(jobs) != 1 {
			t.Errorf("ListJobs(%q) = %d jobs, %v; want the package job", query, len(jobs), err)
		}
		if count, err := s.CountJobs(ctx, JobListFilter{Query: query}); err != nil || count != 1 {
			t.Errorf("CountJobs(%q) = %d, %v", query, count, err)
		}
	}
}

func TestEncodeTimeSortsAsText(t *testing.T) {
	base := time.Date(2026, 3, 1, 12, 0, 5, 0, time.UTC)
	times := []time.Time{base.Add(500 * time.Millisecond), base, base.Add(time.Nanosecond), base.Add(120 * time.Millisecond), base.Add(time.Second)}
	encoded := make([]string, len(times))
	for i, value := range times {
		encoded[i] = encodeTime(value)
		decoded, err := time.Parse(time.RFC3339Nano, encoded[i])
		if err != nil || !decoded.Equal(value) {
			t.Fatalf("encodeTime(%s) = %q, decodes to %s, %v", value, encoded[i], decoded, err)
		}
	}
	sort.Strings(encoded)
	sorted := slices.Clone(times)
	slices.SortFunc(sorted, func(a, b time.Time) int { return a.Compare(b) })
	for i, value := range sorted {
		if encoded[i] != encodeTime(value) {
			t.Fatalf("text order %v does not follow time order", encoded)
		}
	}
	if got := encodeTime(base); got != "2026-03-01T12:00:05.000000000Z" {
		t.Errorf("encodeTime = %q", got)
	}
}

func TestFileURIStoreIsSecuredAndFound(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	file := filepath.Join(dir, "anvil.db")
	uri := "file:" + file + "?_pragma=busy_timeout(1000)"

	if _, err := OpenReadOnly(ctx, uri); !errors.Is(err, ErrNotFound) {
		t.Fatalf("OpenReadOnly of a missing file: URI store = %v, want ErrNotFound", err)
	}
	state, err := Open(ctx, uri)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{dir: 0o700, file: 0o600} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("mode of %s = %o, want %o", path, got, want)
		}
	}
	readOnly, err := OpenReadOnly(ctx, uri)
	if err != nil {
		t.Fatalf("OpenReadOnly of a file: URI store = %v", err)
	}
	if err := readOnly.Close(); err != nil {
		t.Fatal(err)
	}

	memory := "file:anvil?mode=memory&cache=shared"
	if got := readOnlyDSN(memory); got != memory {
		t.Errorf("readOnlyDSN(%q) = %q, want it left in memory", memory, got)
	}
	if _, err := OpenReadOnly(ctx, memory); !errors.Is(err, ErrNotFound) {
		t.Errorf("OpenReadOnly of an in-memory URI = %v, want ErrNotFound", err)
	}
	if got := readOnlyDSN("file:" + file); !strings.Contains(got, "mode=ro") {
		t.Errorf("readOnlyDSN of a file = %q, want mode=ro", got)
	}
}

// Version 8 wrote settings_json as []byte, which SQLite stores as a BLOB.
func TestMigratesVersion8BlobSettings(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "anvil.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	now := encodeTime(time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC))
	if _, err := db.ExecContext(ctx, schemaVersion7); err != nil {
		t.Fatalf("prepare version 7 database: %v", err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := upgradeToVersion8(ctx, tx); err != nil {
		t.Fatalf("upgrade to version 8: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (5, ?), (6, ?), (7, ?), (8, ?)`, now, now, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO flows (id, name, graph_json, created_at, updated_at) VALUES (1, 'plain', ?, ?, ?)`, []byte(`{"nodes":[],"edges":[]}`), now, now); err != nil {
		t.Fatal(err)
	}
	settings := map[string][]byte{
		"movies": []byte(`{"scan_interval":"","priority":2,"concurrency_limit":0,"rules":[],"rule_fallback":"allow","replacement_mode":"copy","download":{"handoff_path":"","stable_for":"","package_mode":"","handoff_mode":"","preserve_relative_path":false,"cleanup_source_media":false,"prune_empty_dirs":false,"ignorable_globs":[]}}`),
		"inbox":  []byte(`{"scan_interval":"","priority":0,"concurrency_limit":1,"rules":[],"rule_fallback":"allow","replacement_mode":"","download":{"handoff_path":"/import","stable_for":"90s","package_mode":"directory","handoff_mode":"move","preserve_relative_path":true,"cleanup_source_media":true,"prune_empty_dirs":true,"ignorable_globs":["**/*.nfo"]}}`),
	}
	for name, kind := range map[string]string{"movies": "media", "inbox": "download"} {
		if _, err := db.ExecContext(ctx, `INSERT INTO libraries (name, kind, path, flow_id, paused, settings_json, created_at, updated_at) VALUES (?, ?, ?, 1, 0, ?, ?, ?)`, name, kind, "/"+name, settings[name], now, now); err != nil {
			t.Fatal(err)
		}
	}
	var blobs int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM libraries WHERE typeof(settings_json) = 'blob'`).Scan(&blobs); err != nil || blobs != 2 {
		t.Fatalf("version 8 rows hold %d blobs, %v; want 2", blobs, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	state, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := state.Close(); err != nil {
			t.Error(err)
		}
	})
	inbox, err := state.GetLibrary(ctx, "inbox")
	if err != nil {
		t.Fatal(err)
	}
	if inbox.StableFor.Duration != 90*time.Second || inbox.PackageMode != "directory" || !slices.Equal(inbox.IgnorableGlobs, []string{"**/*.nfo"}) {
		t.Errorf("inbox after migration = %+v", inbox)
	}
	movies, err := state.GetLibrary(ctx, "movies")
	if err != nil {
		t.Fatal(err)
	}
	if movies.PackageMode != "file" || movies.Priority != 2 {
		t.Errorf("movies after migration = %+v", movies)
	}
}
