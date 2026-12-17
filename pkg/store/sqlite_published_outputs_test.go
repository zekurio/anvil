package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/marker"
	replacepkg "github.com/zekurio/anvil/pkg/replace"
)

// runJobToPublish leases the library's next job and carries it to the state
// a publish leaves it in, ready to complete.
func runJobToPublish(t *testing.T, state *SQLiteStore, now time.Time) (domain.Job, domain.Attempt) {
	t.Helper()
	ctx := context.Background()
	job, err := state.LeaseNextJob(ctx, "worker-1", now.Add(time.Hour), now)
	if err != nil || job == nil {
		t.Fatalf("LeaseNextJob = %v, %v", job, err)
	}
	attempt, err := state.StartAttempt(ctx, job.ID, "worker-1", nil, nil, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, next := range []domain.JobState{domain.JobStateValidating, domain.JobStateReplacing} {
		if _, err := state.TransitionJob(ctx, job.ID, next, now, ""); err != nil {
			t.Fatal(err)
		}
	}
	return *job, attempt
}

func TestCompleteJobOccurrenceRecordsPublishedOutput(t *testing.T) {
	ctx := context.Background()
	state := openTestStore(t)
	mustCreateLibrary(t, state, "movies")
	applyScanForTest(t, ctx, state, "movies", scanTestEntry(1))
	now := time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)
	job, attempt := runJobToPublish(t, state, now)

	sample := marker.Sample{SizeBytes: 4096, Hash: "5ab1e"}
	if err := state.CreatePublishOperation(ctx, replacepkg.PublishOperation{
		JobID: job.ID, Kind: "replacement", Mode: "replace", Stage: replacepkg.PublishStageCommitted,
		ArtifactPath: "/media/movies/movie.mkv.job-1.anvil-part", DestinationPath: "/media/movies/movie.mkv",
		ArtifactIdentity: replacepkg.FileIdentity{SizeBytes: sample.SizeBytes, Device: 1, Inode: 2},
		ContentSample:    sample.Hash, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, found, err := state.FindPublishedOutput(ctx, sample); err != nil || found {
		t.Fatalf("FindPublishedOutput before completion = %v, %v; want nothing", found, err)
	}
	completed, err := state.CompleteJobOccurrence(ctx, CompleteJobOccurrenceInput{
		JobID: job.ID, AttemptID: attempt.ID, VideoResult: domain.VideoResultCopiedNoFit, CompletedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if completed.VideoResult != domain.VideoResultCopiedNoFit {
		t.Fatalf("VideoResult = %q, want %q", completed.VideoResult, domain.VideoResultCopiedNoFit)
	}
	output, found, err := state.FindPublishedOutput(ctx, sample)
	if err != nil || !found {
		t.Fatalf("FindPublishedOutput = %v, %v; want the published file", found, err)
	}
	if output.JobID != job.ID || output.LibraryName != "movies" || output.Path != "/media/movies/movie.mkv" || !output.PublishedAt.Equal(now) {
		t.Fatalf("published output = %+v", output)
	}
	// The same content at another size is another file.
	if _, found, err := state.FindPublishedOutput(ctx, marker.Sample{SizeBytes: 4097, Hash: sample.Hash}); err != nil || found {
		t.Fatalf("FindPublishedOutput of another size = %v, %v; want nothing", found, err)
	}

	// The ledger outlives the job: a pruned job's file is still anvil's.
	if _, err := state.db.ExecContext(ctx, `DELETE FROM jobs`); err != nil {
		t.Fatal(err)
	}
	if _, found, err := state.FindPublishedOutput(ctx, sample); err != nil || !found {
		t.Fatalf("FindPublishedOutput after the job was deleted = %v, %v; want the row kept", found, err)
	}
}

func TestCompleteJobOccurrenceWithoutSampleRecordsNothing(t *testing.T) {
	ctx := context.Background()
	state := openTestStore(t)
	mustCreateLibrary(t, state, "movies")
	applyScanForTest(t, ctx, state, "movies", scanTestEntry(1))
	now := time.Now().UTC()
	job, attempt := runJobToPublish(t, state, now)
	// A journal written before samples were taken.
	if err := state.CreatePublishOperation(ctx, replacepkg.PublishOperation{
		JobID: job.ID, Kind: "replacement", Mode: "replace", Stage: replacepkg.PublishStageCommitted,
		ArtifactPath: "/media/movies/movie.mkv.job-1.anvil-part", DestinationPath: "/media/movies/movie.mkv",
		ArtifactIdentity: replacepkg.FileIdentity{SizeBytes: 1, Device: 1, Inode: 2}, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	completed, err := state.CompleteJobOccurrence(ctx, CompleteJobOccurrenceInput{JobID: job.ID, AttemptID: attempt.ID, CompletedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	if completed.VideoResult != "" {
		t.Fatalf("VideoResult = %q, want none recorded", completed.VideoResult)
	}
	var rows int
	if err := state.db.QueryRowContext(ctx, `SELECT count(*) FROM published_outputs`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("published outputs = %d, %v; want none", rows, err)
	}
}

// The version 10 migration forces the later generations a library that did
// not reprocess could only have made by a requeue, and leaves the scans of a
// library that reprocessed to the marker.
func TestMigrationToVersion10(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "anvil.db")
	state, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	mustCreateLibrary(t, state, "movies")
	mustCreateLibrary(t, state, "downloads")
	for _, library := range []domain.LibraryName{"movies", "downloads"} {
		applyScanForTest(t, ctx, state, library, scanTestEntry(1))
		applyScanForTest(t, ctx, state, library, scanTestEntry(2))
	}
	// Take the database back to version 9: no ledger, no job flags,
	// name-keyed libraries without disabled, and reprocess among the library
	// settings.
	for _, statement := range []string{
		`DROP TABLE published_outputs`,
		`DROP INDEX jobs_target_idx`,
		`DROP INDEX jobs_file_idx`,
		`ALTER TABLE jobs DROP COLUMN forced`,
		`ALTER TABLE jobs DROP COLUMN video_result`,
		`CREATE UNIQUE INDEX jobs_target_idx ON jobs(source_id, ifnull(asset_id, 0))`,
		`CREATE INDEX jobs_file_idx ON jobs(source_id, asset_id, state, updated_at)`,
		`CREATE TABLE libraries_v9 (
			name TEXT PRIMARY KEY,
			path TEXT NOT NULL,
			flow_id INTEGER NOT NULL REFERENCES flows(id) ON DELETE RESTRICT,
			arr_name TEXT REFERENCES arrs(name) ON DELETE RESTRICT,
			paused INTEGER NOT NULL DEFAULT 0 CHECK (paused IN (0, 1)),
			settings_json BLOB NOT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`INSERT INTO libraries_v9 (name, path, flow_id, arr_name, paused, settings_json, created_at, updated_at)
			SELECT name, path, flow_id, arr_name, paused, settings_json, created_at, updated_at FROM libraries`,
		`DROP TABLE libraries`,
		`ALTER TABLE libraries_v9 RENAME TO libraries`,
		`CREATE INDEX libraries_flow_idx ON libraries(flow_id)`,
		`CREATE INDEX libraries_arr_idx ON libraries(arr_name) WHERE arr_name IS NOT NULL`,
		`UPDATE libraries SET settings_json = json_set(CAST(settings_json AS TEXT), '$.reprocess', json(CASE name WHEN 'downloads' THEN 'true' ELSE 'false' END))`,
		`ALTER TABLE media_assets DROP COLUMN subtitle_files`,
		`UPDATE schema_migrations SET version = 9 WHERE version = 12`,
	} {
		if _, err := state.db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}

	state, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := state.Close(); err != nil {
			t.Error(err)
		}
	})
	rows, err := state.db.QueryContext(ctx, `
SELECT j.library_name, s.generation, j.forced
FROM jobs j JOIN media_sources s ON s.id = j.source_id
ORDER BY j.library_name, s.generation`)
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		library    string
		generation int
		forced     bool
	}
	var got []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.library, &r.generation, &r.forced); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	want := []row{{"downloads", 1, false}, {"downloads", 2, false}, {"movies", 1, false}, {"movies", 2, true}}
	if len(got) != len(want) {
		t.Fatalf("jobs = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("jobs = %+v, want %+v", got, want)
		}
	}
	var settings string
	if err := state.db.QueryRowContext(ctx, `SELECT CAST(settings_json AS TEXT) FROM libraries WHERE name = 'downloads'`).Scan(&settings); err != nil {
		t.Fatal(err)
	}
	var hasReprocess bool
	if err := state.db.QueryRowContext(ctx, `SELECT json_type(?, '$.reprocess') IS NOT NULL`, settings).Scan(&hasReprocess); err != nil || hasReprocess {
		t.Fatalf("settings = %s, %v; want reprocess removed", settings, err)
	}
	if _, found, err := state.FindPublishedOutput(ctx, marker.Sample{SizeBytes: 1, Hash: "x"}); err != nil || found {
		t.Fatalf("FindPublishedOutput after the migration = %v, %v", found, err)
	}
}
