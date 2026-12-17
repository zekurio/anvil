package validate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"strings"

	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/marker"
	"github.com/zekurio/anvil/pkg/pipeline"
	"github.com/zekurio/anvil/pkg/probe"
	videocodec "github.com/zekurio/anvil/pkg/video"
)

const defaultDurationToleranceSeconds = 2

var ErrValidationFailed = errors.New("validation failed")

// ErrOutputMissing reports that the encode artifact does not exist. Unlike
// quality findings it is not observational: nothing can be published.
var ErrOutputMissing = errors.New("encode artifact missing")

// ErrOutputUnusable reports an artifact that exists but cannot be what the
// encode produced: no path, empty, or a container ffprobe cannot read.
// Publishing it would replace the source with a broken file.
var ErrOutputUnusable = errors.New("encode artifact unusable")

type Prober interface {
	Probe(ctx context.Context, path string) (domain.ProbeResult, error)
}

type Validator struct {
	Prober                   Prober
	DurationToleranceSeconds float64
}

type Request struct {
	SourceProbe *domain.ProbeResult
	SourcePath  string
	OutputPath  string
	Profile     domain.Profile
	EncodePlan  *domain.EncodePlan
	Audio       *domain.AudioSelection
	Subtitles   *domain.SubtitleSelection
}

func RequestFromJob(job *pipeline.JobContext) Request {
	if job == nil {
		return Request{}
	}
	return Request{
		SourceProbe: job.Probe,
		SourcePath:  job.InputPath,
		OutputPath:  job.OutputPath,
		Profile:     job.Profile,
		EncodePlan:  job.EncodePlan,
		Audio:       job.Audio,
		Subtitles:   job.Subtitles,
	}
}

func (v Validator) Validate(ctx context.Context, request Request) (domain.ValidationResult, error) {
	result := domain.ValidationResult{OK: true}
	if request.SourceProbe == nil {
		addError(&result, "source probe is unavailable; cannot validate duration or stream counts")
	} else {
		result.SourceDurationSeconds = request.SourceProbe.DurationSeconds
	}
	if request.EncodePlan == nil {
		addError(&result, "encode plan is unavailable; cannot validate encode intent")
	}

	outputPath := strings.TrimSpace(request.OutputPath)
	if outputPath == "" {
		addError(&result, "output path is required")
		return result, fmt.Errorf("validate output: %w: no output path", ErrOutputUnusable)
	}
	info, err := os.Stat(outputPath)
	if errors.Is(err, os.ErrNotExist) {
		addError(&result, fmt.Sprintf("output stat failed: %v", err))
		return result, fmt.Errorf("validate output: %w: %w", ErrOutputMissing, err)
	}
	if err != nil {
		addError(&result, fmt.Sprintf("output stat failed: %v", err))
		return result, fmt.Errorf("validate output: %w: %w", ErrOutputUnusable, err)
	}
	result.OutputSizeBytes = info.Size()
	if !info.Mode().IsRegular() {
		addError(&result, "output is not a regular file")
		return result, fmt.Errorf("validate output %s: %w: not a regular file", outputPath, ErrOutputUnusable)
	}
	if info.Size() <= 0 {
		addError(&result, "output file is empty")
		return result, fmt.Errorf("validate output %s: %w: the file is empty", outputPath, ErrOutputUnusable)
	}
	result.SourceSizeBytes = sourceSize(request)

	prober := v.Prober
	if prober == nil {
		prober = probe.FFProbe{}
	}
	outputProbe, err := prober.Probe(ctx, outputPath)
	if err != nil {
		addError(&result, fmt.Sprintf("output probe failed: %v", err))
		// A canceled probe says nothing about the file; keep it a plain
		// cancellation so the attempt is not blamed on the artifact.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return result, fmt.Errorf("validate output probe: %w", errors.Join(ctxErr, err))
		}
		return result, fmt.Errorf("validate output probe: %w: %w", ErrOutputUnusable, err)
	}
	result.OutputDurationSeconds = outputProbe.DurationSeconds

	v.validateDuration(request, outputProbe, &result)
	validateVideo(request, outputProbe, &result)
	validateMarker(outputProbe, &result)
	validateAudio(request, outputProbe, &result)
	validateSubtitles(request, outputProbe, &result)
	validateHDR(request, outputProbe, &result)
	computeSizeMetrics(&result)

	if !result.OK {
		return result, ErrValidationFailed
	}
	return result, nil
}

func (v Validator) validateDuration(request Request, outputProbe domain.ProbeResult, result *domain.ValidationResult) {
	if request.SourceProbe == nil {
		return
	}
	sourceDuration := request.SourceProbe.DurationSeconds
	outputDuration := outputProbe.DurationSeconds
	if sourceDuration <= 0 || outputDuration <= 0 {
		return
	}
	tolerance := v.DurationToleranceSeconds
	if tolerance <= 0 {
		tolerance = request.Profile.Validation.DurationToleranceSeconds
	}
	if tolerance <= 0 {
		tolerance = defaultDurationToleranceSeconds
	}
	if math.Abs(sourceDuration-outputDuration) > tolerance {
		addError(result, fmt.Sprintf("output duration %.3fs differs from source %.3fs by more than %.3fs", outputDuration, sourceDuration, tolerance))
	}
}

func validateVideo(request Request, outputProbe domain.ProbeResult, result *domain.ValidationResult) {
	result.OutputVideoStreamCount = countStreams(outputProbe.Streams, "video")
	outputVideo, ok := domain.PrimaryVideoStream(outputProbe.Streams)
	if !ok {
		addError(result, "output has no primary video stream")
		return
	}

	result.OutputVideoCodec = outputVideo.Codec
	result.OutputVideoPixelFormat = outputVideo.PixelFormat

	expectedCodec, codecOK := expectedVideoCodec(request)
	result.ExpectedVideoCodec = expectedCodec
	if !codecOK {
		addError(result, "source video stream is unavailable for video-copy validation")
	} else if expectedCodec != "" && normalizeCodec(outputVideo.Codec) != expectedCodec {
		addError(result, fmt.Sprintf("output video codec %q does not match expected %q", outputVideo.Codec, expectedCodec))
	}

	if videoCopy(request) {
		return
	}
	expectedPixelFormat := expectedVideoPixelFormat(request)
	result.ExpectedVideoPixelFormat = expectedPixelFormat
	if expectedPixelFormat == "" {
		return
	}
	if strings.TrimSpace(outputVideo.PixelFormat) == "" {
		addError(result, fmt.Sprintf("output video pixel format is unavailable; expected %q", expectedPixelFormat))
		return
	}
	if !strings.EqualFold(strings.TrimSpace(outputVideo.PixelFormat), expectedPixelFormat) {
		addError(result, fmt.Sprintf("output video pixel format %q does not match expected %q", outputVideo.PixelFormat, expectedPixelFormat))
	}
}

func validateMarker(outputProbe domain.ProbeResult, result *domain.ValidationResult) {
	processed := marker.Processed(outputProbe)
	result.AnvilProcessedMarkerPresent = processed
	if !processed {
		addError(result, "output Anvil processed marker is missing or not truthy on the video stream")
	}
}

func validateAudio(request Request, outputProbe domain.ProbeResult, result *domain.ValidationResult) {
	if request.SourceProbe != nil {
		result.SourceAudioStreamCount = countStreams(request.SourceProbe.Streams, "audio")
	}
	result.OutputAudioStreamCount = countStreams(outputProbe.Streams, "audio")
	expected, ok := expectedAudioStreamCount(request, result.SourceAudioStreamCount)
	if !ok {
		return
	}
	result.ExpectedAudioStreamCount = expected
	if result.OutputAudioStreamCount != expected {
		addError(result, fmt.Sprintf("output audio stream count %d does not match expected %d", result.OutputAudioStreamCount, expected))
		return
	}
	validateEncodedAudio(request, outputProbe, result)
}

// validateEncodedAudio checks every re-encoded track against the codec and
// channel count its plan asked for. Output audio streams are written in plan
// order, so they pair with the plan by position; copied tracks cannot change
// and are not checked.
func validateEncodedAudio(request Request, outputProbe domain.ProbeResult, result *domain.ValidationResult) {
	plan := request.EncodePlan
	if plan == nil || !plan.AudioSelectionApplied {
		return
	}
	var outputs []domain.MediaStream
	for _, stream := range outputProbe.Streams {
		if stream.Type == "audio" {
			outputs = append(outputs, stream)
		}
	}
	for position, index := range plan.AudioStreamIndexes {
		for _, track := range plan.AudioTracks {
			if track.StreamIndex != index || track.Action != domain.AudioTrackEncode {
				continue
			}
			output := outputs[position]
			if strings.ToLower(strings.TrimSpace(output.Codec)) != track.Codec {
				addError(result, fmt.Sprintf("output audio track %d (source stream %d) codec %q does not match expected %q", position, index, output.Codec, track.Codec))
			}
			if output.Channels != track.Channels {
				addError(result, fmt.Sprintf("output audio track %d (source stream %d) has %d channels, expected %d", position, index, output.Channels, track.Channels))
			}
			break
		}
	}
}

func validateSubtitles(request Request, outputProbe domain.ProbeResult, result *domain.ValidationResult) {
	if request.SourceProbe != nil {
		result.SourceSubtitleStreamCount = countStreams(request.SourceProbe.Streams, "subtitle")
	}
	result.OutputSubtitleStreamCount = countStreams(outputProbe.Streams, "subtitle")
	expected, ok := expectedSubtitleStreamCount(request, result.SourceSubtitleStreamCount)
	if !ok {
		return
	}
	result.ExpectedSubtitleStreamCount = expected
	if result.OutputSubtitleStreamCount != expected {
		addError(result, fmt.Sprintf("output subtitle stream count %d does not match expected %d", result.OutputSubtitleStreamCount, expected))
	}
	if request.EncodePlan == nil {
		return
	}
	// A subtitle file counts as embedded once the output shows the track
	// that names it. Only then may the publish step delete the file.
	held := make(map[string]bool)
	for _, stream := range outputProbe.Streams {
		if slot, hash, ok := marker.SubtitleFile(stream); ok {
			held[marker.SubtitleFileMark(slot, hash)] = true
		}
	}
	for _, file := range request.EncodePlan.SubtitleFiles {
		mark := marker.SubtitleFileMark(file.Slot, file.Hash)
		if !held[mark] {
			addError(result, fmt.Sprintf("output holds no subtitle track for the file %q", file.Name))
			continue
		}
		result.EmbeddedSubtitleFiles = append(result.EmbeddedSubtitleFiles, mark)
	}
}

func validateHDR(request Request, outputProbe domain.ProbeResult, result *domain.ValidationResult) {
	if request.SourceProbe == nil {
		return
	}
	sourceVideo, sourceOK := domain.PrimaryVideoStream(request.SourceProbe.Streams)
	outputVideo, outputOK := domain.PrimaryVideoStream(outputProbe.Streams)
	if !sourceOK || !outputOK {
		return
	}
	result.SourceHDRColorTransfer = sourceVideo.ColorTransfer
	result.OutputHDRColorTransfer = outputVideo.ColorTransfer
	result.SourceHDRColorPrimaries = sourceVideo.ColorPrimaries
	result.OutputHDRColorPrimaries = outputVideo.ColorPrimaries

	for _, field := range []struct {
		name   string
		source string
		output string
	}{
		{name: "color transfer", source: sourceVideo.ColorTransfer, output: outputVideo.ColorTransfer},
		{name: "color primaries", source: sourceVideo.ColorPrimaries, output: outputVideo.ColorPrimaries},
		{name: "color space", source: sourceVideo.ColorSpace, output: outputVideo.ColorSpace},
	} {
		if strings.TrimSpace(field.source) == "" {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(field.source), strings.TrimSpace(field.output)) {
			addError(result, fmt.Sprintf("output HDR %s %q does not match source %q", field.name, field.output, field.source))
		}
	}
	// Players tone map HDR10 with the static metadata, so losing it changes
	// how the output looks even when the color tags match.
	if sourceVideo.MasteringDisplay && !outputVideo.MasteringDisplay {
		addError(result, "output lost the source's HDR10 mastering display metadata")
	}
	if sourceVideo.ContentLightLevel && !outputVideo.ContentLightLevel {
		addError(result, "output lost the source's HDR10 content light level metadata")
	}
	validateDolbyVision(request, sourceVideo, outputVideo, result)
}

// validateDolbyVision checks the Dolby Vision outcome the plan chose: copied
// video keeps the RPU, and a re-encode keeps only a base layer that plays on
// its own.
func validateDolbyVision(request Request, sourceVideo, outputVideo domain.MediaStream, result *domain.ValidationResult) {
	if sourceVideo.DolbyVision != nil {
		result.SourceDolbyVision = sourceVideo.DolbyVision.String()
	}
	if outputVideo.DolbyVision != nil {
		result.OutputDolbyVision = outputVideo.DolbyVision.String()
	}
	source := sourceVideo.DolbyVision
	if source == nil {
		return
	}
	if videoCopy(request) {
		if source.RPU && (outputVideo.DolbyVision == nil || !outputVideo.DolbyVision.RPU) {
			addError(result, fmt.Sprintf("copied video lost the source's Dolby Vision %s RPU", source))
		}
		return
	}
	if !source.CompatibleBaseLayer() {
		addError(result, fmt.Sprintf("re-encoded Dolby Vision %s without its RPU; the base layer shows wrong colors on its own", source))
	}
}

func computeSizeMetrics(result *domain.ValidationResult) {
	if result.SourceSizeBytes <= 0 {
		return
	}
	result.SizeSavingsBytes = result.SourceSizeBytes - result.OutputSizeBytes
	result.SizeSavingsPercent = float64(result.SizeSavingsBytes) / float64(result.SourceSizeBytes) * 100
}

func sourceSize(request Request) int64 {
	if request.SourceProbe != nil && request.SourceProbe.SizeBytes > 0 {
		return request.SourceProbe.SizeBytes
	}
	sourcePath := strings.TrimSpace(request.SourcePath)
	if sourcePath == "" {
		return 0
	}
	info, err := os.Stat(sourcePath)
	if err != nil {
		return 0
	}
	if info.Size() <= 0 {
		return 0
	}
	return info.Size()
}

func expectedVideoCodec(request Request) (string, bool) {
	if videoCopy(request) {
		if request.SourceProbe == nil {
			return "", false
		}
		sourceVideo, ok := domain.PrimaryVideoStream(request.SourceProbe.Streams)
		if !ok {
			return "", false
		}
		return normalizeCodec(sourceVideo.Codec), true
	}
	codec := ""
	if request.EncodePlan != nil {
		codec = request.EncodePlan.VideoCodec
	}
	if strings.TrimSpace(codec) == "" {
		codec = request.Profile.Video.Codec
	}
	if strings.TrimSpace(codec) == "" {
		codec = "av1"
	}
	return encodeIntentCodec(codec), true
}

func expectedVideoPixelFormat(request Request) string {
	pixelFormat := ""
	if request.EncodePlan != nil {
		pixelFormat = request.EncodePlan.PixelFormat
	}
	if strings.TrimSpace(pixelFormat) == "" {
		pixelFormat = videocodec.SoftwarePixelFormat(request.Profile.Video.BitDepth)
	}
	return strings.TrimSpace(pixelFormat)
}

func expectedAudioStreamCount(request Request, sourceAudioCount int) (int, bool) {
	if request.EncodePlan != nil && request.EncodePlan.AudioSelectionApplied {
		return len(request.EncodePlan.AudioStreamIndexes), true
	}
	if request.EncodePlan == nil && request.Audio != nil {
		return len(request.Audio.StreamIndexes), true
	}
	if request.SourceProbe != nil {
		return sourceAudioCount, true
	}
	return 0, false
}

func expectedSubtitleStreamCount(request Request, sourceSubtitleCount int) (int, bool) {
	if request.EncodePlan != nil && request.EncodePlan.SubtitleSelectionApplied {
		return len(request.EncodePlan.SubtitleStreamIndexes) + len(request.EncodePlan.SubtitleFiles), true
	}
	if request.EncodePlan == nil && request.Subtitles != nil {
		return len(request.Subtitles.StreamIndexes) + len(request.Subtitles.Files), true
	}
	if request.SourceProbe != nil {
		return sourceSubtitleCount, true
	}
	return 0, false
}

func videoCopy(request Request) bool {
	return request.EncodePlan != nil && request.EncodePlan.VideoCopy
}

func encodeIntentCodec(codec string) string {
	return videocodec.CanonicalCodec(codec)
}

func normalizeCodec(codec string) string {
	codec = strings.ToLower(strings.TrimSpace(codec))
	codec = strings.ReplaceAll(codec, "_", "-")
	return codec
}

func countStreams(streams []domain.MediaStream, streamType string) int {
	count := 0
	for _, stream := range streams {
		if stream.Type == streamType {
			count++
		}
	}
	return count
}

func addError(result *domain.ValidationResult, message string) {
	result.OK = false
	result.Errors = append(result.Errors, message)
}

type Block struct {
	Validator Validator
}

func (Block) Name() string {
	return "validate"
}

func (b Block) Run(ctx context.Context, job *pipeline.JobContext) error {
	result, err := b.Validator.Validate(ctx, RequestFromJob(job))
	job.Validation = &result
	// Quality findings are observational. Anything else is not a finding: an
	// artifact that is missing, empty, or unreadable, or a canceled check,
	// must fail the attempt here, before publish can replace the source.
	if ctxErr := ctx.Err(); ctxErr != nil {
		if err != nil && !errors.Is(err, ErrValidationFailed) {
			return err
		}
		return fmt.Errorf("validate: %w", ctxErr)
	}
	if err != nil && !errors.Is(err, ErrValidationFailed) {
		return err
	}
	if err != nil {
		slog.Warn("validation observations recorded; accepting encode authority", "error", err, "errors", result.Errors)
	}
	return nil
}
