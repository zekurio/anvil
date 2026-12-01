package search

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/process"
)

func TestHardestSamplesKeepsLowestScoresInTimelineOrder(t *testing.T) {
	measured := []measurement{
		{score: 97, inputBytes: 100, encodedBytes: 50},
		{score: 93, inputBytes: 100, encodedBytes: 50},
		{score: 98, inputBytes: 100, encodedBytes: 50},
		// Equal scores: the sample that compressed worse is the harder one.
		{score: 94, inputBytes: 100, encodedBytes: 40},
		{score: 94, inputBytes: 100, encodedBytes: 60},
	}
	if got := hardestSamples(measured, 2); !slices.Equal(got, []int{1, 4}) {
		t.Fatalf("hardest 2 = %v", got)
	}
	if got := hardestSamples(measured, 3); !slices.Equal(got, []int{1, 3, 4}) {
		t.Fatalf("hardest 3 = %v", got)
	}
	// Fully equal samples go to the earlier one.
	equal := []measurement{{score: 90, inputBytes: 1, encodedBytes: 1}, {score: 90, inputBytes: 1, encodedBytes: 1}}
	if got := hardestSamples(equal, 1); !slices.Equal(got, []int{0}) {
		t.Fatalf("hardest of equals = %v", got)
	}
}

// screeningRunner fakes ffprobe and ffmpeg for a 10-minute input. Each
// reference sample has its own score at CRF 20, falling 1.5 per CRF step,
// and every encode is half the size of its reference.
func screeningRunner(t *testing.T, base []float64, encodes map[string]int) runnerFunc {
	t.Helper()
	lastInput := func(args []string) string {
		input := ""
		for i := range args[:len(args)-1] {
			if args[i] == "-i" {
				input = args[i+1]
			}
		}
		return input
	}
	return func(_ context.Context, command process.Command) (process.Result, error) {
		result := process.Result{Command: command.ArgsWithName()}
		output := command.Args[len(command.Args)-1]
		switch {
		case command.Name == "ffprobe" && slices.Contains(command.Args, "-show_format"):
			result.Stdout = []byte(`{"format":{"duration":"600","size":"100000"},"streams":[{"index":0,"codec_type":"video","codec_name":"h264"}]}`)
		case command.Name == "ffprobe":
			result.Stdout = []byte(`{"streams":[{"nb_read_frames":"24"}]}`)
		case slices.Contains(command.Args, "copy"):
			return result, os.WriteFile(output, make([]byte, 1000), 0o600)
		case slices.Contains(command.Args, "-filter_complex"):
			var index int
			if _, err := fmt.Sscanf(filepath.Base(lastInput(command.Args)), "reference-%d.mkv", &index); err != nil {
				return result, err
			}
			var crf int
			if _, err := fmt.Sscanf(filepath.Base(command.Args[slices.Index(command.Args, "-i")+1]), "candidate-%d-", &crf); err != nil {
				return result, err
			}
			score := base[index] - 1.5*float64(crf-20)
			frames := strings.TrimSuffix(strings.Repeat("{},", 24), ",")
			log := fmt.Sprintf(`{"frames":[%s],"pooled_metrics":{"vmaf":{"mean":%f}}}`, frames, score)
			return result, os.WriteFile(filepath.Join(command.Dir, "metric.json"), []byte(log), 0o600)
		default:
			var crf int
			if _, err := fmt.Sscanf(filepath.Base(output), "candidate-%d-", &crf); err != nil {
				return result, err
			}
			encodes[fmt.Sprintf("%s@%d", filepath.Base(lastInput(command.Args)), crf)]++
			return result, os.WriteFile(output, make([]byte, 500), 0o600)
		}
		return result, nil
	}
}

func TestSearchScreensSamplesAndReusesTheFirstTrial(t *testing.T) {
	encodes := make(map[string]int)
	runner := screeningRunner(t, []float64{97, 93, 98, 94, 99}, encodes)
	plan := domain.EncodePlan{
		InputPath: "input.mkv", CRFMin: 20, CRFMax: 22, Metric: domain.QualityMetricVMAF, Target: 92, MinSavingsPercent: 20,
		SearchSamples: 5, SearchHardestSamples: 2, SearchSampleDuration: 2 * time.Second,
	}
	result, err := (FFmpeg{Runner: runner}).Search(context.Background(), plan, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if result.Screening == nil || result.Screening.CRF != 22 || !slices.Equal(result.Screening.Kept, []int{1, 3}) || len(result.Screening.Scores) != 5 {
		t.Fatalf("screening = %+v", result.Screening)
	}
	// Samples 2 and 4 score 93 and 94 at CRF 20. CRF 21 averages 92.0 on
	// them, which meets the target, and CRF 22 averages 90.5, which does not.
	if result.CRF != 21 || result.VMAF != 92 || result.SkipVideoEncode {
		t.Fatalf("result = %+v", result)
	}
	if first := result.Candidates[0]; first.CRF != 22 || first.Score != 90.5 || first.EncodedPercent != 50 {
		t.Fatalf("first trial = %+v, want the kept samples at CRF 22", first)
	}
	want := map[string]int{
		"reference-0.mkv@22": 1, "reference-1.mkv@22": 1, "reference-2.mkv@22": 1, "reference-3.mkv@22": 1, "reference-4.mkv@22": 1,
		"reference-1.mkv@20": 1, "reference-3.mkv@20": 1,
		"reference-1.mkv@21": 1, "reference-3.mkv@21": 1,
	}
	if fmt.Sprint(encodes) != fmt.Sprint(want) {
		t.Fatalf("encodes = %v, want %v", encodes, want)
	}
	if !strings.HasPrefix(result.RawOutput, "screen crf 22 vmaf 94.0000 90.0000 95.0000 91.0000 96.0000 kept samples 2 4\n") {
		t.Fatalf("raw output = %q", result.RawOutput)
	}
}

func TestSearchWithoutScreeningMeasuresEverySample(t *testing.T) {
	for _, keep := range []int{0, 5, 8} {
		t.Run(fmt.Sprint(keep), func(t *testing.T) {
			encodes := make(map[string]int)
			runner := screeningRunner(t, []float64{97, 93, 98, 94, 99}, encodes)
			plan := domain.EncodePlan{
				InputPath: "input.mkv", CRFMin: 20, CRFMax: 22, Metric: domain.QualityMetricVMAF, Target: 92,
				SearchSamples: 5, SearchHardestSamples: keep, SearchSampleDuration: 2 * time.Second,
			}
			result, err := (FFmpeg{Runner: runner}).Search(context.Background(), plan, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if result.Screening != nil || strings.HasPrefix(result.RawOutput, "screen") {
				t.Fatalf("screened with %d of 5 samples: %+v", keep, result.Screening)
			}
			if len(encodes) != 5*len(result.Candidates) {
				t.Fatalf("encodes = %v for %d trials", encodes, len(result.Candidates))
			}
		})
	}
}
