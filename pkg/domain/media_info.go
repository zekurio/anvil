package domain

import (
	"strconv"
	"strings"
	"time"
)

type MediaStream struct {
	Index          int
	Type           string
	Codec          string
	Width          int
	Height         int
	PixelFormat    string
	BitRate        int64
	Channels       int
	ChannelLayout  string
	ColorRange     string
	ColorSpace     string
	ColorTransfer  string
	ColorPrimaries string
	// FrameRate is a video stream's average frames per second, or 0 when
	// ffprobe reports none.
	FrameRate float64
	// MasteringDisplay and ContentLightLevel report HDR10 static metadata
	// (SMPTE ST 2086 mastering display, MaxCLL/MaxFALL) declared by the
	// container or found on the first decoded frames.
	MasteringDisplay  bool
	ContentLightLevel bool
	// DolbyVision is nil when neither the container nor the first decoded
	// frames carry Dolby Vision signalling.
	DolbyVision *DolbyVision
	Language    string
	Title       string
	Tags        map[string]string
	Disposition map[string]bool
}

// DolbyVision is a stream's Dolby Vision signalling. Profile, Level, and
// BLCompatibilityID come from the container's configuration record. A stream
// with an RPU but no record gets them guessed from the RPU header and the
// stream's color tags.
type DolbyVision struct {
	Profile int
	Level   int
	// BLCompatibilityID is dv_bl_signal_compatibility_id: 1 HDR10, 2 SDR,
	// 4 HLG, 6 Blu-ray HDR10, and 0 for a base layer that only shows correct
	// colors with the RPU applied (profile 5, 10.0).
	BLCompatibilityID int
	EnhancementLayer  bool
	// ConfigurationRecord reports a container-level record (dvcC/dvvC or a
	// Matroska block addition mapping).
	ConfigurationRecord bool
	// RPU reports Dolby Vision metadata on the first decoded frames.
	RPU bool
}

// CompatibleBaseLayer reports whether the base layer is a correct HDR10,
// SDR, or HLG picture on its own, which is what remains when a re-encode
// drops the RPU.
func (d DolbyVision) CompatibleBaseLayer() bool {
	switch d.BLCompatibilityID {
	case 1, 2, 4, 6:
		return true
	default:
		return false
	}
}

// String names the profile the way players and media servers do: 5, 7,
// 8.1, 10.1, ...
func (d DolbyVision) String() string {
	name := strconv.Itoa(d.Profile)
	if d.Profile == 8 || d.Profile == 10 {
		name += "." + strconv.Itoa(d.BLCompatibilityID)
	}
	return name
}

// AttachedPic reports whether the stream is an embedded image, such as cover
// art, exposed as a video stream with the attached_pic disposition.
func (s MediaStream) AttachedPic() bool {
	return s.Type == "video" && s.Disposition["attached_pic"]
}

// PrimaryVideoStream returns the first video stream that is not an attached
// picture. Embedded cover art shows up as an extra video stream and must not
// be treated as the main video for encoding, HDR detection, or validation.
func PrimaryVideoStream(streams []MediaStream) (MediaStream, bool) {
	for _, stream := range streams {
		if stream.Type == "video" && !stream.AttachedPic() {
			return stream, true
		}
	}
	return MediaStream{}, false
}

type ProbeResult struct {
	Path            string
	FormatName      string
	DurationSeconds float64
	SizeBytes       int64
	Streams         []MediaStream
}

// SearchCandidate records the measured mean quality and sampled video size ratio.
type SearchCandidate struct {
	CRF            int
	Score          float64
	EncodedPercent float64
}

type SearchResult struct {
	// QualityMode is fixed when the profile set the CRF and nothing was
	// measured: Candidates and the scores are empty and CRF is the profile's.
	// The zero value means the CRF came from a search.
	QualityMode             VideoQualityMode
	Candidates              []SearchCandidate
	CRF                     int
	Metric                  QualityMetric
	VMAF                    float64
	XPSNR                   float64
	SkipVideoEncode         bool
	VideoEncodeSkipReason   string
	ForcedVideoEncodeReason string
	// Screening is set when the search narrowed its samples to the hardest.
	Screening *SampleScreening
	RawOutput string
}

// SampleScreening records how a search picked its samples. The first test
// scored every sample at CRF, and the search went on with the lowest
// scorers only.
type SampleScreening struct {
	CRF int
	// Scores holds each sample's score at CRF, in timeline order.
	Scores []float64
	// Kept lists the indexes into Scores of the samples the search used.
	Kept []int
}

type AudioSelection struct {
	OriginalLanguage string
	LanguagesToKeep  []string
	StreamIndexes    []int
	// Tracks says how each kept stream is written, in StreamIndexes order.
	Tracks   []AudioTrackPlan         `json:"tracks,omitempty"`
	Decision *StreamSelectionDecision `json:"decision,omitempty"`
}

type SubtitleSelection struct {
	OriginalLanguage string
	LanguagesToKeep  []string
	StreamIndexes    []int
	// Files are the subtitle files written as tracks behind the input's
	// own, in this order.
	Files []SubtitleFile `json:"files,omitempty"`
	// SeenFiles is every subtitle file found beside the input, embedded or
	// not, as the job found it. What is left of it after the publish step
	// is what the job accounts for (MediaAsset.SubtitleFiles).
	SeenFiles []SubtitleFile           `json:"seen_files,omitempty"`
	Decision  *StreamSelectionDecision `json:"decision,omitempty"`
}

// CropSample records the picture bounds seen at one seek offset.
type CropSample struct {
	Offset       time.Duration `json:"offset"`
	Filter       string        `json:"filter,omitempty"`
	Observations int           `json:"observations"`
	Error        string        `json:"error,omitempty"`
}

type CropResult struct {
	// Disabled reports that the profile turned crop detection off, so nothing
	// was sampled and the video keeps its full frame.
	Disabled            bool
	Samples             []CropSample
	SelectionReason     string
	CandidateFilter     string
	Filter              string
	SourceWidth         int
	SourceHeight        int
	OutputWidth         int
	OutputHeight        int
	RetainedAreaPercent float64
	RejectionReason     string
	NoOp                bool
	RawOutput           string
	RawCommand          []string
}

// VideoResult says what an encode did with the main video stream, and when
// it kept the source video, what made it. The values are stored on jobs:
// never rename or reuse one.
type VideoResult string

const (
	VideoResultEncoded VideoResult = "encoded"
	// VideoResultCopiedByFlow is a copy the flow asked for (video.copy).
	VideoResultCopiedByFlow VideoResult = "copied_by_flow"
	// VideoResultCopiedDolbyVision is a copy forced by a Dolby Vision
	// profile whose base layer does not play without the RPU.
	VideoResultCopiedDolbyVision VideoResult = "copied_dolby_vision"
	// VideoResultCopiedNoFit is a copy because the CRF search found no
	// setting that met the quality target and the size limit.
	VideoResultCopiedNoFit VideoResult = "copied_no_fit"
	// VideoResultCopiedProcessed is a copy because anvil had already
	// processed the file, and the job only added subtitle files to it.
	VideoResultCopiedProcessed VideoResult = "copied_processed"
)

type EncodePlan struct {
	RenderDevice     string
	InputPath        string
	OutputPath       string
	ProfileName      ProfileName
	VideoCodec       string
	InputVideoCodec  string
	InputPixelFormat string
	InputWidth       int
	InputHeight      int
	// InputDurationSeconds is the probed duration of the input, 0 when the
	// plan was built without a probe.
	InputDurationSeconds float64
	Accelerator          string
	VideoCopy            bool
	VideoCopyReason      string
	// VideoResult is VideoResultEncoded unless VideoCopy, and then names
	// the first of the reasons that made the encode copy the video.
	VideoResult          VideoResult
	Preset               string
	BitDepth             int
	PixelFormat          string
	CRF                  int
	CRFMin               int
	CRFMax               int
	SearchSamples        int
	SearchHardestSamples int
	SearchSampleDuration time.Duration
	Metric               QualityMetric
	Target               float64
	MinSavingsPercent    float64
	ForceEncodeOnNoFit   bool
	// SearchHintCRF is the CRF recent comparable encodes settled on, which
	// the search tries early when HasSearchHint is set. It only changes the
	// order of trials, never what a trial accepts, so it is left out of
	// everything persisted or fingerprinted.
	SearchHintCRF            int
	HasSearchHint            bool
	Threads                  int
	Container                string
	CropFilter               string
	CropPolicy               CropPolicy
	VideoSelectionApplied    bool
	VideoStreamIndex         int
	AudioSelectionApplied    bool
	AudioStreamIndexes       []int
	SubtitleSelectionApplied bool
	SubtitleStreamIndexes    []int
	// SubtitleFiles are further inputs, one subtitle file each, written as
	// subtitle tracks behind SubtitleStreamIndexes.
	SubtitleFiles []SubtitleFile
	// SubtitleFileTags restores the mark of the kept tracks an earlier job
	// embedded from a file when MetadataMode strips, as TrackLanguages
	// restores languages. Index counts among the subtitle tracks written.
	SubtitleFileTags []SubtitleFileTag
	MetadataMode     MetadataMode
	TrackTitleMode   TrackTitleMode
	TrackTitles      []TrackTitle
	// TrackLanguages restores the language of each written stream when
	// MetadataMode strips: ffmpeg drops stream tags along with the
	// container's, and a track without a language cannot be chosen by one.
	TrackLanguages []TrackLanguage
	AttachmentMode MetadataMode
	// AttachmentCount is the number of probed attachment streams copied when
	// AttachmentMode preserves them, so MetadataMode strip can restore each
	// attachment's filename and mimetype tags individually.
	AttachmentCount int
	// ClearStreamTags lists extra probed statistics tags (such as
	// language-suffixed Matroska BPS-deu tags) to clear on re-encoded streams.
	ClearStreamTags []StreamTag
	ChapterMode     MetadataMode
	FFmpegArgs      []string
	Color           VideoColor

	// QualityMode is fixed when CRF comes straight from the profile; the
	// search range, samples, metric, and savings floor are then unused.
	QualityMode VideoQualityMode
	// AudioTracks says how each selected audio stream is written. A selected
	// stream without an entry is copied.
	AudioTracks []AudioTrackPlan
}

type TrackTitle struct {
	Type  string
	Index int
	Title string
}

// StreamTag identifies one tag key on an ffmpeg output stream specifier
// (such as "v:0" or "a:1").
type StreamTag struct {
	Stream string
	Key    string
}

// TrackLanguage is the language tag of one output stream. Type is ffmpeg's
// stream type letter and Index counts within that type.
type TrackLanguage struct {
	Type     string
	Index    int
	Language string
}

type ValidationResult struct {
	OK                          bool
	SourceDurationSeconds       float64
	SourceSizeBytes             int64
	OutputDurationSeconds       float64
	OutputSizeBytes             int64
	SizeSavingsBytes            int64
	SizeSavingsPercent          float64
	OutputVideoStreamCount      int
	OutputAudioStreamCount      int
	OutputSubtitleStreamCount   int
	ExpectedVideoCodec          string
	OutputVideoCodec            string
	ExpectedVideoPixelFormat    string
	OutputVideoPixelFormat      string
	SourceAudioStreamCount      int
	ExpectedAudioStreamCount    int
	SourceSubtitleStreamCount   int
	ExpectedSubtitleStreamCount int
	AnvilProcessedMarkerPresent bool
	// EmbeddedSubtitleFiles lists the subtitle files of the plan, by their
	// mark (marker.SubtitleFileMark), that the output holds as tracks. The
	// publish step deletes no file that is not listed here.
	EmbeddedSubtitleFiles   []string
	SourceHDRColorTransfer  string
	OutputHDRColorTransfer  string
	SourceHDRColorPrimaries string
	OutputHDRColorPrimaries string
	SourceDolbyVision       string
	OutputDolbyVision       string
	Errors                  []string
}

type JobMetadata struct {
	OriginalLanguage            string
	CropFilter                  string
	StreamCleanupDisabled       bool
	StreamCleanupDisabledReason string
}

// VideoColor is the color signalling an encode tags its video with, using
// FFmpeg's names (tv, bt2020nc, smpte2084, bt2020, ...).
type VideoColor struct {
	Range     string
	Space     string
	Transfer  string
	Primaries string
}

// EffectiveVideoProfile returns the video settings for this job after
// source-dependent overrides are applied: the base profile, then the
// override matching the source video codec family (hevc, h264, av1, ...).
func EffectiveVideoProfile(profile Profile, metadata JobMetadata, sourceVideoCodec string) VideoProfile {
	video := profile.Video
	codec := strings.ToLower(strings.TrimSpace(sourceVideoCodec))
	if codec != "" {
		if override, ok := profile.Video.Overrides[codec]; ok {
			video = applyVideoOverride(video, override)
		}
	}
	return video
}

func applyVideoOverride(video VideoProfile, override VideoOverride) VideoProfile {
	if override.Codec != nil {
		video.Codec = *override.Codec
	}
	if override.Accelerator != nil {
		video.Accelerator = *override.Accelerator
	}
	if override.Preset != nil {
		video.Preset = *override.Preset
	}
	if override.BitDepth != nil {
		video.BitDepth = *override.BitDepth
	}
	if override.CRFMin != nil {
		video.CRFMin = *override.CRFMin
	}
	if override.CRFMax != nil {
		video.CRFMax = *override.CRFMax
	}
	if override.Metric != nil {
		video.Metric = *override.Metric
	}
	if override.Target != nil {
		video.Target = *override.Target
	}
	if override.MinSavingsPercent != nil {
		video.MinSavingsPercent = *override.MinSavingsPercent
	}
	if override.ForceEncodeOnNoFit != nil {
		video.ForceEncodeOnNoFit = *override.ForceEncodeOnNoFit
	}
	if override.SkipEncode != nil {
		video.SkipEncode = *override.SkipEncode
	}
	video.FFmpegArgs = append(append([]string(nil), video.FFmpegArgs...), override.FFmpegArgs...)
	return video
}

// EncodeHistoryQuery selects the most recent completed jobs of one library
// that encoded the video of a source with the given codec and frame size.
type EncodeHistoryQuery struct {
	Library    LibraryName
	VideoCodec string
	Width      int
	Height     int
	// Artifact names the attempt event whose payload each entry carries.
	Artifact string
	Limit    int
}

// EncodeHistoryEntry is one job EncodeHistoryQuery selected, as the latest
// of its attempts that succeeded recorded it.
type EncodeHistoryEntry struct {
	JobID JobID
	// RelativePath is the input's path in the library, as mediapath.Relative
	// gives it.
	RelativePath string
	// ResolvedProfile is the attempt's resolved profile JSON, and
	// ArtifactPayload the payload of its latest event named by the query's
	// Artifact, empty when it recorded none.
	ResolvedProfile []byte
	ArtifactPayload []byte
}
