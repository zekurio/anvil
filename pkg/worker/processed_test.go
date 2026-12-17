package worker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/flow"
	"github.com/zekurio/anvil/pkg/marker"
	"github.com/zekurio/anvil/pkg/pipeline"
	replacepkg "github.com/zekurio/anvil/pkg/replace"
	"github.com/zekurio/anvil/pkg/sidecar"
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

// embedFiles encodes every file and embeds the subtitle files beside it.
func embedFiles() flow.Graph {
	return flow.Graph{
		Nodes: []flow.Node{
			{ID: "in", Type: "input"},
			{ID: "encode", Type: "video.encode", Options: map[string]any{"quality_mode": "fixed", "crf": 30, "preset": "10"}},
			{ID: "files", Type: "subtitles.embed_files"},
			{ID: "publish", Type: "output.replace"},
		},
		Edges: []flow.Edge{{From: "in", To: "encode"}, {From: "encode", To: "files"}, {From: "files", To: "publish"}},
	}
}

// subtitleStep stands in for the subtitle-cleanup step: it reports the files
// it was given as seen, or that nothing is left to do to a processed input.
type subtitleStep struct {
	seen []domain.SubtitleFile
	done bool
}

func (subtitleStep) Name() string { return "subtitle-cleanup" }

func (s subtitleStep) Run(_ context.Context, job *pipeline.JobContext) error {
	if s.done && job.ProcessedInput != "" {
		return pipeline.ErrProcessedInput
	}
	job.Subtitles = &domain.SubtitleSelection{SeenFiles: s.seen}
	return nil
}

func (f *flowFixture) useFlow(graph flow.Graph) {
	f.t.Helper()
	if _, err := f.state.UpdateFlow(context.Background(), f.flowID, store.FlowInput{Name: "Skip HEVC", Graph: graph}, 1, time.Now()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *flowFixture) withStep(step pipeline.Block) func(*Runner) {
	return func(runner *Runner) {
		blocks := runner.Pipeline.Blocks
		runner.Pipeline.Blocks = append(append([]pipeline.Block{}, blocks[:2]...), step, blocks[2])
	}
}

// A file anvil produced is not encoded again, but a flow that embeds
// subtitle files still gets to add the ones beside it.
func TestProcessedInputTakesSubtitleFiles(t *testing.T) {
	f := newFlowFixture(t)
	f.useFlow(embedFiles())
	f.processed = true
	f.queue("film.mkv")
	job, attempt, err := f.attempt("av1", f.withStep(subtitleStep{}))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if job.State != domain.JobStateComplete || f.reached != 1 {
		t.Fatalf("job = %s (%s), reached %d; want it completed", job.State, job.LastError, f.reached)
	}
	profile := f.profiles[0]
	if !profile.Video.SkipEncode || !profile.Subtitles.Files.Embed {
		t.Fatalf("profile = %+v, want a remux that embeds the subtitle files", profile)
	}
	resolution, _ := f.resolution(attempt)
	if len(resolution.Plan) == 0 || !strings.HasPrefix(resolution.Plan[0], "File: already processed by anvil") {
		t.Fatalf("plan = %v, want that of a processed file", resolution.Plan)
	}
}

func TestProcessedInputWithoutSubtitleFilesIsSkipped(t *testing.T) {
	f := newFlowFixture(t)
	f.useFlow(embedFiles())
	f.processed = true
	f.queue("film.mkv")
	job, attempt, err := f.attempt("av1", f.withStep(subtitleStep{done: true}))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := "already processed: the file carries anvil's processed marker"; job.State != domain.JobStateSkipped || job.LastError != want || attempt.State != domain.AttemptStateSucceeded {
		t.Fatalf("job = %s (%q), attempt %s; want skipped with %q", job.State, job.LastError, attempt.State, want)
	}
	if f.reached != 0 {
		t.Fatal("a step behind the subtitle step ran for a file with nothing left to do")
	}
	// The same step lets a fresh file through.
	f.processed = false
	if job, _, err := f.run("other.mkv", "h264", f.withStep(subtitleStep{done: true})); err != nil || job.State != domain.JobStateComplete {
		t.Fatalf("fresh file = %s (%s), %v; want it completed", job.State, job.LastError, err)
	}
}

// The occurrence accounts for the subtitle files the job saw and left, so a
// scan can tell a file that arrived later from one the job already judged.
func TestCompletedJobAccountsForTheSubtitleFilesItLeft(t *testing.T) {
	dir := t.TempDir()
	left := filepath.Join(dir, "film.fr.srt")
	if err := os.WriteFile(left, []byte("fr"), 0o644); err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1_700_000_000, 0).UTC()
	seen := []domain.SubtitleFile{
		{Path: left, Name: "film.fr.srt", SizeBytes: 2, ModTime: at},
		// Embedded and deleted by the publish.
		{Path: filepath.Join(dir, "film.en.srt"), Name: "film.en.srt", SizeBytes: 2, ModTime: at},
	}
	asset := func(f *flowFixture, path string) domain.MediaAsset {
		t.Helper()
		ctx := context.Background()
		source, err := f.state.GetMediaSourceByPath(ctx, "movies", path)
		if err != nil {
			t.Fatal(err)
		}
		found, err := f.state.GetMediaAssetByPath(ctx, source.ID, path)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}

	f := newFlowFixture(t)
	f.useFlow(embedFiles())
	f.queue("film.mkv")
	if job, _, err := f.attempt("h264", f.withStep(subtitleStep{seen: seen})); err != nil || job.State != domain.JobStateComplete {
		t.Fatalf("job = %s (%s), %v", job.State, job.LastError, err)
	}
	want := sidecar.Digest([]sidecar.Entry{{Name: "film.fr.srt", SizeBytes: 2, ModTime: at}})
	if got := asset(f, "film.mkv").SubtitleFiles; got != want {
		t.Fatalf("recorded subtitle files = %q, want %q", got, want)
	}

	// A flow that embeds no files records nothing, whatever a step reports.
	plain := newFlowFixture(t)
	plain.queue("film.mkv")
	if job, _, err := plain.attempt("h264", plain.withStep(subtitleStep{seen: seen})); err != nil || job.State != domain.JobStateComplete {
		t.Fatalf("job = %s (%s), %v", job.State, job.LastError, err)
	}
	if got := asset(plain, "film.mkv").SubtitleFiles; got != "" {
		t.Fatalf("recorded subtitle files = %q under a flow that embeds none", got)
	}
}
