package staging

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ProcessLogRoot reports where per-attempt process logs live inside a daemon
// temp dir: one directory per job, named by the job's slug.
func ProcessLogRoot(tempDir string) string {
	return filepath.Join(tempDir, "process-logs")
}

// ProcessLogDir is the directory one attempt writes its process logs to.
// label is the job's slug, or "job-<id>" for a job without one.
func ProcessLogDir(tempDir, label string, attempt int) string {
	return filepath.Join(ProcessLogRoot(tempDir), label, fmt.Sprintf("attempt-%d", attempt))
}

// ProcessLogBase is the file name, without its ".stdout.log" or ".stderr.log"
// ending, of the logs of the nth run (from 1) of one program in one step.
func ProcessLogBase(step, program string, n int) string {
	base := sanitizeLogName(step) + "-" + sanitizeLogName(program)
	if n <= 1 {
		return base
	}
	return base + "-" + strconv.Itoa(n)
}

const (
	stdoutLogSuffix = ".stdout.log"
	stderrLogSuffix = ".stderr.log"
)

// ProcessLogPaths are the two files ProcessLogBase names inside dir.
func ProcessLogPaths(dir, base string) (stdout, stderr string) {
	return filepath.Join(dir, base+stdoutLogSuffix), filepath.Join(dir, base+stderrLogSuffix)
}

// ErrNoProcessLog reports a run that wrote no log, or whose log is gone.
var ErrNoProcessLog = errors.New("process log not found")

// LogTail is the end of one log file.
type LogTail struct {
	SizeBytes int64
	Text      string
	// Truncated says Text starts after the beginning of the file.
	Truncated bool
}

// StepLog is the output of one run of a step's program.
type StepLog struct {
	// Runs is how many runs of the step have a log; 0 when there is none.
	Runs int
	// Run is the one read, counted from 1.
	Run    int
	Stdout LogTail
	Stderr LogTail
}

// ReadStepLog reads the end of the logs one run of program wrote during
// step, at most limit bytes of each stream. run counts from 1, and 0 means
// the latest, which is the one still being written while the step runs.
//
// The step only selects among the files the directory already holds: it is
// compared with their names and never becomes part of a path.
func ReadStepLog(dir, step, program string, run int, limit int64) (StepLog, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return StepLog{}, nil
	}
	if err != nil {
		return StepLog{}, fmt.Errorf("list process logs: %w", err)
	}
	first := ProcessLogBase(step, program, 1)
	found := make(map[int]string)
	latest := 0
	for _, entry := range entries {
		base, isLog := strings.CutSuffix(entry.Name(), stderrLogSuffix)
		if !isLog || !entry.Type().IsRegular() {
			continue
		}
		n := 1
		if base != first {
			number, numbered := strings.CutPrefix(base, first+"-")
			if n, err = strconv.Atoi(number); !numbered || err != nil || n < 2 || ProcessLogBase(step, program, n) != base {
				continue
			}
		}
		found[n] = base
		latest = max(latest, n)
	}
	log := StepLog{Runs: len(found), Run: run}
	if len(found) == 0 {
		// Asking for the latest of no runs is an empty answer; asking for
		// one that does not exist is the same refusal as for a run past the
		// last one.
		if run > 0 {
			return StepLog{}, ErrNoProcessLog
		}
		return StepLog{}, nil
	}
	if run == 0 {
		log.Run = latest
	}
	base, ok := found[log.Run]
	if !ok {
		return log, ErrNoProcessLog
	}
	stdout, stderr := ProcessLogPaths(dir, base)
	if log.Stdout, err = readTail(stdout, limit); err != nil {
		return log, err
	}
	if log.Stderr, err = readTail(stderr, limit); err != nil {
		return log, err
	}
	return log, nil
}

func readTail(path string, limit int64) (tail LogTail, err error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return tail, nil
	}
	if err != nil {
		return tail, fmt.Errorf("open process log: %w", err)
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	info, err := file.Stat()
	if err != nil {
		return tail, fmt.Errorf("stat process log: %w", err)
	}
	if !info.Mode().IsRegular() {
		return tail, ErrNoProcessLog
	}
	tail.SizeBytes = info.Size()
	start := max(tail.SizeBytes-limit, 0)
	data := make([]byte, tail.SizeBytes-start)
	n, err := file.ReadAt(data, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return tail, fmt.Errorf("read process log: %w", err)
	}
	data = data[:n]
	if start > 0 {
		tail.Truncated = true
		// Start at a whole line, which is also a whole character.
		if index := bytes.IndexAny(data, "\r\n"); index >= 0 {
			data = data[index+1:]
		}
	}
	tail.Text = strings.ToValidUTF8(string(data), "�")
	return tail, nil
}

func sanitizeLogName(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "process"
	}
	var b strings.Builder
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r + ('a' - 'A'))
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	cleaned := strings.Trim(b.String(), "-")
	if cleaned == "" {
		return "process"
	}
	return cleaned
}
