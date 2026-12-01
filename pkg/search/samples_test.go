package search

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/process"
)

func containsPair(args []string, first, second string) bool {
	for i := range args[:max(len(args)-1, 0)] {
		if args[i] == first && args[i+1] == second {
			return true
		}
	}
	return false
}

func TestCopySampleArgsAllowsTimestampFixup(t *testing.T) {
	args := copySampleArgs(domain.EncodePlan{InputPath: "input.mkv", VideoStreamIndex: 1}, sampleWindow{offset: 4, duration: 3}, "out.mkv")
	// -xerror turns the CLI's non-monotonic DTS fixup into a fatal error on
	// open-GOP sources, which is most HEVC content.
	if slices.Contains(args, "-xerror") {
		t.Fatalf("args = %v", args)
	}
	if !containsPair(args, "-c:v", "copy") || !containsPair(args, "-avoid_negative_ts", "make_zero") {
		t.Fatalf("args = %v", args)
	}
}

func framesRunner(stdout, stderr string, err error) runnerFunc {
	return func(_ context.Context, command process.Command) (process.Result, error) {
		if !command.RequireFullStdout {
			return process.Result{}, errors.New("frame count must capture full stdout")
		}
		return process.Result{Command: command.ArgsWithName(), Stdout: []byte(stdout), Stderr: []byte(stderr)}, err
	}
}

func TestSampleFramesIgnoresDecoderNoise(t *testing.T) {
	runner := framesRunner(`{"streams":[{"nb_read_frames":"82"}]}`, "[h264 @ 0x1] mmco: unref short failure\n", nil)
	frames, err := sampleFrames(context.Background(), runner, "ffprobe", "sample.mkv", 2)
	if err != nil || frames != 82 {
		t.Fatalf("frames = %d, %v", frames, err)
	}
}

func TestSampleFramesRejectsUnusableProbes(t *testing.T) {
	failure := errors.New("ffprobe failed")
	for name, runner := range map[string]runnerFunc{
		"process":     framesRunner(`{"streams":[{"nb_read_frames":"82"}]}`, "", failure),
		"invalidJSON": framesRunner("not json", "", nil),
		"noFrames":    framesRunner(`{"streams":[{"nb_read_frames":"0"}]}`, "", nil),
		"twoStreams":  framesRunner(`{"streams":[{"nb_read_frames":"82"},{"nb_read_frames":"82"}]}`, "", nil),
	} {
		t.Run(name, func(t *testing.T) {
			frames, err := sampleFrames(context.Background(), runner, "ffprobe", "sample.mkv", 2)
			if err == nil || frames != 0 {
				t.Fatalf("frames = %d, %v", frames, err)
			}
		})
	}
}

// metricLog is the log path a fake metric run writes: the graph names it
// relative to the command's directory. Fake runners call it off the test
// goroutine, so it reports with Errorf, not Fatalf.
func metricLog(t *testing.T, command process.Command) string {
	t.Helper()
	graph := command.Args[slices.Index(command.Args, "-filter_complex")+1]
	for _, key := range []string{"log_path=", "stats_file="} {
		if _, rest, ok := strings.Cut(graph, key); ok {
			name, _, _ := strings.Cut(rest, ":")
			return filepath.Join(command.Dir, name)
		}
	}
	t.Errorf("metric graph names no log: %q", graph)
	return filepath.Join(command.Dir, "missing")
}

// writeMetricLog writes the log a metric run would: a libvmaf JSON log or an
// xpsnr stats file, of frames scored frames averaging score.
func writeMetricLog(t *testing.T, command process.Command, frames int, score float64) error {
	t.Helper()
	path := metricLog(t, command)
	data := vmafLog(frames, score)
	if strings.HasSuffix(path, ".xpsnr.log") {
		data = fmt.Appendf(nil, "XPSNR average, %d frames  y: %f  u: %f  v: %f\n", frames, score, score, score)
	}
	return os.WriteFile(path, data, 0o600)
}

// vmafLog is a libvmaf JSON log of frames scored frames.
func vmafLog(frames int, score float64) []byte {
	return fmt.Appendf(nil, `{"frames":[%s],"pooled_metrics":{"vmaf":{"mean":%f}}}`, strings.TrimSuffix(strings.Repeat("{},", frames), ","), score)
}

// progressOutput is the -progress output of a metric run that decoded frames
// frames from the encode.
func progressOutput(frames int) []byte {
	return fmt.Appendf(nil, "frame=%d\nfps=0.00\nprogress=continue\nframe=%d\nprogress=end\n", frames/2, frames)
}

// The metric run passes the encode's surplus frames through and scores only
// the frames both inputs have, so a truncated encode shows in both counts and
// an overlong one only in the decoded count. Neither needs an ffprobe.
func TestCandidateRejectsFrameMismatch(t *testing.T) {
	for _, frames := range []int{23, 25, 26, 27} {
		t.Run(fmt.Sprint(frames), func(t *testing.T) {
			dir := t.TempDir()
			runner := runnerFunc(func(_ context.Context, command process.Command) (process.Result, error) {
				var result process.Result
				switch {
				case command.Name == "ffprobe":
					t.Error("encoded candidate probed for its frame count")
				case slices.Contains(command.Args, "-filter_complex"):
					if !command.RequireFullStdout {
						t.Error("metric run must capture its full progress output")
					}
					result.Stdout = progressOutput(frames)
					return result, writeMetricLog(t, command, min(frames, 24), 95)
				default:
					return result, os.WriteFile(command.Args[len(command.Args)-1], []byte("encoded"), 0o600)
				}
				return result, nil
			})
			refs := []sample{{path: "reference.mkv", frames: 24, bytes: 100}}
			_, err := measureCandidate(context.Background(), runner, domain.EncodePlan{Metric: domain.QualityMetricVMAF}, refs, dir, 28, tools{})
			if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("sample 1 at CRF 28: encoded sample has %d frames, expected 24", frames)) {
				t.Fatalf("error = %v", err)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Fatalf("left behind %v, %v", entries, err)
			}
		})
	}
}

func TestProgressFramesTakesTheLastCount(t *testing.T) {
	frames, err := progressFrames(progressOutput(82))
	if err != nil || frames != 82 {
		t.Fatalf("frames = %d, %v", frames, err)
	}
	for _, stdout := range []string{"", "progress=end\n", "frame=abc\n", "frame=-1\n"} {
		if _, err := progressFrames([]byte(stdout)); err == nil {
			t.Fatalf("accepted %q", stdout)
		}
	}
}
