package ffmpeg

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/language"
	"github.com/zekurio/anvil/pkg/marker"
	"github.com/zekurio/anvil/pkg/pipeline"
	"github.com/zekurio/anvil/pkg/process"
	"github.com/zekurio/anvil/pkg/replace"
	videocodec "github.com/zekurio/anvil/pkg/video"
)

type Encoder struct {
	Runner process.Runner
	Binary string
}

func (e Encoder) Encode(ctx context.Context, plan domain.EncodePlan) (process.Result, error) {
	if plan.InputPath == "" {
		return process.Result{}, errors.New("encode input path is required")
	}
	if plan.OutputPath == "" {
		return process.Result{}, errors.New("encode output path is required")
	}
	if err := ValidateEncoderArgs(plan.VideoCodec, plan.FFmpegArgs); err != nil {
		return process.Result{}, err
	}
	if err := validateAudioTracks(plan); err != nil {
		return process.Result{}, err
	}
	runner := e.Runner
	if runner == nil {
		runner = process.OSRunner{}
	}
	binary := e.Binary
	if binary == "" {
		binary = "ffmpeg"
	}
	return runner.Run(ctx, process.Command{Name: binary, Args: Args(plan)})
}

// BuildPlanRequest contains the inputs used to construct an ffmpeg encode plan.
// Search, Audio, Subtitles, and Probe are optional; nil means that pipeline
// stage has not produced a result for this job.
type BuildPlanRequest struct {
	RenderDevice string
	Profile      domain.Profile
	InputPath    string
	OutputPath   string
	Resources    domain.ResourceAllocation
	Search       *domain.SearchResult
	Audio        *domain.AudioSelection
	Subtitles    *domain.SubtitleSelection
	Metadata     domain.JobMetadata
	Probe        *domain.ProbeResult
	// Processed marks an input anvil already processed, whose video is
	// copied for that reason (pipeline.JobContext.ProcessedInput).
	Processed bool
}

// BuildPlanFromRequest builds the ffmpeg encode plan for request.
func BuildPlanFromRequest(request BuildPlanRequest) (domain.EncodePlan, error) {
	if err := request.validate(); err != nil {
		return domain.EncodePlan{}, err
	}
	inputVideo, inputVideoFound := primaryInputVideo(request.Probe)
	if !inputVideoFound && len(request.Profile.Video.Overrides) > 0 {
		return domain.EncodePlan{}, errors.New("source video stream is required to apply video overrides")
	}
	video := domain.EffectiveVideoProfile(request.Profile, request.Metadata, inputVideo.Codec)
	encoder := videocodec.ResolveEncoder(video.Codec, video.Accelerator)
	if err := ValidateEncoderArgs(encoder, video.FFmpegArgs); err != nil {
		return domain.EncodePlan{}, err
	}
	videoResult, videoCopyReason := videoCopyResult(video, inputVideo, request.Search)
	videoCopy := videoResult != domain.VideoResultEncoded
	if request.Processed && videoCopy {
		videoResult, videoCopyReason = domain.VideoResultCopiedProcessed, "anvil already processed the file"
	}
	crf := selectedCRF(video, videoCopy, request.Search)
	plan := domain.EncodePlan{
		InputPath:            request.InputPath,
		OutputPath:           request.OutputPath,
		ProfileName:          request.Profile.Name,
		VideoCodec:           encoder,
		RenderDevice:         request.RenderDevice,
		InputVideoCodec:      inputVideo.Codec,
		InputPixelFormat:     inputVideo.PixelFormat,
		InputWidth:           inputVideo.Width,
		InputHeight:          inputVideo.Height,
		Accelerator:          videocodec.ResolveAccelerator(video.Accelerator),
		VideoCopy:            videoCopy,
		VideoCopyReason:      videoCopyReason,
		VideoResult:          videoResult,
		Preset:               video.Preset,
		BitDepth:             videocodec.NormalizeBitDepth(video.BitDepth),
		PixelFormat:          videocodec.SoftwarePixelFormat(video.BitDepth),
		QualityMode:          video.QualityMode,
		CRF:                  crf,
		CRFMin:               video.CRFMin,
		CRFMax:               video.CRFMax,
		SearchSamples:        video.Samples,
		SearchHardestSamples: video.HardestSamples,
		SearchSampleDuration: video.SampleDuration,
		Metric:               video.Metric,
		Target:               video.Target,
		MinSavingsPercent:    video.MinSavingsPercent,
		ForceEncodeOnNoFit:   video.ForceEncodeOnNoFit,
		Threads:              request.Resources.Threads,
		Container:            request.Profile.Container,
		CropFilter:           request.Metadata.CropFilter,
		CropPolicy:           request.Profile.Crop,
		MetadataMode:         request.Profile.Metadata.Mode,
		TrackTitleMode:       trackTitleModeOrDefault(request.Profile.Metadata.TrackTitles),
		AttachmentMode:       request.Profile.Attachments.Mode,
		ChapterMode:          request.Profile.Chapters.Mode,
		FFmpegArgs:           append([]string(nil), video.FFmpegArgs...),
		Color: domain.VideoColor{
			Range:     inputVideo.ColorRange,
			Space:     inputVideo.ColorSpace,
			Transfer:  inputVideo.ColorTransfer,
			Primaries: inputVideo.ColorPrimaries,
		},
	}
	if request.Probe != nil {
		plan.InputDurationSeconds = request.Probe.DurationSeconds
	}
	if inputVideoFound {
		plan.VideoSelectionApplied = true
		plan.VideoStreamIndex = inputVideo.Index
	}
	// A crop found before the profile turned detection off must not survive
	// in the job metadata and reach the encoder.
	if request.Profile.Crop.Disabled {
		plan.CropFilter = ""
	}
	applyAudioSelection(&plan, request.Audio)
	if err := validateAudioTracks(plan); err != nil {
		return domain.EncodePlan{}, err
	}
	applySubtitleSelection(&plan, request.Subtitles)
	// A source without attachments has none to preserve, and saying so lets
	// a metadata strip drop every stream tag (stripMetadataArgs).
	if request.Probe != nil {
		attachments := streamsOfType(request.Probe.Streams, "attachment")
		if len(attachments) == 0 {
			plan.AttachmentMode = domain.MetadataModeStrip
		} else if plan.AttachmentMode != domain.MetadataModeStrip {
			plan.AttachmentCount = len(attachments)
		}
	}
	if request.Processed && plan.TrackTitleMode == domain.TrackTitleModeStandardize {
		// An already-processed input keeps the titles of its existing tracks
		// and standardizes only the newly embedded subtitle file tracks.
		plan.TrackTitleMode = domain.TrackTitleModePreserve
		plan.TrackTitles = standardizedSubtitleFileTitles(plan)
	} else {
		plan.TrackTitles = standardizedTrackTitles(plan, request.Probe)
		if plan.TrackTitleMode == domain.TrackTitleModePreserve {
			plan.TrackTitles = preservedTrackTitles(plan, request.Probe)
		}
	}
	plan.TrackLanguages = strippedTrackLanguages(plan, request.Probe)
	plan.SubtitleFileTags = strippedSubtitleFileTags(plan, request.Probe)
	plan.ClearStreamTags = extraStatisticsTags(plan, request.Probe)
	return plan, nil
}

func (request BuildPlanRequest) validate() error {
	if request.InputPath == "" {
		return errors.New("input path is required")
	}
	if request.OutputPath == "" {
		return errors.New("output path is required")
	}
	return nil
}

// VideoCopyState reports whether the source video stream will be copied.
func VideoCopyState(video domain.VideoProfile, source domain.MediaStream, search *domain.SearchResult) (bool, string) {
	result, reason := videoCopyResult(video, source, search)
	return result != domain.VideoResultEncoded, reason
}

// videoCopyResult decides whether the encode copies the source video. The
// result names the first reason that applies, which is the one that decided
// it: a search skipped because the video was already being copied repeats
// that reason and changes nothing. The text keeps the last reason, as the
// encode plan has always shown it.
func videoCopyResult(video domain.VideoProfile, source domain.MediaStream, search *domain.SearchResult) (domain.VideoResult, string) {
	result, reason := domain.VideoResultEncoded, ""
	copied := func(cause domain.VideoResult, text string) {
		if result == domain.VideoResultEncoded {
			result = cause
		}
		reason = text
	}
	if video.SkipEncode {
		copied(domain.VideoResultCopiedByFlow, "video encoding disabled by profile")
	}
	// A re-encode drops the RPU. Without it, a profile 5 or 10.0 base layer
	// shows wrong colors on every player, so keep the source video instead.
	if dv := source.DolbyVision; dv != nil && !dv.CompatibleBaseLayer() {
		copied(domain.VideoResultCopiedDolbyVision, fmt.Sprintf("Dolby Vision profile %s has no base layer that plays without the RPU", dv))
	}
	if search != nil && search.SkipVideoEncode {
		text := search.VideoEncodeSkipReason
		if text == "" {
			text = "CRF search skipped video encode"
		}
		copied(domain.VideoResultCopiedNoFit, text)
	}
	return result, reason
}

func selectedCRF(video domain.VideoProfile, videoCopy bool, search *domain.SearchResult) int {
	switch {
	case videoCopy:
		return 0
	case video.QualityMode == domain.VideoQualityFixed:
		return video.CRF
	case search != nil:
		return search.CRF
	default:
		return video.CRFMin
	}
}

func applyAudioSelection(plan *domain.EncodePlan, audio *domain.AudioSelection) {
	if audio != nil {
		plan.AudioSelectionApplied = true
		plan.AudioStreamIndexes = append([]int(nil), audio.StreamIndexes...)
		plan.AudioTracks = append([]domain.AudioTrackPlan(nil), audio.Tracks...)
	}
}

func applySubtitleSelection(plan *domain.EncodePlan, subtitles *domain.SubtitleSelection) {
	if subtitles != nil {
		plan.SubtitleSelectionApplied = true
		plan.SubtitleStreamIndexes = append([]int(nil), subtitles.StreamIndexes...)
		// Only an applied selection has files: the options of a file's track
		// name it by its place behind the input's own subtitle tracks.
		plan.SubtitleFiles = append([]domain.SubtitleFile(nil), subtitles.Files...)
	}
}

func Args(plan domain.EncodePlan) []string {
	args := []string{
		"-hide_banner",
		"-y",
		"-nostats",
		"-stats_period", "5",
		"-progress", "pipe:1",
	}
	args = append(args, deviceArgs(plan)...)
	args = append(args, inputArgs(plan)...)
	args = append(args, "-i", plan.InputPath)
	for _, file := range plan.SubtitleFiles {
		// The demuxer is named, so ffmpeg reads the file as the subtitle
		// format its extension says and as nothing else. StagedPath is the
		// attempt-local validated UTF-8 copy when the pipeline staged it.
		input := file.StagedPath
		if input == "" {
			input = file.Path
		}
		args = append(args, "-f", file.Format, "-i", input)
	}
	args = append(args, mapArgs(plan)...)
	args = append(args, videoOutputArgs(plan, videoFilter(plan))...)
	args = append(args, audioArgs(plan)...)
	args = append(args, subtitleArgs(plan)...)
	if plan.MetadataMode == domain.MetadataModeStrip {
		args = append(args, stripMetadataArgs(plan)...)
	}
	args = append(args, trackTitleArgs(plan)...)
	args = append(args, subtitleFileArgs(plan)...)
	args = append(args, anvilMetadataArgs()...)
	if plan.AttachmentMode == domain.MetadataModeStrip {
		args = append(args, "-dn")
	} else {
		args = append(args, "-c:t", "copy")
	}
	if plan.ChapterMode == domain.MetadataModeStrip {
		args = append(args, "-map_chapters", "-1")
	}
	// A re-encode invalidates the source stream's Matroska statistics tags
	// (BPS, NUMBER_OF_FRAMES, NUMBER_OF_BYTES), which ffmpeg otherwise copies
	// verbatim. Clear them so players never show the source's numbers for the
	// new video or a re-encoded audio track; copied streams keep their
	// still-accurate statistics, and ffmpeg writes a fresh DURATION itself.
	var reencoded []string
	if !plan.VideoCopy {
		reencoded = append(reencoded, "v")
	}
	for _, track := range encodedAudioTracks(plan) {
		reencoded = append(reencoded, "a:"+strconv.Itoa(track.output))
	}
	for _, stream := range reencoded {
		for _, key := range statisticsTags {
			// The matroska demuxer names a tag whose TagLanguage is not
			// "und" KEY-<language>, and mkvmerge long wrote every
			// statistics tag in English: BPS-eng.
			args = append(args, "-metadata:s:"+stream, key+"=", "-metadata:s:"+stream, key+"-eng=")
		}
	}
	for _, tag := range plan.ClearStreamTags {
		args = append(args, "-metadata:s:"+tag.Stream, tag.Key+"=")
	}
	// The artifact is written under a temporary .anvil-part name, so ffmpeg
	// cannot infer the muxer from the file extension.
	args = append(args, "-f", outputFormat(plan.Container))
	args = append(args, plan.OutputPath)
	return args
}

// statisticsTags are the Matroska statistics tags a re-encode invalidates.
var statisticsTags = []string{"BPS", "NUMBER_OF_FRAMES", "NUMBER_OF_BYTES", "_STATISTICS_WRITING_APP", "_STATISTICS_WRITING_DATE_UTC", "_STATISTICS_TAGS"}

// extraStatisticsTags finds any language-suffixed Matroska statistics tags
// (beyond the unsuffixed and "-eng" keys Args already clears) on probed
// streams that will be re-encoded.
func extraStatisticsTags(plan domain.EncodePlan, probe *domain.ProbeResult) []domain.StreamTag {
	if probe == nil {
		return nil
	}
	var out []domain.StreamTag
	collect := func(outputSpec string, tags map[string]string) {
		if len(tags) == 0 {
			return
		}
		var keys []string
		for key := range tags {
			if isExtraStatisticsTag(key) {
				keys = append(keys, key)
			}
		}
		slices.Sort(keys)
		for _, key := range keys {
			out = append(out, domain.StreamTag{Stream: outputSpec, Key: key})
		}
	}
	if !plan.VideoCopy {
		if video, ok := primaryInputVideo(probe); ok {
			collect("v", video.Tags)
		}
	}
	byIndex := make(map[int]domain.MediaStream, len(probe.Streams))
	for _, stream := range probe.Streams {
		byIndex[stream.Index] = stream
	}
	for _, track := range encodedAudioTracks(plan) {
		if stream, ok := byIndex[track.StreamIndex]; ok {
			collect("a:"+strconv.Itoa(track.output), stream.Tags)
		}
	}
	return out
}

func isExtraStatisticsTag(key string) bool {
	upper := strings.ToUpper(key)
	for _, base := range statisticsTags {
		if upper == base || upper == base+"-ENG" {
			return false
		}
		if strings.HasPrefix(upper, base+"-") {
			return true
		}
	}
	return false
}

// stripMetadataArgs drops the container's and the streams' tags. The
// language is not clutter: players and the next flow run select tracks by
// it, so each kept stream gets its language back, and its title too when
// the profile preserves track titles.
//
// An attachment cannot lose its tags: Matroska refuses to write one without
// its filename and mimetype. When AttachmentCount is known from the probe,
// -map_metadata -1 strips every container and stream tag and each attachment
// restores its own tags by index (-map_metadata:s:t:N 0:s:t:N). Without a
// known attachment count, only global and chapter tags are dropped so
// preserved attachments keep their required tags.
func stripMetadataArgs(plan domain.EncodePlan) []string {
	var args []string
	switch {
	case plan.AttachmentMode == domain.MetadataModeStrip:
		args = append(args, "-map_metadata", "-1")
	case plan.AttachmentCount > 0:
		args = append(args, "-map_metadata", "-1")
		for i := range plan.AttachmentCount {
			spec := "s:t:" + strconv.Itoa(i)
			args = append(args, "-map_metadata:"+spec, "0:"+spec)
		}
	default:
		args = append(args, "-map_metadata:g", "-1", "-map_metadata:c", "-1")
	}
	for _, track := range plan.TrackLanguages {
		args = append(args, "-metadata:s:"+track.Type+":"+strconv.Itoa(track.Index), "language="+track.Language)
	}
	for _, tag := range plan.SubtitleFileTags {
		args = append(args, "-metadata:s:s:"+strconv.Itoa(tag.Index), marker.TagSubtitleFile+"="+tag.Value)
	}
	return args
}

func outputFormat(container string) string {
	switch strings.ToLower(strings.TrimSpace(container)) {
	case "", "mkv", "matroska":
		return "matroska"
	default:
		return container
	}
}

type Block struct {
	Encoder Encoder
}

func (Block) Name() string {
	return "encode"
}

func (b Block) Run(ctx context.Context, job *pipeline.JobContext) error {
	plan, err := BuildPlanFromRequest(buildPlanRequest(job))
	if err != nil {
		return err
	}
	if dropped := attachedPicStreams(job.Probe); len(dropped) > 0 {
		slog.Info("dropping embedded cover art video streams",
			"input", plan.InputPath,
			"streams", dropped,
		)
	}
	if video, ok := primaryInputVideo(job.Probe); ok && video.DolbyVision != nil && !plan.VideoCopy {
		slog.Info("re-encode drops the Dolby Vision RPU and keeps the base layer",
			"input", plan.InputPath,
			"dolby_vision_profile", video.DolbyVision.String(),
			"color_transfer", video.ColorTransfer,
		)
	}
	if encoded := encodedAudioTracks(plan); len(encoded) > 0 {
		summaries := make([]string, 0, len(encoded))
		for _, track := range encoded {
			summaries = append(summaries, track.Summary())
		}
		slog.Info("re-encoding audio tracks", "input", plan.InputPath, "tracks", summaries)
	}
	job.EncodePlan = &plan
	// The quality search can outlast a media manager's handoff folder cleanup.
	if err := replace.PrepareDestination(job); err != nil {
		return fmt.Errorf("prepare encode destination: %w", err)
	}
	// The encode covers the whole input, so its output timestamp against the
	// probed duration is an honest percentage for whoever reports progress.
	if job.Probe != nil {
		ctx = process.WithMediaDuration(ctx, time.Duration(job.Probe.DurationSeconds*float64(time.Second)))
		// The frame count keeps the percentage moving where the timestamp
		// stalls; see process.WithMediaFrames.
		if video, found := domain.PrimaryVideoStream(job.Probe.Streams); found {
			ctx = process.WithMediaFrames(ctx, int64(math.Round(job.Probe.DurationSeconds*video.FrameRate)))
		}
	}
	_, err = b.Encoder.Encode(ctx, plan)
	if err != nil {
		return fmt.Errorf("ffmpeg encode: %w", err)
	}
	return nil
}

func attachedPicStreams(probe *domain.ProbeResult) []string {
	if probe == nil {
		return nil
	}
	var dropped []string
	for _, stream := range probe.Streams {
		if stream.AttachedPic() {
			dropped = append(dropped, fmt.Sprintf("0:%d(%s)", stream.Index, stream.Codec))
		}
	}
	return dropped
}

func buildPlanRequest(job *pipeline.JobContext) BuildPlanRequest {
	return BuildPlanRequest{
		Profile:      job.Profile,
		RenderDevice: job.RenderDevice,
		InputPath:    job.InputPath,
		OutputPath:   job.OutputPath,
		Resources:    job.Resources,
		Search:       job.Search,
		Audio:        job.Audio,
		Subtitles:    job.Subtitles,
		Metadata:     job.Metadata,
		Probe:        job.Probe,
		Processed:    job.ProcessedInput != "",
	}
}

func inputArgs(plan domain.EncodePlan) []string {
	if !qsvInputPipeline(plan) {
		return nil
	}
	decoder, ok := videocodec.QSVDecoder(plan.InputVideoCodec)
	if !ok {
		return nil
	}
	// The decoder is named for the primary video stream only. An unscoped
	// -c:v would also claim cover art or a second video stream, which the
	// QSV decoder cannot read.
	stream := "V"
	if plan.VideoSelectionApplied {
		stream = strconv.Itoa(plan.VideoStreamIndex)
	}
	args := []string{
		"-hwaccel", "qsv",
		"-hwaccel_output_format", "qsv",
		"-c:" + stream, decoder,
	}
	if plan.RenderDevice != "" {
		args = append(args, "-hwaccel_device", "anvil")
	}
	return args
}

func videoFilter(plan domain.EncodePlan) string {
	if plan.VideoCopy {
		return ""
	}
	if qsvInputPipeline(plan) {
		format := planEncoder(plan).SurfaceFormat(plan.BitDepth)
		if noCropFilter(plan) {
			return videocodec.QSVFormatFilter(format)
		}
		if filter, ok := videocodec.QSVCropFilter(plan.CropFilter, format); ok {
			return filter
		}
	}
	return softwareInputFilter(plan, ReferenceFilter(plan))
}

func noCropFilter(plan domain.EncodePlan) bool {
	if strings.TrimSpace(plan.CropFilter) == "" || videocodec.NoOpCrop(plan.CropFilter, plan.InputWidth, plan.InputHeight) {
		return true
	}
	_, _, err := videocodec.ValidateCropFilter(
		plan.CropFilter,
		plan.InputWidth,
		plan.InputHeight,
		plan.CropPolicy.MinWidth,
		plan.CropPolicy.MinHeight,
		plan.CropPolicy.MinRetainedAreaPercent,
		plan.CropPolicy.RequiredAlignment,
	)
	return err != nil
}

func qsvInputPipeline(plan domain.EncodePlan) bool {
	if plan.VideoCopy {
		return false
	}
	if plan.Accelerator != videocodec.AcceleratorQSV {
		return false
	}
	if planEncoder(plan).Device != "qsv" {
		return false
	}
	_, ok := videocodec.QSVDecoder(plan.InputVideoCodec)
	if !ok || !qsvDecodesPixelFormat(plan.InputVideoCodec, plan.InputPixelFormat) {
		return false
	}
	if noCropFilter(plan) {
		return true
	}
	_, ok = videocodec.QSVCropFilter(plan.CropFilter, planEncoder(plan).SurfaceFormat(plan.BitDepth))
	return ok
}

// qsvDecodesPixelFormat reports whether QSV decodes the source's pixel
// format. It decodes 4:2:0 only, at 8 bits for H.264 (no Hi10P) and at 8 or
// 10 bits otherwise; anything else is decoded in software and uploaded. An
// unknown format is left to QSV, as before ffprobe reported one.
func qsvDecodesPixelFormat(codec, format string) bool {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "":
		return true
	case "yuv420p", "yuvj420p", "nv12":
		return true
	case "yuv420p10le", "p010le":
		return !strings.EqualFold(strings.TrimSpace(codec), "h264")
	default:
		return false
	}
}

func primaryInputVideo(probe *domain.ProbeResult) (domain.MediaStream, bool) {
	if probe == nil {
		return domain.MediaStream{}, false
	}
	return domain.PrimaryVideoStream(probe.Streams)
}

func mapArgs(plan domain.EncodePlan) []string {
	// Embedded cover art appears as an extra video stream (attached_pic) and
	// must never reach the video encoder. Map the resolved primary video
	// stream explicitly; without a probe, 0:V excludes attached pictures.
	var args []string
	if plan.VideoSelectionApplied {
		args = []string{"-map", "0:" + strconv.Itoa(plan.VideoStreamIndex)}
	} else {
		args = []string{"-map", "0:V?"}
	}
	if plan.AudioSelectionApplied {
		for _, streamIndex := range plan.AudioStreamIndexes {
			args = append(args, "-map", "0:"+strconv.Itoa(streamIndex))
		}
	} else {
		args = append(args, "-map", "0:a?")
	}
	if plan.SubtitleSelectionApplied {
		for _, streamIndex := range plan.SubtitleStreamIndexes {
			args = append(args, "-map", "0:"+strconv.Itoa(streamIndex))
		}
		// Each subtitle file is an input of its own, behind the media file,
		// and holds one stream.
		for input := range plan.SubtitleFiles {
			args = append(args, "-map", strconv.Itoa(input+1)+":0")
		}
	} else {
		args = append(args, "-map", "0:s?")
	}
	if plan.AttachmentMode != domain.MetadataModeStrip {
		args = append(args, "-map", "0:t?")
	}
	return args
}

func videoArgs(plan domain.EncodePlan) []string {
	if plan.VideoCopy {
		return []string{"-c:v", "copy"}
	}
	args := []string{
		"-c:v", valueOr(plan.VideoCodec, "libsvtav1"),
	}
	args = append(args, qualityArgs(plan)...)
	speed := planEncoder(plan).Speed
	if speed.Option != "" {
		args = append(args, speed.Option, valueOr(plan.Preset, speed.Default))
	}
	if pixelFormat := finalPixelFormat(plan); pixelFormat != "" {
		args = append(args, "-pix_fmt", pixelFormat)
	}
	args = append(args, colorArgs(plan.Color)...)
	if plan.Threads > 0 {
		args = append(args, "-threads", strconv.Itoa(plan.Threads))
	}
	return args
}

func finalPixelFormat(plan domain.EncodePlan) string {
	encoder := planEncoder(plan)
	if encoder.Device != "" {
		return ""
	}
	if format := encoder.SurfaceFormat(plan.BitDepth); format != "" {
		return format
	}
	if plan.PixelFormat != "" {
		return plan.PixelFormat
	}
	return videocodec.SoftwarePixelFormat(plan.BitDepth)
}

// colorArgs tags an HDR encode with the source's color signalling, so the
// output does not depend on every decoder, filter, and encoder in the chain
// passing frame color properties through. SDR is left to FFmpeg: ffprobe
// names a few legacy SDR values (transfer bt470bg, matrix gbr) differently
// from the options that set them, and the encode would fail to start.
func colorArgs(color domain.VideoColor) []string {
	switch color.Transfer {
	case "smpte2084", "arib-std-b67":
	default:
		return nil
	}
	var args []string
	for _, tag := range [...]struct{ option, value string }{
		{"-color_range", color.Range},
		{"-colorspace", color.Space},
		{"-color_trc", color.Transfer},
		{"-color_primaries", color.Primaries},
	} {
		switch tag.value {
		case "", "unknown", "unspecified", "reserved":
		default:
			args = append(args, tag.option, tag.value)
		}
	}
	return args
}

func qualityArgs(plan domain.EncodePlan) []string {
	if plan.CRF < 0 {
		return nil
	}
	value := strconv.Itoa(plan.CRF)
	quality := planEncoder(plan).Quality
	args := append([]string(nil), quality.Setup...)
	for _, option := range quality.Options {
		args = append(args, option, value)
	}
	return args
}

// subtitleFileCodec is the codec a subtitle file's track is written in.
// Matroska players read WebVTT poorly, and the text converts to SubRip
// without loss of anything a player shows; every other format is copied.
func subtitleFileCodec(file domain.SubtitleFile) string {
	if file.Codec == "webvtt" {
		return "subrip"
	}
	return file.Codec
}

func subtitleArgs(plan domain.EncodePlan) []string {
	args := []string{"-c:s", "copy"}
	for position, file := range plan.SubtitleFiles {
		if codec := subtitleFileCodec(file); codec != file.Codec {
			args = append(args, "-c:s:"+strconv.Itoa(len(plan.SubtitleStreamIndexes)+position), codec)
		}
	}
	return args
}

// subtitleFileArgs describes the track of every subtitle file: the language
// and the kind its name states, and the mark that names the file
// (marker.TagSubtitleFile). A file carries no stream tags of its own, so
// these hold whether or not the plan strips metadata.
//
// The disposition is always given. ffmpeg would otherwise pick a default
// track itself, and a file is the default only when its name says so.
func subtitleFileArgs(plan domain.EncodePlan) []string {
	var args []string
	for position, file := range plan.SubtitleFiles {
		track := "s:" + strconv.Itoa(len(plan.SubtitleStreamIndexes)+position)
		if file.Language != "" {
			args = append(args, "-metadata:s:"+track, "language="+language.Bibliographic(file.Language))
		}
		args = append(args, "-metadata:s:"+track, marker.TagSubtitleFile+"="+marker.SubtitleFileMark(file.Slot, file.Hash))
		var disposition []string
		if file.Default {
			disposition = append(disposition, "default")
		}
		if file.Forced {
			disposition = append(disposition, "forced")
		}
		if file.HearingImpaired {
			disposition = append(disposition, "hearing_impaired")
		}
		if len(disposition) == 0 {
			disposition = []string{"0"}
		}
		args = append(args, "-disposition:"+track, strings.Join(disposition, "+"))
	}
	return args
}

func trackTitleArgs(plan domain.EncodePlan) []string {
	switch trackTitleModeOrDefault(plan.TrackTitleMode) {
	case domain.TrackTitleModeStrip:
		return []string{"-metadata:s", "title="}
	case domain.TrackTitleModeStandardize:
		if len(plan.TrackTitles) > 0 {
			args := []string{"-metadata:s", "title="}
			for _, title := range plan.TrackTitles {
				if title.Type == "" || title.Title == "" {
					continue
				}
				args = append(args, "-metadata:s:"+title.Type+":"+strconv.Itoa(title.Index), "title="+title.Title)
			}
			if len(args) > 0 {
				return args
			}
		}
		return []string{
			"-metadata:s", "title=",
			"-metadata:s:v", "title=Video",
			"-metadata:s:a", "title=Audio",
			"-metadata:s:s", "title=Subtitle",
		}
	default:
		// Preserved titles are written back where stripping metadata took them
		// (preservedTrackTitles), or for newly added subtitle file tracks on an
		// already-processed input (standardizedSubtitleFileTitles).
		var args []string
		for _, title := range plan.TrackTitles {
			if title.Type == "" || title.Title == "" {
				continue
			}
			args = append(args, "-metadata:s:"+title.Type+":"+strconv.Itoa(title.Index), "title="+title.Title)
		}
		return args
	}
}

func trackTitleModeOrDefault(mode domain.TrackTitleMode) domain.TrackTitleMode {
	if mode == "" {
		return domain.TrackTitleModeStrip
	}
	return mode
}

func standardizedTrackTitles(plan domain.EncodePlan, probe *domain.ProbeResult) []domain.TrackTitle {
	if trackTitleModeOrDefault(plan.TrackTitleMode) != domain.TrackTitleModeStandardize || probe == nil {
		return nil
	}
	var titles []domain.TrackTitle
	if video, ok := domain.PrimaryVideoStream(probe.Streams); ok {
		titles = appendTrackTitle(titles, "v", 0, videoTrackTitle(plan, video))
	}
	for outputIndex, stream := range selectedAudioStreams(plan, probe.Streams) {
		titles = appendTrackTitle(titles, "a", outputIndex, audioTrackTitle(outputAudioStream(plan, stream)))
	}
	for outputIndex, stream := range selectedSubtitleStreams(plan, probe.Streams) {
		titles = appendTrackTitle(titles, "s", outputIndex, subtitleTrackTitle(stream))
	}
	titles = append(titles, standardizedSubtitleFileTitles(plan)...)
	return titles
}

func standardizedSubtitleFileTitles(plan domain.EncodePlan) []domain.TrackTitle {
	var titles []domain.TrackTitle
	for position, file := range plan.SubtitleFiles {
		titles = appendTrackTitle(titles, "s", len(plan.SubtitleStreamIndexes)+position, subtitleTrackTitle(domain.MediaStream{
			Codec:       subtitleFileCodec(file),
			Language:    file.Language,
			Disposition: map[string]bool{"forced": file.Forced, "hearing_impaired": file.HearingImpaired},
		}))
	}
	return titles
}

// preservedTrackTitles lists the source title of every stream the plan
// writes, for a plan that strips metadata but preserves track titles:
// stripping drops them with every other stream tag.
func preservedTrackTitles(plan domain.EncodePlan, probe *domain.ProbeResult) []domain.TrackTitle {
	if plan.MetadataMode != domain.MetadataModeStrip || probe == nil {
		return nil
	}
	var titles []domain.TrackTitle
	add := func(typ string, streams []domain.MediaStream) {
		for index, stream := range streams {
			titles = appendTrackTitle(titles, typ, index, stream.Title)
		}
	}
	if video, ok := domain.PrimaryVideoStream(probe.Streams); ok {
		add("v", []domain.MediaStream{video})
	}
	add("a", selectedAudioStreams(plan, probe.Streams))
	add("s", selectedSubtitleStreams(plan, probe.Streams))
	return titles
}

// strippedTrackLanguages lists the language of every stream the plan writes,
// for a plan that strips metadata. A stream without one is left out.
func strippedTrackLanguages(plan domain.EncodePlan, probe *domain.ProbeResult) []domain.TrackLanguage {
	if plan.MetadataMode != domain.MetadataModeStrip || probe == nil {
		return nil
	}
	var languages []domain.TrackLanguage
	add := func(typ string, streams []domain.MediaStream) {
		for index, stream := range streams {
			if language := strings.TrimSpace(stream.Language); language != "" {
				languages = append(languages, domain.TrackLanguage{Type: typ, Index: index, Language: language})
			}
		}
	}
	if video, ok := domain.PrimaryVideoStream(probe.Streams); ok {
		add("v", []domain.MediaStream{video})
	}
	add("a", selectedAudioStreams(plan, probe.Streams))
	add("s", selectedSubtitleStreams(plan, probe.Streams))
	return languages
}

// strippedSubtitleFileTags lists the mark of every kept subtitle track an
// earlier job embedded from a file, for a plan that strips metadata. The
// mark is anvil's own record, like the processed tag: without it a newer
// file of the same name would join the track instead of replacing it.
func strippedSubtitleFileTags(plan domain.EncodePlan, probe *domain.ProbeResult) []domain.SubtitleFileTag {
	if plan.MetadataMode != domain.MetadataModeStrip || probe == nil {
		return nil
	}
	var tags []domain.SubtitleFileTag
	for index, stream := range selectedSubtitleStreams(plan, probe.Streams) {
		if slot, hash, ok := marker.SubtitleFile(stream); ok {
			tags = append(tags, domain.SubtitleFileTag{Index: index, Value: marker.SubtitleFileMark(slot, hash)})
		}
	}
	return tags
}

func appendTrackTitle(titles []domain.TrackTitle, typ string, index int, title string) []domain.TrackTitle {
	title = strings.TrimSpace(title)
	if title == "" {
		return titles
	}
	return append(titles, domain.TrackTitle{Type: typ, Index: index, Title: title})
}

func streamsOfType(streams []domain.MediaStream, typ string) []domain.MediaStream {
	var selected []domain.MediaStream
	for _, stream := range streams {
		if stream.Type == typ {
			selected = append(selected, stream)
		}
	}
	return selected
}

func selectedAudioStreams(plan domain.EncodePlan, streams []domain.MediaStream) []domain.MediaStream {
	if !plan.AudioSelectionApplied {
		return streamsOfType(streams, "audio")
	}
	byIndex := make(map[int]domain.MediaStream)
	for _, stream := range streams {
		if stream.Type == "audio" {
			byIndex[stream.Index] = stream
		}
	}
	selected := make([]domain.MediaStream, 0, len(plan.AudioStreamIndexes))
	for _, index := range plan.AudioStreamIndexes {
		if stream, ok := byIndex[index]; ok {
			selected = append(selected, stream)
		}
	}
	return selected
}

func selectedSubtitleStreams(plan domain.EncodePlan, streams []domain.MediaStream) []domain.MediaStream {
	if !plan.SubtitleSelectionApplied {
		return streamsOfType(streams, "subtitle")
	}
	byIndex := make(map[int]domain.MediaStream)
	for _, stream := range streams {
		if stream.Type == "subtitle" {
			byIndex[stream.Index] = stream
		}
	}
	selected := make([]domain.MediaStream, 0, len(plan.SubtitleStreamIndexes))
	for _, index := range plan.SubtitleStreamIndexes {
		if stream, ok := byIndex[index]; ok {
			selected = append(selected, stream)
		}
	}
	return selected
}

func videoTrackTitle(plan domain.EncodePlan, stream domain.MediaStream) string {
	codec := plan.VideoCodec
	if plan.VideoCopy || strings.TrimSpace(codec) == "" {
		codec = stream.Codec
	}
	return joinTitleParts(
		resolutionLabel(stream),
		dynamicRangeLabel(plan, stream),
		codecLabel(codec),
	)
}

func audioTrackTitle(stream domain.MediaStream) string {
	return joinTitleParts(
		languageLabel(stream.Language),
		codecLabel(stream.Codec),
		channelLabel(stream),
	)
}

func subtitleTrackTitle(stream domain.MediaStream) string {
	parts := []string{
		languageLabel(stream.Language),
		subtitleScopeLabel(stream),
	}
	if stream.Disposition["hearing_impaired"] || stream.Disposition["captions"] || stream.Disposition["descriptions"] {
		parts = append(parts, "SDH")
	}
	if stream.Disposition["comment"] || stream.Disposition["commentary"] {
		parts = append(parts, "Commentary")
	}
	parts = append(parts, codecLabel(stream.Codec), "Subtitle")
	return joinTitleParts(parts...)
}

func resolutionLabel(stream domain.MediaStream) string {
	height := stream.Height
	if stream.Width > 0 {
		inferredHeight := (stream.Width*9 + 8) / 16
		if inferredHeight > height {
			height = inferredHeight
		}
	}
	return standardResolutionLabel(height)
}

func standardResolutionLabel(height int) string {
	if height <= 0 {
		return ""
	}
	standards := []int{4320, 2160, 1080, 720, 576, 480, 360}
	best := standards[0]
	bestDelta := absInt(height - best)
	for _, standard := range standards[1:] {
		delta := absInt(height - standard)
		if delta < bestDelta {
			best = standard
			bestDelta = delta
		}
	}
	return strconv.Itoa(best) + "p"
}

func absInt(value int) int {
	if value < 0 {
		return -value
	}
	return value
}

func dynamicRangeLabel(plan domain.EncodePlan, stream domain.MediaStream) string {
	label := transferLabel(stream)
	// Only copied video keeps the RPU; a re-encode leaves the base layer.
	if plan.VideoCopy && stream.DolbyVision != nil {
		return joinTitleParts("DV", label)
	}
	return label
}

func transferLabel(stream domain.MediaStream) string {
	transfer := strings.ToLower(strings.TrimSpace(stream.ColorTransfer))
	switch transfer {
	case "":
		return ""
	case "arib-std-b67":
		return "HLG"
	case "smpte2084", "smpte2084-10":
		return "HDR10"
	default:
		return "SDR"
	}
}

func channelLabel(stream domain.MediaStream) string {
	switch stream.Channels {
	case 1:
		return "Mono"
	case 2:
		return "Stereo"
	case 6:
		return "5.1"
	case 8:
		return "7.1"
	default:
		if stream.Channels > 0 {
			return strconv.Itoa(stream.Channels) + "ch"
		}
	}
	layout := strings.TrimSpace(stream.ChannelLayout)
	if layout == "" {
		return ""
	}
	return strings.ReplaceAll(layout, "(side)", "")
}

func subtitleScopeLabel(stream domain.MediaStream) string {
	if stream.Disposition["forced"] {
		return "Forced"
	}
	return "Full"
}

func languageLabel(value string) string {
	normalized := language.Normalize(value)
	if normalized == "" {
		return ""
	}
	switch normalized {
	case "deu":
		return "German"
	case "eng":
		return "English"
	case "fra":
		return "French"
	case "ita":
		return "Italian"
	case "jpn":
		return "Japanese"
	case "kor":
		return "Korean"
	case "spa":
		return "Spanish"
	case "zho":
		return "Chinese"
	default:
		return normalized
	}
}

func codecLabel(codec string) string {
	original := strings.TrimSpace(codec)
	normalized := strings.ToLower(original)
	normalized = strings.ReplaceAll(normalized, "_", "-")
	switch normalized {
	case "av1", "libsvtav1", "svt-av1", "svtav1", "libaom-av1", "librav1e", "rav1e",
		"av1-qsv", "av1-nvenc", "av1-amf", "av1-vaapi", "av1-videotoolbox":
		return "AV1"
	case "aac":
		return "AAC"
	case "ac3", "ac-3":
		return "AC-3"
	case "eac3", "e-ac3", "e-ac-3":
		return "E-AC-3"
	case "ass", "ssa":
		return "ASS"
	case "dts":
		return "DTS"
	case "flac":
		return "FLAC"
	case "h264", "h-264", "avc", "libx264", "x264", "h264-qsv", "h264-nvenc",
		"h264-amf", "h264-vaapi", "h264-videotoolbox":
		return "H.264"
	case "h265", "h-265", "hevc", "libx265", "x265", "hevc-qsv", "hevc-nvenc",
		"hevc-amf", "hevc-vaapi", "hevc-videotoolbox":
		return "HEVC"
	case "hdmv-pgs-subtitle", "pgs":
		return "PGS"
	case "opus", "libopus":
		return "Opus"
	case "subrip", "srt":
		return "SRT"
	case "truehd":
		return "TrueHD"
	case "webvtt":
		return "VTT"
	default:
		return original
	}
}

func joinTitleParts(parts ...string) string {
	joined := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			joined = append(joined, part)
		}
	}
	return strings.Join(joined, " ")
}

func valueOr(value string, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func anvilMetadataArgs() []string {
	return []string{"-metadata:s:v:0", marker.TagProcessed + "=true"}
}
