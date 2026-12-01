package search

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/pipeline"
)

type historyFunc func(context.Context, domain.EncodeHistoryQuery) ([]domain.EncodeHistoryEntry, error)

func (f historyFunc) RecentEncodes(ctx context.Context, query domain.EncodeHistoryQuery) ([]domain.EncodeHistoryEntry, error) {
	return f(ctx, query)
}

func hintVideo() domain.VideoProfile {
	return domain.VideoProfile{Codec: "av1", Preset: "6", BitDepth: 10, CRFMin: 18, CRFMax: 40, Metric: domain.QualityMetricVMAF, Target: 95, FFmpegArgs: []string{"-svtav1-params", "tune=0"}}
}

func hintJob() *pipeline.JobContext {
	return &pipeline.JobContext{
		Job:        domain.Job{ID: 9, LibraryName: "tv"},
		Source:     domain.MediaSource{Kind: domain.SourceKindFile, RelativePath: "Show/Season 1/e03.mkv"},
		InputPath:  "/media/tv/Show/Season 1/e03.mkv",
		OutputPath: "/media/tv/Show/Season 1/e03.job-9.anvil-part",
		Profile:    domain.Profile{Container: "mkv", Video: hintVideo()},
		Probe:      &domain.ProbeResult{DurationSeconds: 1400, Streams: []domain.MediaStream{{Index: 0, Type: "video", Codec: "hevc", Width: 1920, Height: 1080}}},
	}
}

// encodeEntry is a past search of path that selected crf with video.
func encodeEntry(t *testing.T, path string, crf int, video domain.VideoProfile, change func(*selectionPayload)) domain.EncodeHistoryEntry {
	t.Helper()
	payload := selectionPayload{Mode: domain.VideoQualitySearch, CRF: crf, Metric: video.Metric, Score: 95.2, Trials: 4}
	if change != nil {
		change(&payload)
	}
	profile, err := json.Marshal(domain.Profile{Container: "mkv", Video: video})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return domain.EncodeHistoryEntry{RelativePath: filepath.FromSlash(path), ResolvedProfile: profile, ArtifactPayload: data}
}

func TestLookupHint(t *testing.T) {
	video := hintVideo()
	with := func(change func(*domain.VideoProfile)) domain.VideoProfile {
		v := hintVideo()
		v.FFmpegArgs = append([]string(nil), v.FFmpegArgs...)
		change(&v)
		return v
	}
	tests := []struct {
		name    string
		entries func(*testing.T) []domain.EncodeHistoryEntry
		wantCRF int
		want    string
	}{
		{
			name: "same folder first",
			entries: func(t *testing.T) []domain.EncodeHistoryEntry {
				return []domain.EncodeHistoryEntry{
					encodeEntry(t, "Show/Season 2/e01.mkv", 20, video, nil),
					encodeEntry(t, "Show/Season 1/e02.mkv", 31, video, nil),
					encodeEntry(t, "Show/Season 1/e01.mkv", 29, video, nil),
					encodeEntry(t, "Movie/movie.mkv", 22, video, nil),
					encodeEntry(t, "Show/Season 1/e00.mkv", 30, video, nil),
				}
			},
			wantCRF: 30,
			want:    "hint crf 30 from 3 recent encodes in the same folder",
		},
		{
			name: "library when the folder has none, five most recent, lower median",
			entries: func(t *testing.T) []domain.EncodeHistoryEntry {
				return []domain.EncodeHistoryEntry{
					encodeEntry(t, "A/a.mkv", 24, video, nil),
					encodeEntry(t, "B/b.mkv", 22, video, nil),
					encodeEntry(t, "C/c.mkv", 28, video, nil),
					encodeEntry(t, "D/d.mkv", 26, video, nil),
					encodeEntry(t, "E/e.mkv", 21, video, nil),
					encodeEntry(t, "F/f.mkv", 40, video, nil),
				}
			},
			wantCRF: 24,
			want:    "hint crf 24 from 5 recent encodes in the library",
		},
		{
			name: "even count takes the lower median",
			entries: func(t *testing.T) []domain.EncodeHistoryEntry {
				return []domain.EncodeHistoryEntry{encodeEntry(t, "A/a.mkv", 24, video, nil), encodeEntry(t, "B/b.mkv", 27, video, nil)}
			},
			wantCRF: 24,
			want:    "hint crf 24 from 2 recent encodes in the library",
		},
		{
			name: "only searches with the same settings count",
			entries: func(t *testing.T) []domain.EncodeHistoryEntry {
				return []domain.EncodeHistoryEntry{
					encodeEntry(t, "Show/Season 1/e1.mkv", 10, with(func(v *domain.VideoProfile) { v.Preset = "4" }), nil),
					encodeEntry(t, "Show/Season 1/e2.mkv", 11, with(func(v *domain.VideoProfile) { v.Target = 96 }), nil),
					encodeEntry(t, "Show/Season 1/e3.mkv", 12, with(func(v *domain.VideoProfile) { v.Metric = domain.QualityMetricXPSNR }), nil),
					encodeEntry(t, "Show/Season 1/e4.mkv", 13, with(func(v *domain.VideoProfile) { v.BitDepth = 8 }), nil),
					encodeEntry(t, "Show/Season 1/e5.mkv", 14, with(func(v *domain.VideoProfile) { v.Codec = "hevc" }), nil),
					encodeEntry(t, "Show/Season 1/e6.mkv", 15, with(func(v *domain.VideoProfile) { v.FFmpegArgs = nil }), nil),
					encodeEntry(t, "Show/Season 1/e7.mkv", 16, with(func(v *domain.VideoProfile) { v.QualityMode = domain.VideoQualityFixed }), nil),
					encodeEntry(t, "Show/Season 1/e8.mkv", 17, video, func(p *selectionPayload) { p.Mode = domain.VideoQualityFixed }),
					encodeEntry(t, "Show/Season 1/e9.mkv", 18, video, func(p *selectionPayload) { p.ForcedReason = noFitReason }),
					{RelativePath: "Show/Season 1/e10.mkv", ArtifactPayload: []byte("not json")},
					encodeEntry(t, "Other/x.mkv", 33, video, nil),
				}
			},
			wantCRF: 33,
			want:    "hint crf 33 from 1 recent encodes in the library",
		},
		{
			name: "default preset matches explicit default",
			entries: func(t *testing.T) []domain.EncodeHistoryEntry {
				return []domain.EncodeHistoryEntry{
					encodeEntry(t, "Show/Season 1/e01.mkv", 27, with(func(v *domain.VideoProfile) { v.Preset = "" }), nil),
				}
			},
			wantCRF: 27,
			want:    "hint crf 27 from 1 recent encodes in the same folder",
		},
		{
			name: "median outside the CRF range is ignored",
			entries: func(t *testing.T) []domain.EncodeHistoryEntry {
				return []domain.EncodeHistoryEntry{
					encodeEntry(t, "Show/Season 1/e01.mkv", 45, video, nil),
					encodeEntry(t, "Show/Season 1/e02.mkv", 48, video, nil),
				}
			},
		},
		{
			name:    "nothing comparable",
			entries: func(*testing.T) []domain.EncodeHistoryEntry { return nil },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			job := hintJob()
			entries := tt.entries(t)
			history := historyFunc(func(_ context.Context, query domain.EncodeHistoryQuery) ([]domain.EncodeHistoryEntry, error) {
				want := domain.EncodeHistoryQuery{Library: "tv", VideoCodec: "hevc", Width: 1920, Height: 1080, Artifact: SelectionArtifact, Limit: hintHistoryLimit}
				if query != want {
					t.Errorf("query = %+v, want %+v", query, want)
				}
				return entries, nil
			})
			var plan domain.EncodePlan
			block := Block{History: history, Searcher: searcherFunc(func(_ context.Context, p domain.EncodePlan, _ string) (domain.SearchResult, error) {
				plan = p
				return domain.SearchResult{RawOutput: "crf 30 vmaf 95.0000 encoded 40.00%\n"}, nil
			})}
			if err := block.Run(context.Background(), job); err != nil {
				t.Fatal(err)
			}
			if tt.want == "" {
				if plan.HasSearchHint || strings.HasPrefix(job.Search.RawOutput, "hint") {
					t.Fatalf("hinted CRF %d: %q", plan.SearchHintCRF, job.Search.RawOutput)
				}
				return
			}
			if !plan.HasSearchHint || plan.SearchHintCRF != tt.wantCRF || !strings.HasPrefix(job.Search.RawOutput, tt.want+"\n") {
				t.Fatalf("hinted CRF %d (%v): %q", plan.SearchHintCRF, plan.HasSearchHint, job.Search.RawOutput)
			}
		})
	}
}

func TestBlockSearchesColdWhenTheHintFails(t *testing.T) {
	failure := errors.New("database is locked")
	history := historyFunc(func(context.Context, domain.EncodeHistoryQuery) ([]domain.EncodeHistoryEntry, error) {
		return nil, failure
	})
	var plan domain.EncodePlan
	block := Block{History: history, Searcher: searcherFunc(func(_ context.Context, p domain.EncodePlan, _ string) (domain.SearchResult, error) {
		plan = p
		return domain.SearchResult{CRF: 30}, nil
	})}
	job := hintJob()
	if err := block.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if plan.HasSearchHint || job.Search.RawOutput != "no crf hint: look up recent encodes: database is locked\n" {
		t.Fatalf("plan hint %v, raw output %q", plan.HasSearchHint, job.Search.RawOutput)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	block.Searcher = searcherFunc(func(context.Context, domain.EncodePlan, string) (domain.SearchResult, error) {
		t.Fatal("searched after cancellation")
		return domain.SearchResult{}, nil
	})
	if err := block.Run(ctx, hintJob()); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v", err)
	}
}

func TestFixedCRFLooksUpNoHint(t *testing.T) {
	history := historyFunc(func(context.Context, domain.EncodeHistoryQuery) ([]domain.EncodeHistoryEntry, error) {
		t.Fatal("fixed CRF looked up a hint")
		return nil, nil
	})
	job := hintJob()
	job.Profile.Video.QualityMode, job.Profile.Video.CRF = domain.VideoQualityFixed, 30
	if err := (Block{History: history}).Run(context.Background(), job); err != nil || job.Search.CRF != 30 {
		t.Fatalf("search = %+v, %v", job.Search, err)
	}
}
