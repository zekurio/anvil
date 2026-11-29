package staging

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadStepLogChoosesAmongTheFilesOfTheStep(t *testing.T) {
	dir := ProcessLogDir(t.TempDir(), "calm-teal-otter", 2)
	if got, err := ReadStepLog(dir, "crf-search", "ffmpeg", 0, 64); err != nil || got.Runs != 0 {
		t.Fatalf("missing directory = %+v, %v", got, err)
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	for run, text := range map[int]string{1: "first\n", 2: "second\n", 3: strings.Repeat("old line\n", 20) + "caf\xc3\xa9 \xff\nlast\n"} {
		stdout, stderr := ProcessLogPaths(dir, ProcessLogBase("crf-search", "ffmpeg", run))
		write(filepath.Base(stdout), "frame=1\n")
		write(filepath.Base(stderr), text)
	}
	// Other steps, a name that only looks numbered, and a directory are not runs of this step.
	write("encode-ffmpeg.stderr.log", "encode\n")
	write("crf-search-ffmpeg-02.stderr.log", "padded\n")
	if err := os.Mkdir(filepath.Join(dir, "crf-search-ffmpeg-9.stderr.log"), 0o750); err != nil {
		t.Fatal(err)
	}

	latest, err := ReadStepLog(dir, "crf-search", "ffmpeg", 0, 16)
	if err != nil {
		t.Fatal(err)
	}
	if latest.Runs != 3 || latest.Run != 3 || !latest.Stderr.Truncated || latest.Stderr.Text != "café �\nlast\n" || latest.Stdout.Text != "frame=1\n" || latest.Stdout.Truncated {
		t.Fatalf("latest = %+v", latest)
	}
	if first, err := ReadStepLog(dir, "crf-search", "ffmpeg", 1, 64); err != nil || first.Run != 1 || first.Stderr.Text != "first\n" || first.Stderr.SizeBytes != 6 {
		t.Fatalf("first = %+v, %v", first, err)
	}
	if _, err := ReadStepLog(dir, "crf-search", "ffmpeg", 4, 64); !errors.Is(err, ErrNoProcessLog) {
		t.Fatalf("run 4 = %v", err)
	}
	// A step is compared with file names; it never leaves the directory.
	if got, err := ReadStepLog(dir, "../../etc", "ffmpeg", 0, 64); err != nil || got.Runs != 0 {
		t.Fatalf("traversal = %+v, %v", got, err)
	}
}

// An attempt that logged other steps but not this one has no run of it: the
// latest is an empty answer, and a numbered run does not exist.
func TestReadStepLogOfAStepWithoutRuns(t *testing.T) {
	dir := ProcessLogDir(t.TempDir(), "calm-teal-otter", 1)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	_, stderr := ProcessLogPaths(dir, ProcessLogBase("encode", "ffmpeg", 1))
	if err := os.WriteFile(stderr, []byte("frame=1\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadStepLog(dir, "crf-search", "ffmpeg", 0, 64); err != nil || got.Runs != 0 || got.Run != 0 {
		t.Fatalf("latest of no runs = %+v, %v; want runs 0, run 0", got, err)
	}
	if got, err := ReadStepLog(dir, "crf-search", "ffmpeg", 2, 64); !errors.Is(err, ErrNoProcessLog) {
		t.Fatalf("run 2 of no runs = %+v, %v; want ErrNoProcessLog", got, err)
	}
}
