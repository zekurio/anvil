package webapi

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zekurio/anvil/pkg/control"
	"github.com/zekurio/anvil/pkg/domain"
)

// vanishingJobs runs something right before the first cancel reaches the job
// service, the way a library delete can remove a job between the handler's
// check and the cancel.
type vanishingJobs struct {
	Jobs
	before func()
}

func (j *vanishingJobs) CancelJobs(ctx context.Context, request control.JobCancelRequest) (control.JobCancelResponse, error) {
	if j.before != nil {
		j.before()
		j.before = nil
	}
	return j.Jobs.CancelJobs(ctx, request)
}

// scanOne scans a library and returns the one job it queued.
func (f *fixture) scanOne(library string) domain.JobID {
	f.t.Helper()
	if scan := want[ScanResult](f.t, f.send(http.MethodPost, f.libraryPath(library)+"/scan", nil), http.StatusOK); scan.EnqueuedJobs != 1 {
		f.t.Fatalf("scan of %s = %+v, want one job", library, scan)
	}
	jobs := want[JobList](f.t, f.get("/api/v1/jobs?library="+library), http.StatusOK)
	if len(jobs.Jobs) != 1 {
		f.t.Fatalf("jobs of %s = %+v", library, jobs)
	}
	return domain.JobID(jobs.Jobs[0].ID)
}

// A job deleted between the check and the cancel is reported, and the rest
// of the selection is still canceled.
func TestCancelOfAJobThatVanishesMeanwhile(t *testing.T) {
	f := newFixture(t, "", nil)
	f.writeMedia("film.mkv")
	f.mediaLibrary("movies", f.defaultFlow().ID)
	kept := f.scanOne("movies")
	other, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	episode := filepath.Join(other, "episode.mkv")
	if err := os.WriteFile(episode, make([]byte, 5000), 0o644); err != nil {
		t.Fatal(err)
	}
	settled := time.Now().Add(-time.Hour)
	if err := os.Chtimes(episode, settled, settled); err != nil {
		t.Fatal(err)
	}
	shows := want[Library](t, f.send(http.MethodPost, "/api/v1/libraries", LibraryWrite{Name: "shows", Path: other, FlowID: f.defaultFlow().ID}), http.StatusCreated)
	gone := f.scanOne("shows")

	f.server.Jobs = &vanishingJobs{Jobs: f.server.Jobs, before: func() {
		if _, err := f.state.DeleteLibrary(context.Background(), shows.ID, func() []domain.JobID { return nil }); err != nil {
			t.Error(err)
		}
	}}
	result := want[JobActionResult](t, f.send(http.MethodPost, "/api/v1/jobs/cancel", JobActionRequest{IDs: []int64{int64(kept), int64(gone)}}), http.StatusOK)
	if result.Matched != 2 || result.Changed != 1 || len(result.Skipped) != 1 ||
		result.Skipped[0].ID != int64(gone) || result.Skipped[0].Reason != SkipNotFound {
		t.Fatalf("cancel = %+v", result)
	}
	f.wantJobState(kept, domain.JobStateCanceled)
}

// Jobs waiting to retry can be selected by state, as they can be named.
func TestRetryByStateAcceptsRetryingJobs(t *testing.T) {
	f := newFixture(t, "", nil)
	f.queueDownload("inbox")
	staged := f.stageQueued()
	now := time.Now().UTC()
	if _, err := f.state.FinishAttempt(context.Background(), staged.job.Attempt.ID, domain.AttemptStateFailed, "encoder crashed", now); err != nil {
		t.Fatal(err)
	}
	if _, err := f.state.TransitionJob(context.Background(), staged.job.Job.ID, domain.JobStateRetrying, now, "encoder crashed"); err != nil {
		t.Fatal(err)
	}
	result := want[JobActionResult](t, f.send(http.MethodPost, "/api/v1/jobs/retry", JobActionRequest{States: []string{string(domain.JobStateRetrying)}}), http.StatusOK)
	if result.Matched != 1 || result.Changed != 1 {
		t.Fatalf("retry = %+v", result)
	}
	f.wantJobState(staged.job.Job.ID, domain.JobStatePending)
}
