package flowstep

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/ffmpeg"
	"github.com/zekurio/anvil/pkg/flow"
	"github.com/zekurio/anvil/pkg/pipeline"
)

func TestFlowBlocksOnlyKnownUnavailableEncode(t *testing.T) {
	graph, err := json.Marshal(flow.Default())
	if err != nil {
		t.Fatal(err)
	}
	report := ffmpeg.EncoderCapabilities{State: ffmpeg.EncoderProbeReady, RenderDevice: "/dev/dri/renderD128",
		Encoders: []ffmpeg.EncoderCapability{{
			Name: "libsvtav1", BitDepths: []ffmpeg.BitDepthCapability{{BitDepth: 10, Reason: "ffmpeg has no libsvtav1 encoder."}},
		}},
	}
	block := Block{EncoderCapabilities: func() ffmpeg.EncoderCapabilities { return report }}
	job := pipeline.JobContext{
		Flow: domain.FlowSnapshot{Graph: graph}, RenderDevice: report.RenderDevice,
		Probe: &domain.ProbeResult{Streams: []domain.MediaStream{{Type: "video", Codec: "h264"}}},
	}
	if err := block.Run(t.Context(), &job); err == nil || !strings.Contains(err.Error(), "encoder libsvtav1 is unavailable") {
		t.Errorf("known unavailable encoder: %v", err)
	}
	for _, state := range []ffmpeg.EncoderProbeState{ffmpeg.EncoderProbeProbing, ffmpeg.EncoderProbeFailed} {
		report.State = state
		if err := block.Run(t.Context(), &job); err != nil {
			t.Errorf("probe %s blocked encode: %v", state, err)
		}
	}
	report.State = ffmpeg.EncoderProbeReady
	job.RenderDevice = "/dev/dri/renderD129"
	if err := block.Run(t.Context(), &job); err != nil {
		t.Errorf("report for another device blocked encode: %v", err)
	}
}

func TestFlowBranchesOnTheLibraryAndPath(t *testing.T) {
	check := func(id, nodeType string, options map[string]any) flow.Node {
		return flow.Node{ID: id, Type: nodeType, Options: options}
	}
	graph, err := json.Marshal(flow.Graph{
		Nodes: []flow.Node{
			{ID: "in", Type: "input"},
			check("library", "check.library", map[string]any{"libraries": []string{"anime"}}),
			check("path", "check.path", map[string]any{"globs": []string{"Shows/**"}}),
			{ID: "publish", Type: "output.replace"},
			{ID: "skip", Type: "output.skip"},
		},
		Edges: []flow.Edge{
			{From: "in", Port: 0, To: "library"},
			{From: "library", Port: 0, To: "path"},
			{From: "library", Port: 1, To: "skip"},
			{From: "path", Port: 0, To: "publish"},
			{From: "path", Port: 1, To: "skip"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		library string
		input   string
		want    string
	}{
		{"anime", "/srv/anime/Shows/a/e01.mkv", "publish"},
		{"anime", "/srv/anime/Films/b.mkv", "skip"},
		{"movies", "/srv/anime/Shows/a/e01.mkv", "skip"},
	}
	for _, test := range tests {
		job := &pipeline.JobContext{
			Library:   domain.Library{Name: domain.LibraryName(test.library), Path: "/srv/anime/"},
			InputPath: test.input,
			Flow:      domain.FlowSnapshot{Name: "split", Graph: graph},
			Probe:     &domain.ProbeResult{},
		}
		if err := (Block{}).Run(t.Context(), job); err != nil && !errors.Is(err, ErrSkipped) {
			t.Fatalf("%s %s: %v", test.library, test.input, err)
		}
		if job.FlowResolution == nil {
			t.Fatalf("%s %s: no resolution", test.library, test.input)
		}
		if path := job.FlowResolution.Path; path[len(path)-1] != test.want {
			t.Errorf("%s %s: path = %v, want it to end at %s", test.library, test.input, path, test.want)
		}
	}
}

func TestDisableUnsafeStreamCleanupNeverDisablesTheWholeJob(t *testing.T) {
	orig := []string{"orig"}
	tests := []struct {
		name    string
		profile domain.Profile
		known   string
		want    bool
	}{
		{name: "audio orig", profile: domain.Profile{Audio: domain.AudioProfile{LanguagesToKeep: orig}}, want: true},
		{name: "subtitle orig", profile: domain.Profile{Subtitles: domain.SubtitleProfile{LanguagesToKeep: orig}}, want: true},
		{name: "subtitle orig removed", profile: domain.Profile{Subtitles: domain.SubtitleProfile{LanguagesToKeep: orig, RemoveAll: true}}},
		{name: "unknown as original", profile: domain.Profile{Audio: domain.AudioProfile{LanguagesToKeep: []string{"eng"}, UnknownAsOriginal: true}}, want: true},
		{name: "explicit only", profile: domain.Profile{Audio: domain.AudioProfile{LanguagesToKeep: []string{"eng"}}}},
		{name: "known", profile: domain.Profile{Audio: domain.AudioProfile{LanguagesToKeep: orig}}, known: "jpn"},
		{name: "und is unknown", profile: domain.Profile{Audio: domain.AudioProfile{LanguagesToKeep: orig}}, known: "und", want: true},
	}
	for _, test := range tests {
		metadata := domain.JobMetadata{OriginalLanguage: test.known}
		DisableUnsafeStreamCleanup(test.profile, &metadata)
		if metadata.StreamCleanupDisabled {
			t.Errorf("%s: cleanup disabled for the whole job", test.name)
		}
		if got := metadata.StreamCleanupDisabledReason != ""; got != test.want {
			t.Errorf("%s: reason = %q, want one: %v", test.name, metadata.StreamCleanupDisabledReason, test.want)
		}
	}
}

// A Dolby Vision profile 5 source is copied whatever the flow says, so it is
// never sent through crop detection.
func TestCopiedDolbyVisionSkipsCropDetection(t *testing.T) {
	graph, err := json.Marshal(flow.Default())
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name string
		dv   *domain.DolbyVision
		want bool
	}{
		{name: "profile 5", dv: &domain.DolbyVision{Profile: 5}, want: true},
		{name: "profile 8.1", dv: &domain.DolbyVision{Profile: 8, BLCompatibilityID: 1}},
		{name: "no dolby vision"},
	} {
		job := pipeline.JobContext{
			Flow:  domain.FlowSnapshot{Graph: graph},
			Probe: &domain.ProbeResult{Streams: []domain.MediaStream{{Type: "video", Codec: "hevc", Width: 3840, Height: 2160, DolbyVision: test.dv}}},
		}
		if err := (Block{}).Run(t.Context(), &job); err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		if job.Profile.Crop.Disabled != test.want {
			t.Errorf("%s: crop disabled = %v, want %v", test.name, job.Profile.Crop.Disabled, test.want)
		}
	}
}

func TestProcessedInputOnlyTakesSubtitleFiles(t *testing.T) {
	encode := func(nodes ...flow.Node) json.RawMessage {
		graph := flow.Graph{}
		for i, node := range nodes {
			graph.Nodes = append(graph.Nodes, node)
			if i > 0 {
				graph.Edges = append(graph.Edges, flow.Edge{From: nodes[i-1].ID, To: node.ID})
			}
		}
		data, err := json.Marshal(graph)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	input := flow.Node{ID: "in", Type: "input"}
	video := flow.Node{ID: "encode", Type: "video.encode"}
	files := flow.Node{ID: "files", Type: "subtitles.embed_files", Options: map[string]any{"keep_files": true}}
	replace := flow.Node{ID: "out", Type: "output.replace"}
	skip := flow.Node{ID: "skip", Type: "output.skip"}
	probe := &domain.ProbeResult{Streams: []domain.MediaStream{{Type: "video", Codec: "av1"}}}

	job := &pipeline.JobContext{
		Flow: domain.FlowSnapshot{Name: "films", Graph: encode(input, video, files, replace)}, Probe: probe,
		ProcessedInput: "already processed: the video stream carries anvil's tag",
	}
	if err := (Block{}).Run(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	want := domain.SubtitleFilePolicy{Embed: true, KeepFiles: true}
	if !job.Profile.Video.SkipEncode || !job.Profile.Crop.Disabled || job.Profile.Subtitles.Files.Embed != want.Embed || job.Profile.Subtitles.Files.KeepFiles != want.KeepFiles {
		t.Errorf("profile = %+v, want a remux that embeds the subtitle files", job.Profile)
	}
	if job.Profile.Name != "films" {
		t.Errorf("profile name = %q, want the flow's", job.Profile.Name)
	}
	if plan := job.FlowResolution.Plan; len(plan) == 0 || !strings.HasPrefix(plan[0], "File: already processed by anvil") || !slices.Contains(plan, "Video: copy") {
		t.Errorf("plan = %v, want that of a processed file", plan)
	}
	// The path is still the flow's: it says which node asked for the files.
	if !slices.Equal(job.FlowResolution.Path, []string{"in", "encode", "files", "out"}) {
		t.Errorf("path = %v", job.FlowResolution.Path)
	}

	// The same flow encodes a fresh file.
	fresh := &pipeline.JobContext{Flow: job.Flow, Probe: probe}
	if err := (Block{}).Run(t.Context(), fresh); err != nil || fresh.Profile.Video.SkipEncode {
		t.Errorf("fresh input: %v, profile = %+v; want an encode", err, fresh.Profile.Video)
	}

	for name, graph := range map[string]json.RawMessage{
		"a flow that embeds no files": encode(input, video, replace),
		"a flow that skips the file":  encode(input, files, skip),
	} {
		done := &pipeline.JobContext{Flow: domain.FlowSnapshot{Graph: graph}, Probe: probe, ProcessedInput: "already processed: tag"}
		if err := (Block{}).Run(t.Context(), done); !errors.Is(err, pipeline.ErrProcessedInput) || !errors.Is(err, pipeline.ErrStop) {
			t.Errorf("%s: Run = %v, want ErrProcessedInput", name, err)
		}
		if done.FlowResolution != nil {
			t.Errorf("%s: recorded a resolution %+v for a file the flow did not decide about", name, done.FlowResolution)
		}
	}
}

func TestBlockPopulatesSubtitleFileFacts(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "Movie.mkv")
	if err := os.WriteFile(input, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	graph := flow.Graph{
		Nodes: []flow.Node{
			{ID: "in", Type: "input"},
			{ID: "av1", Type: "check.video_codec", Options: map[string]any{"codecs": []string{"av1"}}},
			{ID: "subs", Type: "check.subtitle_files"},
			{ID: "copy", Type: "video.copy"},
			{ID: "embed", Type: "subtitles.embed_files"},
			{ID: "encode", Type: "video.encode"},
			{ID: "out", Type: "output.replace"},
			{ID: "skip", Type: "output.skip"},
		},
		Edges: []flow.Edge{
			{From: "in", Port: 0, To: "av1"},
			{From: "av1", Port: 0, To: "subs"},
			{From: "av1", Port: 1, To: "encode"},
			{From: "subs", Port: 0, To: "copy"},
			{From: "subs", Port: 1, To: "skip"},
			{From: "copy", Port: 0, To: "embed"},
			{From: "embed", Port: 0, To: "out"},
			{From: "encode", Port: 0, To: "embed"},
		},
	}
	raw, err := json.Marshal(graph)
	if err != nil {
		t.Fatal(err)
	}
	av1Probe := &domain.ProbeResult{Streams: []domain.MediaStream{{Type: "video", Codec: "av1"}}}

	// AV1 without sidecars takes the skip branch.
	noSub := &pipeline.JobContext{InputPath: input, Flow: domain.FlowSnapshot{Name: "AV1", Graph: raw}, Probe: av1Probe}
	if err := (Block{}).Run(t.Context(), noSub); !errors.Is(err, ErrSkipped) {
		t.Fatalf("without sidecars: Run = %v, want ErrSkipped", err)
	}

	// Once a subtitle file sits beside the AV1 video, it takes the copy + embed branch.
	if err := os.WriteFile(filepath.Join(dir, "Movie.en.srt"), []byte("1\n00:00:01,000 --> 00:00:02,000\nHi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	withSub := &pipeline.JobContext{InputPath: input, Flow: domain.FlowSnapshot{Name: "AV1", Graph: raw}, Probe: av1Probe}
	if err := (Block{}).Run(t.Context(), withSub); err != nil {
		t.Fatalf("with sidecar: Run = %v", err)
	}
	if !withSub.Profile.Video.SkipEncode || !withSub.Profile.Subtitles.Files.Embed {
		t.Fatalf("with sidecar: profile = %+v, want copy + embed", withSub.Profile)
	}
}
