package flowstep

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/zekurio/anvil/pkg/audio"
	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/ffmpeg"
	"github.com/zekurio/anvil/pkg/flow"
	"github.com/zekurio/anvil/pkg/language"
	"github.com/zekurio/anvil/pkg/pipeline"
	"github.com/zekurio/anvil/pkg/sidecar"
	"github.com/zekurio/anvil/pkg/subtitle"
	"github.com/zekurio/anvil/pkg/video"
)

// StepName is the step's event name.
const StepName = "flow"

// ArtifactName is the attempt-event name the resolution is recorded under.
const ArtifactName = "flow-resolution"

// ErrSkipped ends the pipeline when the flow reached a skip node. It wraps
// pipeline.ErrStop: the step succeeded, and what it decided is that nothing
// else is to happen to the file.
var ErrSkipped = fmt.Errorf("the flow ended at a skip node: %w", pipeline.ErrStop)

// Block evaluates job.Flow against the file's library and path, the probe,
// and the job metadata. On a
// process outcome it sets job.Profile; on a skip outcome it returns
// ErrSkipped. Either way job.FlowResolution says what was decided and why.
//
// An input anvil already processed (job.ProcessedInput) gets the profile
// flow.ProcessedProfile leaves of what the flow resolved, or
// pipeline.ErrProcessedInput when that is nothing.
//
// The step is not checkpointed. Evaluating a flow costs nothing, and it is a
// pure function of the flow, the file's place, the probe, and the metadata, so running it again
// on every attempt is what keeps a resumed attempt honest: the profile it
// continues with is the one the flow gives now.
type Block struct {
	EncoderCapabilities func() ffmpeg.EncoderCapabilities
}

func (Block) Name() string {
	return StepName
}

func (b Block) Run(_ context.Context, job *pipeline.JobContext) error {
	if job.Probe == nil {
		return errors.New("the flow needs the probe of the input, and none has run")
	}
	if len(job.Flow.Graph) == 0 {
		return errors.New("the attempt has no flow to evaluate")
	}
	var graph flow.Graph
	if err := json.Unmarshal(job.Flow.Graph, &graph); err != nil {
		return fmt.Errorf("decode flow %q: %w", job.Flow.Name, err)
	}
	var subtitleFiles []flow.SubtitleFileFact
	if flow.ChecksSubtitleFiles(graph) {
		var err error
		subtitleFiles, err = SubtitleFileFacts(job.InputPath)
		if err != nil {
			return err
		}
	}
	resolution, err := flow.Evaluate(graph, flow.Facts{
		Library:       job.Library.Name,
		RelativePath:  relativePath(job.Library.Path, job.InputPath),
		Probe:         *job.Probe,
		Metadata:      job.Metadata,
		SubtitleFiles: subtitleFiles,
	})
	if err != nil {
		return fmt.Errorf("flow %q: %w", job.Flow.Name, err)
	}
	profile := resolution.Profile
	if job.ProcessedInput != "" {
		// What the flow does to a fresh file is not what happens to this
		// one. A skip, or a profile that embeds no subtitle files, leaves
		// nothing to do, and the job is skipped as already processed, as it
		// was before the flow ever saw such a file: no resolution is put on
		// record that reads as if the flow had decided it.
		narrowed, plan, ok := flow.ProcessedProfile(profile)
		if resolution.Outcome == flow.OutcomeSkip || !ok {
			return pipeline.ErrProcessedInput
		}
		profile, resolution.Plan = narrowed, plan
	}
	job.FlowResolution = &domain.FlowResolution{
		FlowID:    job.Flow.ID,
		FlowName:  job.Flow.Name,
		Revision:  job.Flow.Revision,
		Outcome:   string(resolution.Outcome),
		Path:      resolution.Path,
		Decisions: resolution.Decisions,
		Plan:      resolution.Plan,
	}
	if resolution.Outcome == flow.OutcomeSkip {
		return ErrSkipped
	}

	source, found := domain.PrimaryVideoStream(job.Probe.Streams)
	settings := domain.EffectiveVideoProfile(profile, job.Metadata, source.Codec)
	copyVideo, _ := ffmpeg.VideoCopyState(settings, source, nil)
	// A copied video is never cropped, so crop detection would only spend
	// time decoding it. This covers a Dolby Vision profile 5 or 10.0 source,
	// which is copied whatever the flow resolved.
	if found && copyVideo {
		profile.Crop.Disabled = true
	}
	if b.EncoderCapabilities != nil {
		capabilities := b.EncoderCapabilities()
		if found && !copyVideo && capabilities.RenderDevice == job.RenderDevice {
			encoder := video.ResolveEncoder(settings.Codec, settings.Accelerator)
			if reason := capabilities.Unavailable(encoder, video.NormalizeBitDepth(settings.BitDepth)); reason != "" {
				return fmt.Errorf("encoder %s is unavailable on this host: %s", encoder, reason)
			}
		}
	}
	if name := strings.TrimSpace(job.Flow.Name); name != "" {
		profile.Name = domain.ProfileName(name)
	}
	job.Profile = profile
	DisableUnsafeStreamCleanup(profile, &job.Metadata)
	return nil
}

// SubtitleFileFacts lists the supported subtitle files beside videoPath as
// flow facts for check.subtitle_files, treating a missing directory as none.
func SubtitleFileFacts(videoPath string) ([]flow.SubtitleFileFact, error) {
	if videoPath == "" {
		return nil, nil
	}
	entries, err := sidecar.Files(videoPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("list subtitle files for %q: %w", videoPath, err)
	}
	video := filepath.Base(videoPath)
	facts := make([]flow.SubtitleFileFact, 0, len(entries))
	for _, entry := range entries {
		name := sidecar.ParseName(video, entry.Name)
		facts = append(facts, flow.SubtitleFileFact{
			Name:     entry.Name,
			Language: name.Language,
			Valid:    name.Problem == "",
		})
	}
	return facts, nil
}

// relativePath is the input's slash-separated path below the library root,
// or "" when it does not lie below it. The source's own relative path names
// a whole package in a download folder, not the file a job encodes.
func relativePath(root, input string) string {
	relative, err := filepath.Rel(filepath.Clean(root), filepath.Clean(input))
	if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return ""
	}
	return filepath.ToSlash(relative)
}

// Artifact records the resolution on every attempt, also on one the flow
// skipped: it is the only record of why a file was left alone.
func (Block) Artifact(job *pipeline.JobContext) (pipeline.ArtifactReport, bool) {
	if job == nil || job.FlowResolution == nil {
		return pipeline.ArtifactReport{}, false
	}
	resolution := job.FlowResolution
	message := fmt.Sprintf("%s (revision %d): %s via %s",
		resolution.FlowName, resolution.Revision, resolution.Outcome, strings.Join(resolution.Path, " → "))
	return pipeline.ArtifactReport{Name: ArtifactName, Message: message, Payload: resolution}, true
}

// SkipReason says in one line why a flow skipped a file: the last condition
// on the path is what sent it to the skip node.
func SkipReason(resolution *domain.FlowResolution) string {
	if resolution == nil {
		return "skipped by the flow"
	}
	reason := fmt.Sprintf("skipped by flow %q", resolution.FlowName)
	if len(resolution.Decisions) == 0 {
		return reason
	}
	return reason + ": " + resolution.Decisions[len(resolution.Decisions)-1]
}

// DecodeResolution decodes a recorded "flow-resolution" artifact.
func DecodeResolution(payload []byte) (domain.FlowResolution, error) {
	var resolution domain.FlowResolution
	if err := json.Unmarshal(payload, &resolution); err != nil {
		return domain.FlowResolution{}, fmt.Errorf("decode flow resolution: %w", err)
	}
	return resolution, nil
}

// DisableUnsafeStreamCleanup records why the original-language rules cannot
// run when the profile depends on an original language nobody could name.
// Dropping tracks on a guess is how the only useful audio track gets lost.
// It never turns cleanup off for the whole job: the audio and subtitle
// selectors each guard only the rules of their own kind, so an "orig" among
// the audio languages leaves an explicit subtitle filter in force, and the
// reverse. Subtitles that are all removed need no language at all.
func DisableUnsafeStreamCleanup(profile domain.Profile, metadata *domain.JobMetadata) {
	if metadata == nil || language.Normalize(metadata.OriginalLanguage) != "" || !usesOriginalLanguage(profile) {
		return
	}
	if metadata.StreamCleanupDisabledReason == "" {
		metadata.StreamCleanupDisabledReason = "original language metadata is unavailable"
	}
}

func usesOriginalLanguage(profile domain.Profile) bool {
	return audio.NeedsOriginalLanguage(profile.Audio) ||
		(!profile.Subtitles.RemoveAll && subtitle.NeedsOriginalLanguage(profile.Subtitles))
}
