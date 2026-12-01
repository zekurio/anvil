package store

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/zekurio/anvil/pkg/domain"
)

// historyJob is how one seeded job ended.
type historyJob struct {
	path          string
	state         domain.JobState
	result        domain.VideoResult
	codec         string
	width, height int
	// succeeded is false for a job whose only attempt failed.
	succeeded bool
	// noArtifact leaves the succeeded attempt without a crf-selection event.
	noArtifact bool
}

// seedEncodeHistory scans the jobs into library, then completes each as
// described, the first oldest. Each job's succeeded attempt records the
// profile "profile:<path>" and, after an older one, the payload
// "selection:<path>"; a failed attempt before it records "stale:<path>".
func seedEncodeHistory(t *testing.T, state *SQLiteStore, library domain.LibraryName, jobs []historyJob) map[string]domain.JobID {
	t.Helper()
	ctx := context.Background()
	token, err := state.BeginLibraryScan(ctx, storedLibrary(t, state, string(library)))
	if err != nil {
		t.Fatal(err)
	}
	var entries []ScanEntry
	for _, job := range jobs {
		entry := scanTestEntry(100)
		entry.SourceRelativePath, entry.AssetRelativePath = job.path, job.path
		entries = append(entries, entry)
	}
	if _, err := state.ApplyLibraryScan(ctx, token, ApplyScanInput{LibraryName: library, Entries: entries, CompletedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	summaries, err := state.ListJobs(ctx, JobListFilter{LibraryName: library})
	if err != nil {
		t.Fatal(err)
	}
	ids := make(map[string]domain.JobID, len(summaries))
	for _, summary := range summaries {
		ids[summary.SourcePath] = summary.Job.ID
	}
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for i, job := range jobs {
		id := ids[job.path]
		at := encodeTime(base.Add(time.Duration(i) * time.Hour))
		exec := func(query string, args ...any) int64 {
			t.Helper()
			result, err := state.db.ExecContext(ctx, query, args...)
			if err != nil {
				t.Fatal(err)
			}
			last, err := result.LastInsertId()
			if err != nil {
				t.Fatal(err)
			}
			return last
		}
		exec(`UPDATE jobs SET state = ?, video_result = ?, probe_video_codec = ?, probe_width = ?, probe_height = ?, updated_at = ? WHERE id = ?`,
			string(job.state), string(job.result), job.codec, job.width, job.height, at, int64(id))
		failed := exec(`INSERT INTO attempts (job_id, number, worker_id, state, resolved_profile_json, started_at) VALUES (?, 1, 'w', 'failed', ?, ?)`,
			int64(id), []byte("stale:"+job.path), at)
		exec(`INSERT INTO attempt_events (attempt_id, type, name, payload, created_at) VALUES (?, 'artifact', 'crf-selection', ?, ?)`, failed, []byte("stale:"+job.path), at)
		if !job.succeeded {
			continue
		}
		attempt := exec(`INSERT INTO attempts (job_id, number, worker_id, state, resolved_profile_json, started_at) VALUES (?, 2, 'w', 'succeeded', ?, ?)`,
			int64(id), []byte("profile:"+job.path), at)
		exec(`INSERT INTO attempt_events (attempt_id, type, name, payload, created_at) VALUES (?, 'artifact', 'process-output', ?, ?)`, attempt, []byte("other"), at)
		if job.noArtifact {
			continue
		}
		exec(`INSERT INTO attempt_events (attempt_id, type, name, payload, created_at) VALUES (?, 'artifact', 'crf-selection', ?, ?)`, attempt, []byte("older:"+job.path), at)
		exec(`INSERT INTO attempt_events (attempt_id, type, name, payload, created_at) VALUES (?, 'artifact', 'crf-selection', ?, ?)`, attempt, []byte("selection:"+job.path), at)
	}
	return ids
}

func TestRecentEncodes(t *testing.T) {
	ctx := context.Background()
	state := openTestStore(t)
	mustCreateLibrary(t, state, "tv")
	mustCreateLibrary(t, state, "movies")
	encoded := func(path string) historyJob {
		return historyJob{path: path, state: domain.JobStateComplete, result: domain.VideoResultEncoded, codec: "hevc", width: 1920, height: 1080, succeeded: true}
	}
	with := func(job historyJob, change func(*historyJob)) historyJob {
		change(&job)
		return job
	}
	ids := seedEncodeHistory(t, state, "tv", []historyJob{
		encoded("Show/Season 1/e01.mkv"),
		with(encoded("Show/Season 1/e02.mkv"), func(j *historyJob) { j.codec = "h264" }),
		with(encoded("Show/Season 1/e03.mkv"), func(j *historyJob) { j.width = 1280 }),
		with(encoded("Show/Season 1/e04.mkv"), func(j *historyJob) { j.height = 800 }),
		with(encoded("Show/Season 1/e05.mkv"), func(j *historyJob) { j.result = domain.VideoResultCopiedNoFit }),
		with(encoded("Show/Season 1/e06.mkv"), func(j *historyJob) { j.state = domain.JobStateFailed }),
		with(encoded("Show/Season 1/e07.mkv"), func(j *historyJob) { j.succeeded = false }),
		with(encoded("Show/Season 2/e01.mkv"), func(j *historyJob) { j.noArtifact = true }),
		encoded("Show/Season 2/e02.mkv"),
	})
	seedEncodeHistory(t, state, "movies", []historyJob{encoded("Movie/movie.mkv")})

	query := domain.EncodeHistoryQuery{Library: "tv", VideoCodec: "hevc", Width: 1920, Height: 1080, Artifact: "crf-selection", Limit: 50}
	entries, err := state.RecentEncodes(ctx, query)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, entry := range entries {
		got = append(got, fmt.Sprintf("%d %s %s %s", entry.JobID, filepath.ToSlash(entry.RelativePath), entry.ResolvedProfile, entry.ArtifactPayload))
	}
	want := []string{
		fmt.Sprintf("%d Show/Season 2/e02.mkv profile:Show/Season 2/e02.mkv selection:Show/Season 2/e02.mkv", ids["Show/Season 2/e02.mkv"]),
		fmt.Sprintf("%d Show/Season 2/e01.mkv profile:Show/Season 2/e01.mkv ", ids["Show/Season 2/e01.mkv"]),
		fmt.Sprintf("%d Show/Season 1/e01.mkv profile:Show/Season 1/e01.mkv selection:Show/Season 1/e01.mkv", ids["Show/Season 1/e01.mkv"]),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("entries =\n%q\nwant\n%q", got, want)
	}

	query.Limit = 1
	if entries, err := state.RecentEncodes(ctx, query); err != nil || len(entries) != 1 || entries[0].JobID != ids["Show/Season 2/e02.mkv"] {
		t.Fatalf("limited entries = %+v, %v", entries, err)
	}
	query.Limit = 0
	if entries, err := state.RecentEncodes(ctx, query); err != nil || len(entries) != 0 {
		t.Fatalf("unlimited entries = %+v, %v", entries, err)
	}
}
