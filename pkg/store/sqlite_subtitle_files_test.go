package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/zekurio/anvil/pkg/domain"
)

// filesEntry is the scan of movie.mkv by a library whose flow embeds
// subtitle files, with the digest of the files found beside it.
func filesEntry(digest string) ScanEntry {
	entry := scanTestEntry(1)
	entry.SubtitleFilesObserved = true
	entry.SubtitleFiles = digest
	return entry
}

type subtitleFilesFixture struct {
	t     *testing.T
	ctx   context.Context
	state *SQLiteStore
}

func newSubtitleFilesFixture(t *testing.T) subtitleFilesFixture {
	t.Helper()
	f := subtitleFilesFixture{t: t, ctx: context.Background(), state: openTestStore(t)}
	mustCreateLibrary(t, f.state, "movies")
	return f
}

func (f subtitleFilesFixture) scan(entry ScanEntry) ApplyScanResult {
	f.t.Helper()
	return applyScanForTest(f.t, f.ctx, f.state, "movies", entry)
}

func (f subtitleFilesFixture) asset() domain.MediaAsset {
	f.t.Helper()
	source, err := f.state.GetMediaSourceByPath(f.ctx, "movies", "movie.mkv")
	if err != nil {
		f.t.Fatal(err)
	}
	return mustCurrentAsset(f.t, f.state, source.ID)
}

// end puts the job of the current occurrence in a state, as a worker that
// ran it would have left it.
func (f subtitleFilesFixture) end(state domain.JobState) {
	f.t.Helper()
	asset := f.asset()
	if _, err := f.state.db.ExecContext(f.ctx, `UPDATE jobs SET state = ? WHERE asset_id = ?`, string(state), int64(asset.ID)); err != nil {
		f.t.Fatal(err)
	}
	if state != domain.JobStateComplete {
		return
	}
	for _, statement := range []string{
		`UPDATE media_assets SET status = 'processed' WHERE id = ?`,
		`UPDATE media_sources SET status = 'processed' WHERE id = (SELECT source_id FROM media_assets WHERE id = ?)`,
	} {
		if _, err := f.state.db.ExecContext(f.ctx, statement, int64(asset.ID)); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f subtitleFilesFixture) jobState(asset domain.MediaAsset) domain.JobState {
	f.t.Helper()
	job, err := f.state.GetJobForTarget(f.ctx, asset.SourceID, asset.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	return job.State
}

// A subtitle file that arrives after its video was processed queues the
// video again, as a new occurrence that accounts for the file.
func TestScanQueuesAVideoAgainForANewSubtitleFile(t *testing.T) {
	for _, ended := range []domain.JobState{domain.JobStateComplete, domain.JobStateSkipped} {
		t.Run(string(ended), func(t *testing.T) {
			f := newSubtitleFilesFixture(t)
			if result := f.scan(filesEntry("")); result.EnqueuedJobs != 1 {
				t.Fatalf("first EnqueuedJobs = %d, want 1", result.EnqueuedJobs)
			}
			first := f.asset()
			f.end(ended)
			if result := f.scan(filesEntry("")); result.EnqueuedJobs != 0 {
				t.Fatalf("EnqueuedJobs without a file = %d, want 0", result.EnqueuedJobs)
			}

			if result := f.scan(filesEntry("aaaa")); result.EnqueuedJobs != 1 {
				t.Fatalf("EnqueuedJobs for a new file = %d, want 1", result.EnqueuedJobs)
			}
			second := f.asset()
			if second.ID == first.ID || second.Generation != first.Generation+1 || second.SubtitleFiles != "aaaa" || second.Status != domain.MediaAssetActive {
				t.Fatalf("occurrence = %+v, want a new active one that accounts for the file (was %+v)", second, first)
			}
			if state := f.jobState(second); state != domain.JobStatePending {
				t.Fatalf("new job = %s, want it waiting", state)
			}
			if source, err := f.state.GetMediaSourceByPath(f.ctx, "movies", "movie.mkv"); err != nil || source.Status != domain.MediaSourceActive || source.ID != first.SourceID {
				t.Fatalf("source = %+v, %v; want the same source, active again", source, err)
			}
			// The job of the first occurrence keeps its outcome.
			if state := f.jobState(first); state != ended {
				t.Fatalf("first job = %s, want it left %s", state, ended)
			}
			if result := f.scan(filesEntry("aaaa")); result.EnqueuedJobs != 0 || f.asset().ID != second.ID {
				t.Fatalf("EnqueuedJobs for the same files = %d, want 0 and the same occurrence", result.EnqueuedJobs)
			}
		})
	}
}

func TestScanSettlesOtherSubtitleFileChangesWithoutAJob(t *testing.T) {
	tests := []struct {
		name string
		// state is the job's when the scan runs; empty leaves it waiting.
		state       domain.JobState
		known, seen string
		entry       func(*ScanEntry)
		// wantRecorded is what the occurrence accounts for afterwards.
		wantRecorded string
	}{
		{name: "a waiting job reads the files when it runs", known: "aaaa", seen: "aaaa bbbb", wantRecorded: "aaaa bbbb"},
		{name: "a job waiting to retry does too", state: domain.JobStateRetrying, known: "aaaa", seen: "bbbb", wantRecorded: "bbbb"},
		// The job records what it saw when it completes; until then the
		// occurrence must not claim a file the job may have missed.
		{name: "a leased job is left alone", state: domain.JobStateLeased, known: "aaaa", seen: "aaaa bbbb", wantRecorded: "aaaa"},
		{name: "a running job is left alone", state: domain.JobStateRunning, known: "aaaa", seen: "aaaa bbbb", wantRecorded: "aaaa"},
		{name: "a validating job is left alone", state: domain.JobStateValidating, known: "aaaa", seen: "aaaa bbbb", wantRecorded: "aaaa"},
		{name: "a publishing job is left alone", state: domain.JobStateReplacing, known: "aaaa", seen: "", wantRecorded: "aaaa"},
		{name: "a failed job is not run again for a file", state: domain.JobStateFailed, known: "aaaa", seen: "aaaa bbbb", wantRecorded: "aaaa bbbb"},
		{name: "a canceled job is not run again for a file", state: domain.JobStateCanceled, known: "", seen: "bbbb", wantRecorded: "bbbb"},
		{name: "a file that went away leaves nothing to do", state: domain.JobStateComplete, known: "aaaa bbbb", seen: "bbbb", wantRecorded: "bbbb"},
		{name: "every file gone leaves nothing to do", state: domain.JobStateSkipped, known: "aaaa", seen: "", wantRecorded: ""},
		{name: "a scan that did not look changes nothing", state: domain.JobStateComplete, known: "aaaa", seen: "aaaa bbbb", wantRecorded: "aaaa",
			entry: func(entry *ScanEntry) { entry.SubtitleFilesObserved = false }},
		// The file still counts as new once the scan may queue the video.
		{name: "a video the scan may not queue keeps what it accounts for", state: domain.JobStateComplete, known: "aaaa", seen: "aaaa bbbb", wantRecorded: "aaaa",
			entry: func(entry *ScanEntry) { entry.Enqueue = false }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newSubtitleFilesFixture(t)
			f.scan(filesEntry(tt.known))
			before := f.asset()
			if tt.state != "" {
				f.end(tt.state)
			}
			entry := filesEntry(tt.seen)
			if tt.entry != nil {
				tt.entry(&entry)
			}
			if result := f.scan(entry); result.EnqueuedJobs != 0 {
				t.Fatalf("EnqueuedJobs = %d, want 0", result.EnqueuedJobs)
			}
			after := f.asset()
			if after.ID != before.ID {
				t.Fatalf("occurrence %d replaced by %d, want it kept", before.ID, after.ID)
			}
			if after.SubtitleFiles != tt.wantRecorded {
				t.Fatalf("recorded subtitle files = %q, want %q", after.SubtitleFiles, tt.wantRecorded)
			}
			want := tt.state
			if want == "" {
				want = domain.JobStatePending
			}
			if state := f.jobState(after); state != want {
				t.Fatalf("job = %s, want it left %s", state, want)
			}
		})
	}
}

// A rule denied the video while its subtitle file arrived. Once the rule is
// gone, the file is still new.
func TestSubtitleFileOfADeniedVideoWaitsForTheRules(t *testing.T) {
	f := newSubtitleFilesFixture(t)
	f.scan(filesEntry(""))
	f.end(domain.JobStateComplete)
	denied := filesEntry("aaaa")
	denied.Enqueue = false
	if result := f.scan(denied); result.EnqueuedJobs != 0 {
		t.Fatalf("EnqueuedJobs while denied = %d, want 0", result.EnqueuedJobs)
	}
	if result := f.scan(filesEntry("aaaa")); result.EnqueuedJobs != 1 || f.asset().SubtitleFiles != "aaaa" {
		t.Fatalf("EnqueuedJobs once allowed = %d with %q recorded, want the video queued", result.EnqueuedJobs, f.asset().SubtitleFiles)
	}
}

// A job with a publish journal that is not committed has started to replace
// the file. Its occurrence must stay until the journal is resolved.
func TestScanLeavesAnUnresolvedPublishAloneForASubtitleFile(t *testing.T) {
	f := newSubtitleFilesFixture(t)
	f.scan(filesEntry(""))
	now := time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)
	job, _ := runJobToPublish(t, f.state, now)
	if _, err := f.state.db.ExecContext(f.ctx, `
INSERT INTO publish_operations (job_id, stage, operation_json, created_at, updated_at) VALUES (?, 'published', '{}', ?, ?)
`, int64(job.ID), encodeTime(now), encodeTime(now)); err != nil {
		t.Fatal(err)
	}
	before := f.asset()
	// Stale-lease recovery put the job back in the queue with its journal.
	if _, err := f.state.db.ExecContext(f.ctx, `UPDATE jobs SET state = 'retrying' WHERE id = ?`, int64(job.ID)); err != nil {
		t.Fatal(err)
	}
	if result := f.scan(filesEntry("aaaa")); result.EnqueuedJobs != 0 {
		t.Fatalf("EnqueuedJobs = %d, want 0", result.EnqueuedJobs)
	}
	if after := f.asset(); after.ID != before.ID || after.SubtitleFiles != "" {
		t.Fatalf("occurrence = %+v, want %d untouched", after, before.ID)
	}
}

func TestCompleteJobOccurrenceRecordsTheSubtitleFilesLeft(t *testing.T) {
	f := newSubtitleFilesFixture(t)
	f.scan(filesEntry("aaaa bbbb"))
	now := time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)
	job, attempt := runJobToPublish(t, f.state, now)
	left := "bbbb"
	if _, err := f.state.CompleteJobOccurrence(f.ctx, CompleteJobOccurrenceInput{JobID: job.ID, AttemptID: attempt.ID, SubtitleFiles: &left, CompletedAt: now}); err != nil {
		t.Fatal(err)
	}
	if got := f.asset(); got.SubtitleFiles != "bbbb" || got.Status != domain.MediaAssetProcessed {
		t.Fatalf("occurrence = %+v, want it processed and accounting for the file left", got)
	}
	// The next scan sees the file the job left and nothing new.
	if result := f.scan(filesEntry("bbbb")); result.EnqueuedJobs != 0 {
		t.Fatalf("EnqueuedJobs = %d, want 0", result.EnqueuedJobs)
	}
	// A file that arrived while the job ran is not among those it left.
	if result := f.scan(filesEntry("bbbb cccc")); result.EnqueuedJobs != 1 {
		t.Fatalf("EnqueuedJobs for a file the job missed = %d, want 1", result.EnqueuedJobs)
	}
}

func TestCompleteJobOccurrenceWithoutSubtitleFilesLeavesTheRecord(t *testing.T) {
	f := newSubtitleFilesFixture(t)
	f.scan(filesEntry("aaaa"))
	now := time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)
	job, attempt := runJobToPublish(t, f.state, now)
	if _, err := f.state.CompleteJobOccurrence(f.ctx, CompleteJobOccurrenceInput{JobID: job.ID, AttemptID: attempt.ID, CompletedAt: now}); err != nil {
		t.Fatal(err)
	}
	if got := f.asset().SubtitleFiles; got != "aaaa" {
		t.Fatalf("recorded subtitle files = %q, want them left as the scan recorded them", got)
	}
}

func TestMigrationToVersion12(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "anvil.db")
	state, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	mustCreateLibrary(t, state, "movies")
	applyScanForTest(t, ctx, state, "movies", scanTestEntry(1))
	for _, statement := range []string{
		`ALTER TABLE media_assets DROP COLUMN subtitle_files`,
		`UPDATE schema_migrations SET version = 11 WHERE version = 12`,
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
	if version, _, err := state.schemaVersion(ctx); err != nil || version != currentSchemaVersion {
		t.Fatalf("schema version = %d, %v; want %d", version, err, currentSchemaVersion)
	}
	source, err := state.GetMediaSourceByPath(ctx, "movies", "movie.mkv")
	if err != nil {
		t.Fatal(err)
	}
	// An occurrence from before accounts for no file, so the first scan of a
	// library that embeds them finds every one new.
	if asset := mustCurrentAsset(t, state, source.ID); asset.SubtitleFiles != "" {
		t.Fatalf("migrated occurrence accounts for %q, want nothing", asset.SubtitleFiles)
	}
	// The job waits, so the files are only noted.
	if result := applyScanForTest(t, ctx, state, "movies", filesEntry("aaaa")); result.EnqueuedJobs != 0 {
		t.Fatalf("EnqueuedJobs = %d, want 0", result.EnqueuedJobs)
	}
	if asset := mustCurrentAsset(t, state, source.ID); asset.SubtitleFiles != "aaaa" {
		t.Fatalf("recorded subtitle files = %q, want the scan's", asset.SubtitleFiles)
	}
}
