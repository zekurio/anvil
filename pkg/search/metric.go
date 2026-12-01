package search

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/ffmpeg"
	"github.com/zekurio/anvil/pkg/process"
	"github.com/zekurio/anvil/pkg/video"
)

var planarFormat = regexp.MustCompile(`^(yuv(?:420|422|444)p)(?:(9|10|12|14|16)(?:le|be))?$`)

// Preserve source precision and chroma when comparing to a lower-depth or
// subsampled output. Downconverting the reference would hide that loss.
func metricPixelFormat(plan domain.EncodePlan) string {
	match := planarFormat.FindStringSubmatch(plan.InputPixelFormat)
	if match == nil {
		return "yuv444p16le"
	}
	depth := video.NormalizeBitDepth(plan.BitDepth)
	switch match[2] {
	case "9", "10":
		depth = max(depth, 10)
	case "12":
		depth = max(depth, 12)
	case "14", "16":
		depth = 16
	}
	if depth == 8 {
		return match[1]
	}
	return match[1] + strconv.Itoa(depth) + "le"
}

func metricArgs(plan domain.EncodePlan, reference, encoded, logName string) []string {
	rate := "25"
	if plan.Metric == domain.QualityMetricXPSNR {
		// ab-av1 analyses XPSNR at 60 fps by default. The xpsnr filter switches
		// to a second-order temporal difference at 32 fps and above, so using
		// the source rate here would silently shift every XPSNR target. VMAF
		// keeps ab-av1's 25 fps analysis rate.
		rate = "60"
	}
	threads := strconv.Itoa(max(plan.Threads, 1))
	// Regenerate timestamps from frame order on both inputs. eof_action=pass
	// keeps passing the encoded frames through once the reference ends, so the
	// frame counter of -progress is every frame decoded from the encode, while
	// the metric scores only the frames both inputs have. measureQuality checks
	// both counts against the reference, which catches a truncated encode and
	// an overlong one without a separate ffprobe -count_frames.
	normalize := "format=" + metricPixelFormat(plan)
	modelArg := ""
	if plan.Metric == domain.QualityMetricVMAF {
		scale, model := vmafAnalysis(plan)
		if scale != "" {
			normalize += "," + scale
		}
		if model != "" {
			modelArg = ":model=version=" + model
		}
	}
	normalize += ",settb=AVTB,setpts=N/(" + rate + "*TB)"
	refFilter := ffmpeg.ReferenceFilter(plan)
	if refFilter != "" {
		refFilter += ","
	}
	metric := "libvmaf=log_fmt=json:log_path=" + logName + ":n_threads=" + threads + modelArg
	if plan.Metric == domain.QualityMetricXPSNR {
		metric = "xpsnr=stats_file=" + logName
	}
	graph := "[0:v]" + normalize + "[dist];[1:v]" + refFilter + normalize + "[ref];[dist][ref]" + metric + ":eof_action=pass:repeatlast=0"
	// The decoders get the thread budget too; leaving them single-threaded
	// makes 4K HEVC/AV1 scoring decode-bound well before libvmaf is saturated.
	return []string{"-hide_banner", "-nostdin", "-xerror", "-nostats", "-stats_period", "5", "-progress", "pipe:1",
		"-threads", threads, "-r", rate, "-i", encoded,
		"-threads", threads, "-r", rate, "-i", reference, "-filter_complex_threads", threads,
		"-filter_complex", graph, "-an", "-sn", "-dn", "-f", "null", "-"}
}

// vmafAnalysis mirrors ab-av1's default --vmaf-scale auto and model choice so
// a VMAF target keeps the same meaning across resolutions. The default model
// upscales sub-1080p sources to 1080p; sources above 2560x1440 switch to the 4k
// model and sub-4k sources are upscaled to 3840x2160. Either side counts: a
// cropped ultrawide 4K frame (3840x1600 down to 3840x1392) is still 4K.
// Scoring at native resolution with the default model would move every
// non-1080p target.
func vmafAnalysis(plan domain.EncodePlan) (scale, model string) {
	width, height := distortedSize(plan)
	if width <= 0 || height <= 0 {
		return "", ""
	}
	if width > 2560 || height > 1440 {
		model = "vmaf_4k_v0.6.1"
		if width < 3456 && height < 1944 {
			scale = "scale=" + minimallyScale(width, height, 3840, 2160) + ":flags=bicubic"
		}
		return scale, model
	}
	if width < 1728 && height < 972 {
		scale = "scale=" + minimallyScale(width, height, 1920, 1080) + ":flags=bicubic"
	}
	return scale, model
}

// distortedSize is the resolution VMAF analyses: the encoded frame size after
// the selected crop, which is also the reference size after ReferenceFilter.
func distortedSize(plan domain.EncodePlan) (int, int) {
	if filter := ffmpeg.ReferenceFilter(plan); filter != "" {
		if crop, ok := video.ParseCropFilter(filter); ok {
			return crop.Width, crop.Height
		}
	}
	return plan.InputWidth, plan.InputHeight
}

// minimallyScale returns the single ffmpeg scale dimension that meets at least
// one target bound, preserving aspect ratio like ab-av1's minimally_scale.
// The derived side is rounded to an even size (-2): libvmaf reads 4:2:0,
// which has no odd frame sizes.
func minimallyScale(width, height, targetWidth, targetHeight int) string {
	widthFactor := float64(width) / float64(targetWidth)
	heightFactor := float64(height) / float64(targetHeight)
	if heightFactor > widthFactor {
		return "-2:" + strconv.Itoa(targetHeight)
	}
	return strconv.Itoa(targetWidth) + ":-2"
}

// metricLogName is the metric log of one encoded sample, named after it so
// that samples scored at the same time never share a log.
func metricLogName(plan domain.EncodePlan, encoded string) string {
	base := strings.TrimSuffix(filepath.Base(encoded), filepath.Ext(encoded))
	if plan.Metric == domain.QualityMetricXPSNR {
		return base + ".xpsnr.log"
	}
	return base + ".vmaf.json"
}

// measureQuality scores encoded against ref. The log is written to dir and
// removed again once read.
func measureQuality(ctx context.Context, runner process.Runner, plan domain.EncodePlan, ref sample, encoded, dir string, binary string) (score float64, err error) {
	logName := metricLogName(plan, encoded)
	path := filepath.Join(dir, logName)
	// A successful process without a new metric file must not reuse old scores.
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, fmt.Errorf("clear metric log: %w", err)
	}
	defer func() {
		if removeErr := os.Remove(path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			err = errors.Join(err, fmt.Errorf("remove metric log: %w", removeErr))
		}
	}()
	result, err := runner.Run(ctx, process.Command{Name: binary, Args: metricArgs(plan, ref.path, encoded, logName), Dir: dir, RequireFullStdout: true})
	if err != nil {
		return 0, err
	}
	frames, err := progressFrames(result.Stdout)
	if err != nil {
		return 0, err
	}
	if frames != ref.frames {
		return 0, fmt.Errorf("encoded sample has %d frames, expected %d", frames, ref.frames)
	}
	info, err := os.Stat(path)
	if err != nil {
		return 0, fmt.Errorf("stat metric log: %w", err)
	}
	if info.Size() > process.FullCaptureLimit {
		return 0, errors.New("metric log exceeds capture limit; reduce sample_duration")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, fmt.Errorf("read metric log: %w", err)
	}
	if plan.Metric == domain.QualityMetricXPSNR {
		return parseXPSNR(data, ref.frames)
	}
	return parseVMAF(data, ref.frames)
}

// progressFrames is the last frame counter of ffmpeg's -progress output.
func progressFrames(stdout []byte) (int, error) {
	frames := -1
	for line := range strings.Lines(string(stdout)) {
		value, ok := strings.CutPrefix(strings.TrimSpace(line), "frame=")
		if !ok {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || n < 0 {
			return 0, fmt.Errorf("invalid metric frame count %q", value)
		}
		frames = n
	}
	if frames < 0 {
		return 0, errors.New("metric output has no frame count")
	}
	return frames, nil
}

func parseVMAF(data []byte, frames int) (float64, error) {
	var result struct {
		Frames []json.RawMessage `json:"frames"`
		Pooled struct {
			VMAF struct {
				Mean *float64 `json:"mean"`
			} `json:"vmaf"`
		} `json:"pooled_metrics"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return 0, fmt.Errorf("parse VMAF log: %w", err)
	}
	score := result.Pooled.VMAF.Mean
	if frames <= 0 || len(result.Frames) != frames || score == nil || !finite(*score) || *score < 0 || *score > 100 {
		return 0, fmt.Errorf("invalid VMAF log: expected %d scored frames and a finite mean in [0,100]", frames)
	}
	return *score, nil
}

var xpsnrSummary = regexp.MustCompile(`(?m)^XPSNR average,\s*(\d+) frames[^\r\n]*`)
var xpsnrPlane = regexp.MustCompile(`\b[yuv]:\s*([^\s)]+)`)

func parseXPSNR(data []byte, frames int) (float64, error) {
	summary := xpsnrSummary.FindSubmatch(data)
	if len(summary) != 2 {
		return 0, errors.New("XPSNR log has no summary")
	}
	count, err := strconv.Atoi(string(summary[1]))
	if err != nil || count != frames || frames <= 0 {
		return 0, fmt.Errorf("XPSNR log frame count does not match %d reference frames", frames)
	}
	planes := xpsnrPlane.FindAllSubmatch(summary[0], -1)
	if len(planes) != 3 {
		return 0, errors.New("XPSNR log must contain all three YUV plane averages")
	}
	score := math.Inf(1)
	for _, plane := range planes {
		value, err := strconv.ParseFloat(strings.ToLower(string(plane[1])), 64)
		if err != nil || math.IsNaN(value) || math.IsInf(value, -1) {
			return 0, fmt.Errorf("invalid XPSNR plane score %q", plane[1])
		}
		score = min(score, value)
	}
	// Identical images have infinite XPSNR. All supported targets are <=100;
	// store 100 for that case so checkpoints and operator JSON remain valid.
	if math.IsInf(score, 1) {
		score = 100
	}
	return score, nil
}
