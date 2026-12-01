package search

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/process"
)

func TestMeasureBudget(t *testing.T) {
	for _, tc := range []struct {
		name string
		plan domain.EncodePlan
		n    int
		want sampleBudget
	}{
		{"one thread", domain.EncodePlan{Metric: domain.QualityMetricVMAF}, 5, sampleBudget{1, 1, 1, 1, false}},
		{"software vmaf below 8", domain.EncodePlan{Metric: domain.QualityMetricVMAF, Threads: 6}, 5, sampleBudget{1, 6, 1, 6, false}},
		{"software xpsnr below 8", domain.EncodePlan{Metric: domain.QualityMetricXPSNR, Threads: 4}, 5, sampleBudget{1, 4, 4, 1, false}},
		{"software xpsnr one sample", domain.EncodePlan{Metric: domain.QualityMetricXPSNR, Threads: 4}, 1, sampleBudget{1, 4, 1, 4, false}},
		{"software 1080p at 16", domain.EncodePlan{Metric: domain.QualityMetricVMAF, Threads: 16, InputWidth: 1920, InputHeight: 1080}, 5, sampleBudget{4, 4, 4, 4, false}},
		{"software 1080p at 32 caps encodes", domain.EncodePlan{Metric: domain.QualityMetricXPSNR, Threads: 32, InputWidth: 1920, InputHeight: 1080}, 5, sampleBudget{4, 8, 5, 6, false}},
		{"software 4k at 16", domain.EncodePlan{Metric: domain.QualityMetricVMAF, Threads: 16, InputWidth: 3840, InputHeight: 2160}, 5, sampleBudget{2, 8, 4, 4, false}},
		{"software 4k at 8", domain.EncodePlan{Metric: domain.QualityMetricVMAF, Threads: 8, InputWidth: 3840, InputHeight: 2160}, 5, sampleBudget{1, 8, 2, 4, false}},
		{"software few samples", domain.EncodePlan{Metric: domain.QualityMetricVMAF, Threads: 16}, 2, sampleBudget{2, 8, 2, 8, false}},
		{"qsv xpsnr", domain.EncodePlan{Metric: domain.QualityMetricXPSNR, Threads: 6, Accelerator: "qsv", VideoCodec: "hevc_qsv"}, 5, sampleBudget{1, 1, 5, 1, true}},
		{"vaapi vmaf at 16", domain.EncodePlan{Metric: domain.QualityMetricVMAF, Threads: 16, VideoCodec: "av1_vaapi"}, 5, sampleBudget{1, 4, 3, 4, true}},
		{"amf vmaf below 8", domain.EncodePlan{Metric: domain.QualityMetricVMAF, Threads: 4, VideoCodec: "hevc_amf"}, 5, sampleBudget{1, 1, 1, 3, true}},
		{"hardware one thread", domain.EncodePlan{Metric: domain.QualityMetricVMAF, Threads: 1, VideoCodec: "hevc_qsv"}, 5, sampleBudget{1, 1, 1, 1, true}},
		{"hardware one sample does not split", domain.EncodePlan{Metric: domain.QualityMetricVMAF, Threads: 8, VideoCodec: "hevc_qsv"}, 1, sampleBudget{1, 8, 1, 8, false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := measureBudget(tc.plan, tc.n); got != tc.want {
				t.Fatalf("budget = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// threadsOf is the first -threads value of a command. Like sampleIndex, it
// runs inside fake runners, off the test goroutine, so it reports with Error.
func threadsOf(t *testing.T, command process.Command) int {
	t.Helper()
	n, err := strconv.Atoi(command.Args[slices.Index(command.Args, "-threads")+1])
	if err != nil {
		t.Error(err)
	}
	return n
}

// sampleIndex reads the sample index from a "<prefix><n>.mkv" path.
func sampleIndex(t *testing.T, path string) int {
	t.Helper()
	base := strings.TrimSuffix(filepath.Base(path), ".mkv")
	n, err := strconv.Atoi(base[strings.LastIndex(base, "-")+1:])
	if err != nil {
		t.Error(err)
		return -1
	}
	return n
}

func testSamples(n int) []sample {
	refs := make([]sample, n)
	for i := range refs {
		refs[i] = sample{path: fmt.Sprintf("ref-%d.mkv", i), frames: 24, bytes: 1000}
	}
	return refs
}

// budgetRunner fakes sample encodes and scores. Earlier samples take longer,
// so processes finish out of order, and it records the most threads its
// running processes held at once. Sample i scores 50+i and encodes to
// 100+i bytes.
type budgetRunner struct {
	t        *testing.T
	mu       sync.Mutex
	threads  int
	peak     int
	inFlight int
}

func (r *budgetRunner) Run(ctx context.Context, command process.Command) (process.Result, error) {
	threads := threadsOf(r.t, command)
	r.mu.Lock()
	r.threads += threads
	r.inFlight++
	r.peak = max(r.peak, r.threads)
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.threads -= threads
		r.inFlight--
		r.mu.Unlock()
	}()
	var result process.Result
	if slices.Contains(command.Args, "-filter_complex") {
		index := sampleIndex(r.t, command.Args[slices.Index(command.Args, "-i")+1])
		time.Sleep(time.Duration(5-index) * time.Millisecond)
		result.Stdout = progressOutput(24)
		return result, writeMetricLog(r.t, command, 24, float64(50+index))
	}
	output := command.Args[len(command.Args)-1]
	index := sampleIndex(r.t, output)
	time.Sleep(time.Duration(5-index) * time.Millisecond)
	return result, os.WriteFile(output, make([]byte, 100+index), 0o600)
}

func TestMeasureSamplesKeepsOrderWithinTheThreadBudget(t *testing.T) {
	for _, plan := range []domain.EncodePlan{
		{Metric: domain.QualityMetricXPSNR, Threads: 4},
		{Metric: domain.QualityMetricXPSNR, Threads: 16},
		{Metric: domain.QualityMetricVMAF, Threads: 16, InputWidth: 3840, InputHeight: 2160},
		{Metric: domain.QualityMetricVMAF, Threads: 6},
		{Metric: domain.QualityMetricXPSNR, Threads: 6, Accelerator: "qsv", VideoCodec: "hevc_qsv"},
		{Metric: domain.QualityMetricVMAF, Threads: 16, Accelerator: "vaapi", VideoCodec: "av1_vaapi"},
	} {
		t.Run(fmt.Sprintf("%s-%s-%d", plan.Accelerator, plan.Metric, plan.Threads), func(t *testing.T) {
			dir := t.TempDir()
			runner := &budgetRunner{t: t}
			measured, err := measureSamples(context.Background(), runner, plan, testSamples(5), dir, 30, tools{})
			if err != nil {
				t.Fatal(err)
			}
			for i, m := range measured {
				if m.score != float64(50+i) || m.encodedBytes != int64(100+i) || m.inputBytes != 1000 {
					t.Fatalf("measurement %d = %+v", i, m)
				}
			}
			if runner.peak > plan.Threads {
				t.Fatalf("search held %d threads with a budget of %d", runner.peak, plan.Threads)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Fatalf("left behind %v, %v", entries, err)
			}
		})
	}
}

// A hardware encode leaves the CPU to the scorers, so sample 0 is scored
// while later samples are still encoding. The encode of sample 1 waits for
// that score to start, and would never finish without the overlap.
func TestMeasureSamplesScoresWhileTheGPUEncodes(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	scoring := make(chan struct{})
	var once sync.Once
	runner := runnerFunc(func(ctx context.Context, command process.Command) (process.Result, error) {
		var result process.Result
		if slices.Contains(command.Args, "-filter_complex") {
			once.Do(func() { close(scoring) })
			result.Stdout = progressOutput(24)
			return result, writeMetricLog(t, command, 24, 90)
		}
		output := command.Args[len(command.Args)-1]
		if sampleIndex(t, output) == 1 {
			select {
			case <-scoring:
			case <-ctx.Done():
				return result, ctx.Err()
			}
		}
		return result, os.WriteFile(output, []byte("encoded"), 0o600)
	})
	plan := domain.EncodePlan{Metric: domain.QualityMetricXPSNR, Threads: 4, Accelerator: "qsv", VideoCodec: "hevc_qsv"}
	if _, err := measureSamples(ctx, runner, plan, testSamples(3), t.TempDir(), 24, tools{}); err != nil {
		t.Fatal(err)
	}
}

// The first failure cancels the processes still running and removes every
// candidate, whichever stage each was in.
func TestMeasureSamplesStopsAtTheFirstFailure(t *testing.T) {
	for _, hardware := range []bool{false, true} {
		t.Run(fmt.Sprint("hardware=", hardware), func(t *testing.T) {
			failure := errors.New("sample 3 failed")
			var mu sync.Mutex
			running := 0
			runner := runnerFunc(func(ctx context.Context, command process.Command) (process.Result, error) {
				mu.Lock()
				running++
				mu.Unlock()
				defer func() {
					mu.Lock()
					running--
					mu.Unlock()
				}()
				var result process.Result
				if slices.Contains(command.Args, "-filter_complex") {
					result.Stdout = progressOutput(24)
					return result, writeMetricLog(t, command, 24, 90)
				}
				output := command.Args[len(command.Args)-1]
				switch sampleIndex(t, output) {
				case 3:
					return result, failure
				case 0, 1, 2:
					if err := os.WriteFile(output, []byte("encoded"), 0o600); err != nil {
						return result, err
					}
					return result, nil
				}
				// Later samples run until canceled.
				<-ctx.Done()
				return result, ctx.Err()
			})
			plan := domain.EncodePlan{Metric: domain.QualityMetricXPSNR, Threads: 16}
			if hardware {
				plan.Accelerator, plan.VideoCodec = "qsv", "hevc_qsv"
			}
			dir := t.TempDir()
			_, err := measureSamples(context.Background(), runner, plan, testSamples(6), dir, 24, tools{})
			if !errors.Is(err, failure) {
				t.Fatalf("error = %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if running != 0 {
				t.Fatalf("%d processes still running", running)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Fatalf("left behind %v, %v", entries, err)
			}
		})
	}
}

func TestPrepareSamplesKeepsWindowOrder(t *testing.T) {
	dir := t.TempDir()
	var mu sync.Mutex
	peak, active := 0, 0
	runner := runnerFunc(func(_ context.Context, command process.Command) (process.Result, error) {
		mu.Lock()
		active++
		peak = max(peak, active)
		mu.Unlock()
		defer func() {
			mu.Lock()
			active--
			mu.Unlock()
		}()
		var result process.Result
		path := command.Args[len(command.Args)-1]
		index := sampleIndex(t, path)
		time.Sleep(time.Duration(6-index) * time.Millisecond)
		if command.Name == "ffprobe" {
			result.Stdout = fmt.Appendf(nil, `{"streams":[{"nb_read_frames":"%d"}]}`, 10+index)
			return result, nil
		}
		return result, os.WriteFile(path, make([]byte, 100+index), 0o600)
	})
	windows := make([]sampleWindow, 6)
	for i := range windows {
		windows[i] = sampleWindow{offset: float64(10 * i), duration: 2}
	}
	samples, err := prepareSamples(context.Background(), runner, domain.EncodePlan{InputPath: "input.mkv", Threads: 8}, windows, dir, tools{})
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range samples {
		if s.path != filepath.Join(dir, fmt.Sprintf("reference-%d.mkv", i)) || s.frames != 10+i || s.bytes != int64(100+i) {
			t.Fatalf("sample %d = %+v", i, s)
		}
	}
	if peak > 4 {
		t.Fatalf("%d samples cut at once", peak)
	}
}

func TestSearchReusesThePlannedDuration(t *testing.T) {
	probed := false
	encodes := make(map[string]int)
	inner := screeningRunner(t, []float64{97, 93, 98, 94, 99}, encodes)
	runner := runnerFunc(func(ctx context.Context, command process.Command) (process.Result, error) {
		if command.Name == "ffprobe" && slices.Contains(command.Args, "-show_format") {
			probed = true
		}
		return inner(ctx, command)
	})
	plan := domain.EncodePlan{
		InputPath: "input.mkv", CRFMin: 20, CRFMax: 22, Metric: domain.QualityMetricVMAF, Target: 92,
		SearchSamples: 5, SearchSampleDuration: 2 * time.Second,
		InputDurationSeconds: 600, VideoSelectionApplied: true,
	}
	if _, err := (FFmpeg{Runner: runner}).Search(context.Background(), plan, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if probed {
		t.Fatal("search probed the input again")
	}
	plan.InputDurationSeconds = 0
	if _, err := (FFmpeg{Runner: runner}).Search(context.Background(), plan, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if !probed {
		t.Fatal("search without a planned duration did not probe")
	}
}
