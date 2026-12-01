package search

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/ffmpeg"
	"github.com/zekurio/anvil/pkg/process"
	"github.com/zekurio/anvil/pkg/video"
)

type sampleWindow struct{ offset, duration float64 }
type sample struct {
	path   string
	bytes  int64
	frames int
}

func sampleWindows(duration float64, count int, length time.Duration) ([]sampleWindow, error) {
	if !finite(duration) || duration <= 0 {
		return nil, errors.New("search requires a finite, positive input duration")
	}
	if count < 0 || length < 0 {
		return nil, errors.New("search sample count and duration must be non-negative")
	}
	if length == 0 {
		length = 20 * time.Second
	}
	if count == 0 {
		inferred := math.Ceil(duration / (12 * 60))
		if inferred > 10000 {
			return nil, errors.New("search sample count exceeds 10000")
		}
		count = max(1, int(inferred))
	}
	seconds := length.Seconds()
	if float64(count)*seconds >= duration*0.85 {
		return []sampleWindow{{duration: duration}}, nil
	}
	// Guard absurd configurations before allocating or creating scratch files.
	if count > 10000 {
		return nil, errors.New("search sample count exceeds 10000")
	}
	windows := make([]sampleWindow, count)
	for i := range windows {
		windows[i] = sampleWindow{offset: (float64(i)+0.5)*duration/float64(count) - seconds/2, duration: seconds}
	}
	return windows, nil
}

func copySampleArgs(plan domain.EncodePlan, window sampleWindow, output string) []string {
	// Copy from a seekable keyframe, retaining compressed bytes for the savings
	// estimate. Clips may include keyframe preroll and partial GOPs; reference
	// counting, candidate encoding, and scoring must use the same decoder.
	// No -xerror here: seeking into an open GOP — x265's default — leaves the
	// leading B-frames with non-monotonic DTS, and the CLI must stay free to
	// fix those up instead of aborting. Frame counts are verified separately,
	// and the sample encode that follows still runs with -xerror.
	return []string{"-hide_banner", "-nostdin", "-n", "-ss", seconds(window.offset), "-i", plan.InputPath,
		"-t", seconds(window.duration), "-map", "0:" + strconv.Itoa(plan.VideoStreamIndex), "-c:v", "copy",
		"-an", "-sn", "-dn", "-map_metadata", "-1", "-map_chapters", "-1", "-avoid_negative_ts", "make_zero", "-f", "matroska", output}
}

// prepareSamples cuts and frame-counts the reference windows, a few at a
// time. Cutting copies packets and is bound by I/O; the frame count decodes
// and shares the thread budget.
func prepareSamples(ctx context.Context, runner process.Runner, plan domain.EncodePlan, windows []sampleWindow, dir string, bin tools) ([]sample, error) {
	threads := max(plan.Threads, 1)
	workers := min(len(windows), max(min(threads, 4), 1))
	probeThreads := max(threads/max(workers, 1), 1)
	samples := make([]sample, len(windows))
	progress := newSampleProgress(ctx, len(windows), "cutting")
	g, gctx := newGroup(ctx)
	next := indexes(len(windows))
	for range workers {
		g.Go(func() error {
			for i := range next {
				if err := gctx.Err(); err != nil {
					return err
				}
				window := windows[i]
				path := filepath.Join(dir, fmt.Sprintf("reference-%d.mkv", i))
				if _, err := runner.Run(gctx, process.Command{Name: bin.ffmpegName(), Args: copySampleArgs(plan, window, path)}); err != nil {
					return fmt.Errorf("extract search sample %d at %.3fs: %w", i+1, window.offset, err)
				}
				frames, err := sampleFrames(gctx, runner, bin.ffprobeName(), path, probeThreads)
				if err != nil {
					return fmt.Errorf("inspect reference sample %d: %w", i+1, err)
				}
				info, err := os.Stat(path)
				if err != nil {
					return fmt.Errorf("stat reference sample: %w", err)
				}
				if info.Size() <= 0 {
					return errors.New("reference sample is empty")
				}
				samples[i] = sample{path: path, bytes: info.Size(), frames: frames}
				progress.done(ctx)
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return samples, nil
}

// measurement is one sample encoded at one CRF.
type measurement struct {
	score                    float64
	inputBytes, encodedBytes int64
}

func measureCandidate(ctx context.Context, runner process.Runner, plan domain.EncodePlan, samples []sample, dir string, crf int, bin tools) (domain.SearchCandidate, error) {
	measured, err := measureSamples(ctx, runner, plan, samples, dir, crf, bin)
	if err != nil {
		return domain.SearchCandidate{}, err
	}
	return combine(measured), nil
}

// combine makes one candidate of a CRF's sample measurements: the mean
// score, and the encoded size of all samples against their references.
// evaluate in search.go stamps the CRF on it.
func combine(measured []measurement) domain.SearchCandidate {
	var candidate domain.SearchCandidate
	var inputBytes, encodedBytes int64
	for _, m := range measured {
		candidate.Score += m.score / float64(len(measured))
		inputBytes += m.inputBytes
		encodedBytes += m.encodedBytes
	}
	candidate.EncodedPercent = 100 * float64(encodedBytes) / float64(inputBytes)
	return candidate
}

// screenSamples measures every sample at the highest CRF, the value the
// search tries first, and keeps the keep lowest scorers. The search measures
// only those from then on, and takes the returned candidate, the kept
// samples at that CRF, as its first trial instead of encoding them again.
// Lowest quality makes the differences between samples largest, which is
// what makes the highest CRF the one to rank them at.
func screenSamples(ctx context.Context, runner process.Runner, plan domain.EncodePlan, samples []sample, dir string, keep int, bin tools) ([]sample, domain.SampleScreening, domain.SearchCandidate, error) {
	screening := domain.SampleScreening{CRF: plan.CRFMax}
	measured, err := measureSamples(ctx, runner, plan, samples, dir, plan.CRFMax, bin)
	if err != nil {
		return nil, screening, domain.SearchCandidate{}, err
	}
	screening.Kept = hardestSamples(measured, keep)
	screening.Scores = make([]float64, len(measured))
	for i, m := range measured {
		screening.Scores[i] = m.score
	}
	keptSamples := make([]sample, 0, len(screening.Kept))
	keptMeasured := make([]measurement, 0, len(screening.Kept))
	for _, i := range screening.Kept {
		keptSamples = append(keptSamples, samples[i])
		keptMeasured = append(keptMeasured, measured[i])
	}
	return keptSamples, screening, combine(keptMeasured), nil
}

// hardestSamples returns the indexes of the keep lowest-scoring samples in
// timeline order. Of two equal scores the sample that compressed worse is the
// harder one, then the earlier one.
func hardestSamples(measured []measurement, keep int) []int {
	ratio := func(m measurement) float64 { return float64(m.encodedBytes) / float64(m.inputBytes) }
	order := make([]int, len(measured))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		return cmp.Or(cmp.Compare(measured[a].score, measured[b].score), cmp.Compare(ratio(measured[b]), ratio(measured[a])))
	})
	kept := order[:min(keep, len(order))]
	slices.Sort(kept)
	return kept
}

// screeningSummary is the RawOutput line of a screening, numbering samples
// from 1 as the progress messages do.
func screeningSummary(metric domain.QualityMetric, screening domain.SampleScreening) string {
	scores := make([]string, len(screening.Scores))
	for i, score := range screening.Scores {
		scores[i] = strconv.FormatFloat(score, 'f', 4, 64)
	}
	kept := make([]string, len(screening.Kept))
	for i, index := range screening.Kept {
		kept[i] = strconv.Itoa(index + 1)
	}
	return fmt.Sprintf("screen crf %d %s %s kept samples %s\n", screening.CRF, metric, strings.Join(scores, " "), strings.Join(kept, " "))
}

// sampleBudget says how many sample encodes and metric runs measureSamples
// keeps going at once, and with how many threads each.
type sampleBudget struct {
	encoders, encodeThreads int
	scorers, scoreThreads   int
	// overlap scores finished samples while others still encode. Only a
	// hardware encode leaves the CPU free for that; a software encode
	// already has the whole thread budget, so scoring waits for the encodes.
	overlap bool
}

// measureBudget splits the job's thread budget across n samples.
//
// A software encoder gets the whole budget, so encodes and scores take turns
// and no more than plan.Threads threads are busy at any time. Below 8 threads
// one encode has them all, because SVT-AV1 and x265 scale poorly when starved.
// From 8 threads samples encode side by side with about 4 threads each, or 8
// above 1080p, at most 4 (2 above 1080p) at a time to bound memory.
//
// A hardware encoder runs on the GPU, one sample at a time. With more than
// one sample, CPU scoring overlaps with the next GPU encode and shares the
// job's thread budget with its software decoder, reserving up to a quarter of
// the threads (capped at 4) for decoding and giving the rest to scoring.
//
// xpsnr runs on one thread whatever it is given, so up to one sample per
// scoring thread runs at once. libvmaf scales with its own threads; from 8
// scoring threads it runs on about 4 threads per sample.
func measureBudget(plan domain.EncodePlan, n int) sampleBudget {
	threads, n := max(plan.Threads, 1), max(n, 1)
	budget := sampleBudget{encoders: 1, encodeThreads: threads, scorers: 1, scoreThreads: threads}
	scoreBudget := threads
	if hardwareEncoder(plan) {
		if n > 1 {
			budget.overlap = true
			if threads >= 2 {
				budget.encodeThreads = min(max(threads/4, 1), 4)
				scoreBudget = threads - budget.encodeThreads
			}
		}
	} else if threads >= 8 && n > 1 {
		perEncode, limit := 4, 4
		if width, height := distortedSize(plan); width > 1920 || height > 1080 {
			perEncode, limit = 8, 2
		}
		budget.encoders = min(n, limit, max(threads/perEncode, 1))
		budget.encodeThreads = threads / budget.encoders
	}
	switch {
	case plan.Metric == domain.QualityMetricXPSNR:
		budget.scorers = min(n, scoreBudget)
	case scoreBudget >= 8:
		budget.scorers = min(n, scoreBudget/4)
	}
	budget.scoreThreads = scoreBudget / budget.scorers
	return budget
}

// hardwareEncoder reports whether the sample encodes run on a GPU.
func hardwareEncoder(plan domain.EncodePlan) bool {
	if video.ResolveAccelerator(plan.Accelerator) != video.AcceleratorSoftware {
		return true
	}
	encoder, ok := video.EncoderByName(plan.VideoCodec)
	return ok && encoder.Backend != video.AcceleratorSoftware
}

// measureSamples encodes and scores every sample at crf. The returned
// measurements are in sample order whatever order the processes finish in.
// The first failure cancels the processes still running, and the candidates
// it leaves behind are removed.
func measureSamples(ctx context.Context, runner process.Runner, plan domain.EncodePlan, samples []sample, dir string, crf int, bin tools) (measured []measurement, err error) {
	budget := measureBudget(plan, len(samples))
	measured = make([]measurement, len(samples))
	encodedPath := func(i int) string { return filepath.Join(dir, fmt.Sprintf("candidate-%d-%d.mkv", crf, i)) }
	defer func() {
		if err == nil {
			return
		}
		for i := range samples {
			if removeErr := os.Remove(encodedPath(i)); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				err = errors.Join(err, fmt.Errorf("remove encoded sample: %w", removeErr))
			}
		}
	}()
	// How many qualities the search will try is not known until it ends, so there is no total.
	progress := newSampleProgress(ctx, len(samples), fmt.Sprintf("quality %d", crf))
	g, gctx := newGroup(ctx)
	next := indexes(len(samples))
	// Buffered for every sample, so an encoder never waits on a scorer.
	encoded := make(chan int, len(samples))
	var encoding sync.WaitGroup
	for range budget.encoders {
		encoding.Add(1)
		g.Go(func() error {
			defer encoding.Done()
			for i := range next {
				if err := gctx.Err(); err != nil {
					return err
				}
				samplePlan := plan
				samplePlan.InputPath, samplePlan.OutputPath, samplePlan.CRF = samples[i].path, encodedPath(i), crf
				samplePlan.Threads = budget.encodeThreads
				if _, err := runner.Run(gctx, process.Command{Name: bin.ffmpegName(), Args: ffmpeg.SampleArgs(samplePlan)}); err != nil {
					return fmt.Errorf("encode sample %d at CRF %d: %w", i+1, crf, err)
				}
				encoded <- i
			}
			return nil
		})
	}
	score := func() error {
		for i := range encoded {
			if err := gctx.Err(); err != nil {
				return err
			}
			path := encodedPath(i)
			info, err := os.Stat(path)
			if err != nil {
				return fmt.Errorf("stat encoded sample: %w", err)
			}
			if info.Size() <= 0 {
				return errors.New("encoded sample is empty")
			}
			scorePlan := plan
			scorePlan.Threads = budget.scoreThreads
			value, err := measureQuality(gctx, runner, scorePlan, samples[i], path, dir, bin.ffmpegName())
			if err != nil {
				return fmt.Errorf("score sample %d at CRF %d: %w", i+1, crf, err)
			}
			if err := os.Remove(path); err != nil {
				return fmt.Errorf("remove encoded sample: %w", err)
			}
			measured[i] = measurement{score: value, inputBytes: samples[i].bytes, encodedBytes: info.Size()}
			progress.done(ctx)
		}
		return nil
	}
	if budget.overlap {
		g.Go(func() error {
			encoding.Wait()
			close(encoded)
			return nil
		})
	} else {
		encoding.Wait()
		close(encoded)
		if err := gctx.Err(); err != nil {
			if waitErr := g.Wait(); waitErr != nil {
				return nil, waitErr
			}
			return nil, err
		}
	}
	for range budget.scorers {
		g.Go(score)
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return measured, nil
}

// indexes returns a closed channel holding 0 through n-1: the work queue the
// workers of a group drain.
func indexes(n int) <-chan int {
	next := make(chan int, n)
	for i := range n {
		next <- i
	}
	close(next)
	return next
}

// group runs functions concurrently. The first error cancels the context the
// others run under, and Wait returns that error once all have returned.
type group struct {
	wg     sync.WaitGroup
	cancel context.CancelFunc
	once   sync.Once
	err    error
}

func newGroup(ctx context.Context) (*group, context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	return &group{cancel: cancel}, ctx
}

func (g *group) Go(fn func() error) {
	g.wg.Go(func() {
		if err := fn(); err != nil {
			g.once.Do(func() {
				g.err = err
				g.cancel()
			})
		}
	})
}

func (g *group) Wait() error {
	g.wg.Wait()
	g.cancel()
	return g.err
}

// sampleProgress reports how many of a step's samples are finished. Samples
// finish concurrently, so the count is kept under a lock and reported in
// order.
type sampleProgress struct {
	label    string
	total    int
	mu       sync.Mutex
	finished int
}

func newSampleProgress(ctx context.Context, total int, label string) *sampleProgress {
	p := &sampleProgress{label: label, total: total}
	p.report(ctx)
	return p
}

func (p *sampleProgress) done(ctx context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.finished++
	p.report(ctx)
}

func (p *sampleProgress) report(ctx context.Context) {
	process.ReportProgress(ctx, process.StepProgress{Detail: fmt.Sprintf("%s, %d of %d samples done", p.label, p.finished, p.total)})
}

func sampleFrameArgs(path string, threads int) []string {
	return []string{"-v", "error", "-threads", strconv.Itoa(max(threads, 1)), "-select_streams", "v:0", "-count_frames", "-show_entries", "stream=nb_read_frames", "-of", "json", path}
}

func sampleFrames(ctx context.Context, runner process.Runner, binary string, path string, threads int) (int, error) {
	result, err := runner.Run(ctx, process.Command{Name: binary, Args: sampleFrameArgs(path, threads), RequireFullStdout: true})
	if err != nil {
		return 0, err
	}
	// Decoders log recoverable errors — h264 reports "mmco: unref short failure"
	// on open-GOP clips — while still decoding every frame, so the exit status
	// and the frame count below decide whether the sample is usable.
	var data struct {
		Streams []struct {
			Frames string `json:"nb_read_frames"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(result.Stdout, &data); err != nil {
		return 0, fmt.Errorf("parse sample frame count: %w", err)
	}
	if len(data.Streams) != 1 {
		return 0, errors.New("sample must contain one video stream")
	}
	frames, err := strconv.Atoi(data.Streams[0].Frames)
	if err != nil || frames <= 0 {
		return 0, fmt.Errorf("invalid sample frame count %q", data.Streams[0].Frames)
	}
	return frames, nil
}
func seconds(value float64) string { return strconv.FormatFloat(value, 'f', 6, 64) }
