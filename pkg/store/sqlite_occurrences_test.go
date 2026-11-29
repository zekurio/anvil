package store

import (
	"context"
	"testing"
	"time"

	"github.com/zekurio/anvil/pkg/domain"
)

func TestApplyLibraryScanQueuesChangedFilesAtKnownPaths(t *testing.T) {
	ctx := context.Background()
	state := openTestStore(t)
	mustCreateLibrary(t, state, "movies")

	if result := applyScanForTest(t, ctx, state, "movies", scanTestEntry(1)); result.EnqueuedJobs != 1 {
		t.Fatalf("first EnqueuedJobs = %d, want 1", result.EnqueuedJobs)
	}
	// The same file again is nothing new.
	if result := applyScanForTest(t, ctx, state, "movies", scanTestEntry(1)); result.EnqueuedJobs != 0 {
		t.Fatalf("unchanged EnqueuedJobs = %d, want 0", result.EnqueuedJobs)
	}
	// A different file under the same name, as a download that replaced an
	// episode, is queued: the worker decides whether anvil produced it.
	if result := applyScanForTest(t, ctx, state, "movies", scanTestEntry(2)); result.EnqueuedJobs != 1 {
		t.Fatalf("changed EnqueuedJobs = %d, want 1", result.EnqueuedJobs)
	}
	source, err := state.GetMediaSourceByPath(ctx, "movies", "movie.mkv")
	if err != nil {
		t.Fatal(err)
	}
	if source.Status != domain.MediaSourceActive || source.Generation != 2 {
		t.Fatalf("source = %+v, want the active second generation", source)
	}
	job, err := state.GetJobForTarget(ctx, source.ID, mustCurrentAsset(t, state, source.ID).ID)
	if err != nil {
		t.Fatal(err)
	}
	if job.Forced {
		t.Fatal("a job a scan queued is forced")
	}
}

// Before version 10 a scan recorded a changed file at a known path as
// processed and gave it no job. Such a record is queued once; a processed
// record that has its job is not.
func TestApplyLibraryScanQueuesRecordsLeftWithoutJob(t *testing.T) {
	ctx := context.Background()
	state := openTestStore(t)
	mustCreateLibrary(t, state, "movies")
	applyScanForTest(t, ctx, state, "movies", scanTestEntry(1))
	source, err := state.GetMediaSourceByPath(ctx, "movies", "movie.mkv")
	if err != nil {
		t.Fatal(err)
	}
	asset := mustCurrentAsset(t, state, source.ID)

	// A completed job leaves its record processed, with the job.
	for _, statement := range []string{
		`UPDATE jobs SET state = 'complete'`,
		`UPDATE media_assets SET status = 'processed'`,
		`UPDATE media_sources SET status = 'processed'`,
	} {
		if _, err := state.db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if result := applyScanForTest(t, ctx, state, "movies", scanTestEntry(1)); result.EnqueuedJobs != 0 {
		t.Fatalf("EnqueuedJobs for a completed file = %d, want 0", result.EnqueuedJobs)
	}

	if _, err := state.db.ExecContext(ctx, `DELETE FROM jobs`); err != nil {
		t.Fatal(err)
	}
	if result := applyScanForTest(t, ctx, state, "movies", scanTestEntry(1)); result.EnqueuedJobs != 1 {
		t.Fatalf("EnqueuedJobs for a record without a job = %d, want 1", result.EnqueuedJobs)
	}
	if got := mustCurrentAsset(t, state, source.ID); got.ID != asset.ID || got.Status != domain.MediaAssetActive {
		t.Fatalf("asset = %+v, want record %d active again", got, asset.ID)
	}
	if got, err := state.GetMediaSourceByPath(ctx, "movies", "movie.mkv"); err != nil || got.Status != domain.MediaSourceActive {
		t.Fatalf("source = %+v, %v; want it active again", got, err)
	}
	if result := applyScanForTest(t, ctx, state, "movies", scanTestEntry(1)); result.EnqueuedJobs != 0 {
		t.Fatalf("second EnqueuedJobs = %d, want the record queued only once", result.EnqueuedJobs)
	}
}

func TestForceOccurrenceQueuesForcedJob(t *testing.T) {
	ctx := context.Background()
	state := openTestStore(t)
	mustCreateLibrary(t, state, "movies")
	applyScanForTest(t, ctx, state, "movies", scanTestEntry(1))
	if _, err := state.db.ExecContext(ctx, `UPDATE jobs SET state = 'skipped'`); err != nil {
		t.Fatal(err)
	}
	forced, err := state.ForceOccurrence(ctx, ForceOccurrenceInput{
		LibraryName: "movies", LibraryCreatedAt: storedLibrary(t, state, "movies").CreatedAt,
		SourceKind: domain.SourceKindFile, SourceRelativePath: "movie.mkv", AssetRelativePath: "movie.mkv",
		SourceFingerprint: domain.FileFingerprint{SizeBytes: 1}, AssetFingerprint: domain.FileFingerprint{SizeBytes: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	job, err := state.GetJob(ctx, forced.Job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !job.Forced || !forced.Job.Forced {
		t.Fatalf("requeued job = %+v, want it forced", job)
	}
}

func mustCurrentAsset(t *testing.T, state *SQLiteStore, sourceID domain.MediaSourceID) domain.MediaAsset {
	t.Helper()
	asset, err := state.GetMediaAssetByPath(context.Background(), sourceID, "movie.mkv")
	if err != nil {
		t.Fatal(err)
	}
	return asset
}

func scanTestEntry(size int64) ScanEntry {
	return ScanEntry{
		SourceKind: domain.SourceKindFile, SourceRelativePath: "movie.mkv",
		SourceFingerprint: domain.FileFingerprint{SizeBytes: size},
		AssetRelativePath: "movie.mkv", AssetRole: domain.MediaAssetRolePrimaryVideo,
		AssetFingerprint: domain.FileFingerprint{SizeBytes: size}, Persist: true, Enqueue: true,
	}
}

func applyScanForTest(t *testing.T, ctx context.Context, state *SQLiteStore, library domain.LibraryName, entry ScanEntry) ApplyScanResult {
	t.Helper()
	token, err := state.BeginLibraryScan(ctx, storedLibrary(t, state, string(library)))
	if err != nil {
		t.Fatalf("BeginLibraryScan: %v", err)
	}
	result, err := state.ApplyLibraryScan(ctx, token, ApplyScanInput{
		LibraryName: library, Entries: []ScanEntry{entry}, CompletedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("ApplyLibraryScan: %v", err)
	}
	return result
}
