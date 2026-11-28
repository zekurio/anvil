package flowstep

import (
	"encoding/json"
	"errors"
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
