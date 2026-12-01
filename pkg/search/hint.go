package search

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/ffmpeg"
	"github.com/zekurio/anvil/pkg/mediapath"
	"github.com/zekurio/anvil/pkg/pipeline"
	"github.com/zekurio/anvil/pkg/video"
)

// History lists a library's recent completed encodes, newest first.
type History interface {
	RecentEncodes(ctx context.Context, query domain.EncodeHistoryQuery) ([]domain.EncodeHistoryEntry, error)
}

const (
	// hintHistoryLimit bounds how many recent encodes a hint looks at.
	hintHistoryLimit = 50
	// hintMedianOf is how many of the most recent matching searches the
	// hint is the median of.
	hintMedianOf = 5
)

// crfHint is a warm start for a search: the median CRF recent searches of
// comparable sources settled on.
type crfHint struct {
	crf, from  int
	sameFolder bool
}

func (h crfHint) String() string {
	scope := "in the library"
	if h.sameFolder {
		scope = "in the same folder"
	}
	return fmt.Sprintf("hint crf %d from %d recent encodes %s", h.crf, h.from, scope)
}

// lookupHint finds the hint for a job's search. Comparable means the same
// library, source codec, and frame size, and a search with the same encoder,
// preset, bit depth, encoder options, metric, and target. Searches of files
// in the job's own folder, often the episodes of one season, are preferred
// to the rest of the library.
func lookupHint(ctx context.Context, history History, job *pipeline.JobContext, plan domain.EncodePlan) (crfHint, bool, error) {
	if job.Probe == nil {
		return crfHint{}, false, nil
	}
	stream, ok := domain.PrimaryVideoStream(job.Probe.Streams)
	if !ok {
		return crfHint{}, false, nil
	}
	entries, err := history.RecentEncodes(ctx, domain.EncodeHistoryQuery{
		Library: job.Job.LibraryName, VideoCodec: stream.Codec, Width: stream.Width, Height: stream.Height,
		Artifact: SelectionArtifact, Limit: hintHistoryLimit,
	})
	if err != nil {
		return crfHint{}, false, fmt.Errorf("look up recent encodes: %w", err)
	}
	folder := filepath.Dir(mediapath.Relative(job.Source, job.Asset))
	var library, sameFolder []int
	for _, entry := range entries {
		crf, ok := searchedCRF(entry, stream, plan)
		if !ok {
			continue
		}
		library = append(library, crf)
		if filepath.Dir(entry.RelativePath) == folder {
			sameFolder = append(sameFolder, crf)
		}
	}
	hint := crfHint{sameFolder: len(sameFolder) > 0}
	crfs := library
	if hint.sameFolder {
		crfs = sameFolder
	}
	if len(crfs) == 0 {
		return crfHint{}, false, nil
	}
	crfs = slices.Clone(crfs[:min(len(crfs), hintMedianOf)])
	slices.Sort(crfs)
	// The lower median: of two middle values, the higher-quality one.
	hint.crf, hint.from = crfs[(len(crfs)-1)/2], len(crfs)
	if hint.crf < plan.CRFMin || hint.crf > plan.CRFMax {
		return crfHint{}, false, nil
	}
	return hint, true, nil
}

// searchedCRF is the CRF a past search selected, when it searched with the
// settings plan searches with. Its profile is planned against the job's own
// source stream, which the history query matched on codec and frame size, so
// both sides are resolved by the same code.
func searchedCRF(entry domain.EncodeHistoryEntry, stream domain.MediaStream, plan domain.EncodePlan) (int, bool) {
	var selection selectionPayload
	if err := json.Unmarshal(entry.ArtifactPayload, &selection); err != nil {
		return 0, false
	}
	// A forced CRF is not where quality met the target.
	if selection.Mode != domain.VideoQualitySearch || selection.SkipReason != "" || selection.ForcedReason != "" || selection.Metric != plan.Metric {
		return 0, false
	}
	var profile domain.Profile
	if err := json.Unmarshal(entry.ResolvedProfile, &profile); err != nil {
		return 0, false
	}
	past, err := ffmpeg.BuildPlanFromRequest(ffmpeg.BuildPlanRequest{
		Profile: profile, InputPath: "history", OutputPath: "history",
		Probe: &domain.ProbeResult{Streams: []domain.MediaStream{stream}},
	})
	if err != nil || past.VideoCopy || past.QualityMode == domain.VideoQualityFixed {
		return 0, false
	}
	same := past.VideoCodec == plan.VideoCodec && past.Accelerator == plan.Accelerator &&
		effectivePreset(past) == effectivePreset(plan) && past.BitDepth == plan.BitDepth &&
		past.Metric == plan.Metric && past.Target == plan.Target &&
		slices.Equal(past.FFmpegArgs, plan.FFmpegArgs)
	return selection.CRF, same
}

func effectivePreset(plan domain.EncodePlan) string {
	if plan.Preset != "" {
		return plan.Preset
	}
	encoder, ok := video.EncoderByName(plan.VideoCodec)
	if !ok {
		return ""
	}
	return encoder.Speed.Default
}
