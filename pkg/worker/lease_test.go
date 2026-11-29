package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zekurio/anvil/pkg/config"
	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/flow"
	"github.com/zekurio/anvil/pkg/marker"
	"github.com/zekurio/anvil/pkg/pipeline"
	replacepkg "github.com/zekurio/anvil/pkg/replace"
	"github.com/zekurio/anvil/pkg/scheduler"
	"github.com/zekurio/anvil/pkg/store"
)

// blockingBlock waits for the attempt's context to end and reports why.
type blockingBlock struct {
	started chan struct{}
	cause   chan error
}

func (blockingBlock) Name() string { return "encode" }

func (b blockingBlock) Run(ctx context.Context, _ *pipeline.JobContext) error {
	close(b.started)
	<-ctx.Done()
	b.cause <- context.Cause(ctx)
	return ctx.Err()
}

// startAttempt leases the queued job to worker and starts its attempt.
func (f *flowFixture) startAttempt(worker string) (domain.Job, domain.Attempt) {
	f.t.Helper()
	ctx := context.Background()
	now := time.Now()
	leased, err := f.state.LeaseNextJob(ctx, worker, now.Add(time.Hour), now)
	if err != nil || leased == nil {
		f.t.Fatalf("LeaseNextJob = %v, %v", leased, err)
	}
	attempt, err := f.state.StartAttempt(ctx, leased.ID, worker, nil, nil, nil, now)
	if err != nil {
		f.t.Fatal(err)
	}
	return *leased, attempt
}

func (f *flowFixture) job(id domain.JobID) domain.Job {
	f.t.Helper()
	job, err := f.state.GetJob(context.Background(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return job
}

// A worker whose heartbeat finds its lease gone stops at once, and leaves
// the job to whoever took it.
func TestLostLeaseStopsTheAttempt(t *testing.T) {
	ctx := context.Background()
	f := newFlowFixture(t)
	f.queue("film.mkv")
	now := time.Now()
	leased, err := f.state.LeaseNextJob(ctx, "w1", now.Add(time.Hour), now)
	if err != nil || leased == nil {
		t.Fatalf("LeaseNextJob = %v, %v", leased, err)
	}
	block := blockingBlock{started: make(chan struct{}), cause: make(chan error, 1)}
	runner := Runner{
		Store: f.state, ConfigProvider: func() config.Config { return f.cfg },
		VerifyFingerprint: func(string, domain.FileFingerprint) error { return nil },
		SampleInput:       func(string) (marker.Sample, error) { return f.sample, nil },
		TempDir:           t.TempDir(), HeartbeatInterval: 5 * time.Millisecond,
		Pipeline: pipeline.Runner{Blocks: []pipeline.Block{probeBlock{probe: domain.ProbeResult{Streams: []domain.MediaStream{{Type: "video", Codec: "h264"}}}}, block}},
	}
	done := make(chan error, 1)
	go func() { done <- runner.Run(ctx, scheduler.Assignment{Job: *leased, WorkerID: "w1"}) }()
	select {
	case <-block.started:
	case <-time.After(3 * time.Second):
		t.Fatal("the attempt never reached the blocking step")
	}
	if _, err := f.state.RecoverAllLeasedJobs(ctx, 3, time.Now()); err != nil {
		t.Fatal(err)
	}
	select {
	case cause := <-block.cause:
		if !errors.Is(cause, errLeaseLost) {
			t.Fatalf("attempt stopped with %v, want errLeaseLost", cause)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the attempt kept running after its lease was recovered")
	}
	if err := <-done; err != nil {
		t.Fatalf("Run = %v, want the taken job to end quietly", err)
	}
	if job := f.job(leased.ID); job.State != domain.JobStatePending || job.LastError != "daemon restarted; job returned to pending" {
		t.Fatalf("job = %s (%q), want recovery's outcome kept", job.State, job.LastError)
	}
}

// An attempt that ends after recovery released its lease records nothing:
// the job is another worker's now.
func TestLateFailureLeavesTheNewLeaseAlone(t *testing.T) {
	ctx := context.Background()
	f := newFlowFixture(t)
	f.queue("film.mkv")
	job, attempt := f.startAttempt("w1")
	if _, err := f.state.RecoverAllLeasedJobs(ctx, 3, time.Now()); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if leased, err := f.state.LeaseNextJob(ctx, "w2", now.Add(time.Hour), now); err != nil || leased == nil {
		t.Fatalf("LeaseNextJob = %v, %v", leased, err)
	}
	if err := f.runner().fail(ctx, job, attempt, f.cfg, errors.New("ffmpeg failed")); err != nil {
		t.Fatalf("fail after the lease was taken = %v, want nil", err)
	}
	if got := f.job(job.ID); got.State != domain.JobStateLeased || got.LeaseOwner != "w2" {
		t.Fatalf("job = %s owned by %q, want it left leased to w2", got.State, got.LeaseOwner)
	}
}

// A publish in flight never makes the job terminal: only its next attempt
// can finish the journal.
func TestFailureWithAPublishInFlightStaysRecoverable(t *testing.T) {
	ctx := context.Background()
	f := newFlowFixture(t)
	f.cfg.Daemon.MaxAttempts = 1
	f.queue("film.mkv")
	job, attempt := f.startAttempt("w1")
	now := time.Now().UTC()
	if err := f.state.CreatePublishOperation(ctx, replacepkg.PublishOperation{
		JobID: job.ID, Kind: "replacement", Mode: "replace", Stage: replacepkg.PublishStagePublished,
		ArtifactPath: "/media/movies/film.mkv.job-1.anvil-part", DestinationPath: "/media/movies/film.mkv",
		ArtifactIdentity: replacepkg.FileIdentity{SizeBytes: 10, Device: 1, Inode: 2}, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("recover publish operation: disk is gone")
	if err := f.runner().fail(ctx, job, attempt, f.cfg, cause); !errors.Is(err, cause) {
		t.Fatalf("fail = %v", err)
	}
	if got := f.job(job.ID); got.State != domain.JobStatePending {
		t.Fatalf("job with a publish in flight after its last attempt = %s, want pending", got.State)
	}

	// Its input gone, as a move in flight leaves it, changes nothing.
	job, attempt = f.startAttempt("w1")
	if err := f.runner().fail(ctx, job, attempt, f.cfg, ErrInputOccurrenceChanged); !errors.Is(err, ErrInputOccurrenceChanged) {
		t.Fatalf("fail = %v", err)
	}
	if got := f.job(job.ID); got.State != domain.JobStatePending {
		t.Fatalf("job with a publish in flight and a changed input = %s, want pending", got.State)
	}
}

// moveFlow is skipHEVC publishing by a move into folder.
func moveFlow(folder string) flow.Graph {
	moving := skipHEVC()
	moving.Nodes[5] = flow.Node{ID: "publish", Type: "output.move", Options: map[string]any{"destination": folder}}
	return moving
}

// writeMovePart leaves a part file where an attempt of job that moved into
// folder staged.
func writeMovePart(t *testing.T, folder string, job domain.JobID) string {
	t.Helper()
	move := domain.PublishPolicy{Mode: domain.PublishMove, Destination: folder, PreserveStructure: true}
	part := replacepkg.ArtifactPath(move, filepath.Join(folder, "film.mkv"), replacepkg.PartJobLabel(job))
	if err := os.MkdirAll(filepath.Dir(part), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(part, []byte("partial encode"), 0o600); err != nil {
		t.Fatal(err)
	}
	return part
}

// A flow edited between attempts moves the destination. The part file an
// earlier attempt left at the old one is reclaimed when a later attempt
// fails, or when its input turns out to be anvil's own.
func TestEndedAttemptsReclaimThePartsOfEarlierAttempts(t *testing.T) {
	for _, end := range []string{"failed", "processed"} {
		t.Run(end, func(t *testing.T) {
			ctx := context.Background()
			f := newFlowFixture(t)
			folder := t.TempDir()
			if _, err := f.state.UpdateFlow(ctx, f.flowID, store.FlowInput{Name: "Skip HEVC", Graph: moveFlow(folder)}, 1, time.Now()); err != nil {
				t.Fatal(err)
			}
			f.failAfterFlow = errors.New("encoder crashed")
			job, _, err := f.run("film.mkv", "h264")
			if err == nil || job.State != domain.JobStatePending {
				t.Fatalf("first attempt: %s, %v", job.State, err)
			}
			part := writeMovePart(t, folder, job.ID)
			if _, err := f.state.UpdateFlow(ctx, f.flowID, store.FlowInput{Name: "Skip HEVC", Graph: skipHEVC()}, 2, time.Now()); err != nil {
				t.Fatal(err)
			}
			if end == "processed" {
				f.failAfterFlow = nil
				f.processed = true
			}
			if _, _, err := f.attempt("h264"); end == "failed" && err == nil {
				t.Fatal("second attempt did not fail")
			}
			if _, err := os.Stat(part); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the part of the earlier attempt is still there: %v", err)
			}
		})
	}
}

// metadataBlock notes the job's metadata as the steps behind the flow see it.
type metadataBlock struct {
	metadata *domain.JobMetadata
}

func (metadataBlock) Name() string { return "after-flow" }

func (b metadataBlock) Run(_ context.Context, job *pipeline.JobContext) error {
	*b.metadata = job.Metadata
	return nil
}

type failingResolver struct{}

func (failingResolver) ResolveJobMetadata(context.Context, domain.Library, domain.MediaSource, domain.MediaAsset, string) (domain.JobMetadata, error) {
	return domain.JobMetadata{OriginalLanguage: "jpn"}, errors.New("arr is unreachable")
}

// A failed Arr lookup leaves no original language, and says why, but does
// not turn off every kind of stream cleanup: that is each selector's call.
func TestFailedMetadataLookupDoesNotDisableAllCleanup(t *testing.T) {
	f := newFlowFixture(t)
	f.queue("film.mkv")
	var seen domain.JobMetadata
	if _, _, err := f.attempt("h264", func(r *Runner) {
		r.MetadataResolver = failingResolver{}
		r.Pipeline.Blocks[2] = metadataBlock{metadata: &seen}
	}); err != nil {
		t.Fatal(err)
	}
	if seen.StreamCleanupDisabled || seen.OriginalLanguage != "" || !strings.Contains(seen.StreamCleanupDisabledReason, "arr is unreachable") {
		t.Fatalf("metadata = %+v", seen)
	}
}

func TestOutputSizeOfAFileTheImporterTookAlready(t *testing.T) {
	ctx := context.Background()
	f := newFlowFixture(t)
	f.queue("film.mkv")
	job, _ := f.startAttempt("w1")
	runner := f.runner()
	gone := filepath.Join(t.TempDir(), "taken.mkv")
	jobContext := &pipeline.JobContext{Job: job, FinalPath: gone, Validation: &domain.ValidationResult{OutputSizeBytes: 1234}}
	if got := runner.jobOutputSize(ctx, jobContext); got != 1234 {
		t.Errorf("size from the validation = %d, want 1234", got)
	}
	now := time.Now().UTC()
	if err := f.state.CreatePublishOperation(ctx, replacepkg.PublishOperation{
		JobID: job.ID, Kind: "handoff", Mode: "move", Stage: replacepkg.PublishStageCommitted,
		ArtifactPath: gone + ".anvil-part", DestinationPath: gone,
		ArtifactIdentity: replacepkg.FileIdentity{SizeBytes: 5678, Device: 1, Inode: 2}, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	jobContext.Validation = nil
	if got := runner.jobOutputSize(ctx, jobContext); got != 5678 {
		t.Errorf("size from the journal = %d, want 5678", got)
	}
}
