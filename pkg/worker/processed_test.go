package worker

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/marker"
	"github.com/zekurio/anvil/pkg/pipeline"
	replacepkg "github.com/zekurio/anvil/pkg/replace"
	"github.com/zekurio/anvil/pkg/store"
)

func TestProcessedInput(t *testing.T) {
	job := &pipeline.JobContext{Probe: &domain.ProbeResult{Streams: []domain.MediaStream{{
		Type: "video",
		Tags: map[string]string{marker.TagProcessed: "true"},
	}}}}
	if !processedInput(job) {
		t.Fatal("processedInput = false, want true")
	}
	job.Probe.Streams[0].Tags[marker.TagProcessed] = "yes"
	if processedInput(job) {
		t.Fatal("processedInput accepted a non-canonical marker value")
	}
}

// queuedJob is the job a scan queued for path.
func (f *flowFixture) queuedJob(path string) domain.Job {
	f.t.Helper()
	ctx := context.Background()
	source, err := f.state.GetMediaSourceByPath(ctx, "movies", path)
	if err != nil {
		f.t.Fatal(err)
	}
	asset, err := f.state.GetMediaAssetByPath(ctx, source.ID, path)
	if err != nil {
		f.t.Fatal(err)
	}
	job, err := f.state.GetJobForTarget(ctx, source.ID, asset.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	return job
}

func TestMarkedInputIsSkipped(t *testing.T) {
	f := newFlowFixture(t)
	f.processed = true
	job, attempt, err := f.run("film.mkv", "h264")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if job.State != domain.JobStateSkipped || attempt.State != domain.AttemptStateSucceeded {
		t.Fatalf("job %s (%s), attempt %s", job.State, job.LastError, attempt.State)
	}
	if want := "already processed: the file carries anvil's processed marker"; job.LastError != want {
		t.Fatalf("skip reason = %q, want %q", job.LastError, want)
	}
	if f.reached != 0 {
		t.Fatal("a step behind the flow ran for a file anvil produced")
	}
}

// A file a job published is recognized by its content wherever it turns up,
// also after its tag is gone: here a rename into the same library.
func TestPublishedInputIsSkippedNamingItsJob(t *testing.T) {
	f := newFlowFixture(t)
	ctx := context.Background()
	f.queue("film.mkv")
	first := f.queuedJob("film.mkv")
	now := time.Now().UTC()
	// The store journals a publish only for a job a worker holds. The lease
	// is given back once the journal stands, as a crashed attempt would leave
	// it to recovery.
	if _, err := f.state.LeaseNextJob(ctx, "w0", now.Add(time.Hour), now); err != nil {
		t.Fatal(err)
	}
	if err := f.state.CreatePublishOperation(ctx, replacepkg.PublishOperation{
		JobID: first.ID, Kind: "replacement", Mode: "replace", Stage: replacepkg.PublishStageCommitted,
		ArtifactPath: "/media/movies/film.mkv.job-1.anvil-part", DestinationPath: "/media/movies/film.mkv",
		ArtifactIdentity: replacepkg.FileIdentity{SizeBytes: f.sample.SizeBytes, Device: 1, Inode: 2},
		ContentSample:    "encoded", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.state.ReleaseLeasedJob(ctx, first.ID, "w0", now); err != nil {
		t.Fatal(err)
	}
	if job, _, err := f.attempt("h264"); err != nil || job.State != domain.JobStateComplete {
		t.Fatalf("first job = %s (%s), %v", job.State, job.LastError, err)
	}

	f.sample = marker.Sample{SizeBytes: f.sample.SizeBytes, Hash: "encoded"}
	job, _, err := f.run("Film (2020) - [EAC3 5.1].mkv", "av1")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := fmt.Sprintf("already processed: anvil published this file as job %d", first.ID); job.State != domain.JobStateSkipped || job.LastError != want {
		t.Fatalf("renamed file = %s (%q), want skipped with %q", job.State, job.LastError, want)
	}
	if f.reached != 1 {
		t.Fatalf("steps behind the flow ran %d times, want only for the first file", f.reached)
	}
}

// An operator who requeues a file anvil produced gets it processed again.
func TestForcedJobRunsOnProcessedInput(t *testing.T) {
	f := newFlowFixture(t)
	f.processed = true
	if job, _, err := f.run("film.mkv", "h264"); err != nil || job.State != domain.JobStateSkipped {
		t.Fatalf("scanned job = %s, %v; want it skipped", job.State, err)
	}
	ctx := context.Background()
	if _, err := f.state.ForceOccurrence(ctx, store.ForceOccurrenceInput{
		LibraryName: "movies", LibraryCreatedAt: f.cfg.Libraries["movies"].CreatedAt,
		SourceKind: domain.SourceKindFile, SourceRelativePath: "film.mkv", AssetRelativePath: "film.mkv",
		SourceFingerprint: domain.FileFingerprint{SizeBytes: 10}, AssetFingerprint: domain.FileFingerprint{SizeBytes: 10},
	}); err != nil {
		t.Fatal(err)
	}
	job, _, err := f.attempt("h264")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !job.Forced || job.State != domain.JobStateComplete || f.reached != 1 {
		t.Fatalf("forced job = %+v, reached %d; want it run to completion", job, f.reached)
	}
}
