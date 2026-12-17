package subtitle

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/language"
	"github.com/zekurio/anvil/pkg/marker"
	"github.com/zekurio/anvil/pkg/pipeline"
	"github.com/zekurio/anvil/pkg/sidecar"
)

const OriginalLanguageToken = "orig"

type Selector struct{}

// Select decides which subtitle tracks of the input a job keeps. files is
// what the job decided about the subtitle files beside the input
// (sidecar.Inspector), and the zero value for a profile that embeds none.
//
// Under a profile that embeds subtitle files, a track an earlier job embedded
// from a file is not judged by the rules for the input's own tracks, as the
// file itself was not: it stays, unless a newer file of the same name takes
// its place. A language such a track or a file brings is not missing, and
// satisfies a language list that no track of the input matches.
func (Selector) Select(probe *domain.ProbeResult, profile domain.SubtitleProfile, metadata domain.JobMetadata, files sidecar.Selection) (domain.SubtitleSelection, error) {
	if probe == nil {
		return domain.SubtitleSelection{}, errors.New("subtitle selection requires probe result")
	}
	subtitleStreams := subtitleStreams(probe.Streams)
	requested := requestedLanguages(profile, metadata)
	selection := domain.SubtitleSelection{
		OriginalLanguage: language.Normalize(metadata.OriginalLanguage),
		LanguagesToKeep:  resolvedLanguages(requested),
		Files:            files.Embed,
		SeenFiles:        files.Seen,
	}
	decision := domain.StreamSelectionDecision{
		Kind:               domain.StreamKindSubtitle,
		OriginalLanguage:   selection.OriginalLanguage,
		RequestedLanguages: configuredLanguages(profile.LanguagesToKeep),
		ResolvedLanguages:  selection.LanguagesToKeep,
		Files:              files.Decisions,
	}
	// Every path below fills in this one record, including the fail_job
	// fallback that also returns an error.
	selection.Decision = &decision
	// brought are the languages the subtitle files add, and further down the
	// ones the tracks embedded from files hold.
	brought := make([]domain.StreamDecision, 0, len(files.Embed))
	for _, file := range files.Embed {
		brought = append(brought, domain.StreamDecision{ResolvedLanguage: file.Language})
	}
	missing := func(judged []domain.StreamDecision) []string {
		return domain.MissingRequestedLanguages(selection.LanguagesToKeep, append(slices.Clone(judged), brought...))
	}
	if len(subtitleStreams) == 0 {
		decision.Rule = domain.StreamSelectionRuleNoStreams
		// Every requested language is trivially missing when the source has no
		// subtitles at all; report it so the warning fires here too.
		decision.MissingLanguages = missing(nil)
		return selection, nil
	}
	decision.Streams = make([]domain.StreamDecision, 0, len(subtitleStreams))
	keep := func(position int, reason domain.StreamDecisionReason) {
		decision.Streams[position].Kept = true
		decision.Streams[position].Reason = reason
		// The tracks are judged in groups, and written in the order of the
		// input.
		selection.StreamIndexes = append(selection.StreamIndexes, subtitleStreams[position].Index)
		slices.Sort(selection.StreamIndexes)
	}
	// own are the positions of the tracks the rules below judge.
	own := make([]int, 0, len(subtitleStreams))
	for position, stream := range subtitleStreams {
		record := domain.NewStreamDecision(stream)
		record.ResolvedLanguage = streamLanguage(stream.Language, selection.OriginalLanguage, profile.UnknownAsOriginal)
		decision.Streams = append(decision.Streams, record)
		_, _, fromFile := marker.SubtitleFile(stream)
		switch {
		case !profile.Files.Embed || !fromFile:
			own = append(own, position)
		case slices.Contains(files.Replaced, stream.Index):
			decision.Streams[position].Reason = domain.StreamDroppedReplacedByFile
		default:
			keep(position, domain.StreamKeptEmbeddedFile)
			brought = append(brought, record)
		}
	}
	if len(own) == 0 {
		decision.Rule = domain.StreamSelectionRuleNoStreams
		decision.MissingLanguages = missing(nil)
		return selection, nil
	}
	if profile.RemoveAll {
		decision.Rule = domain.StreamSelectionRuleRemoveAll
		for _, position := range own {
			decision.Streams[position].Reason = domain.StreamDroppedRemoveAll
		}
		return selection, nil
	}

	// candidates are the positions the remaining rules judge. Image-based
	// tracks leave before any of them, so neither a disabled cleanup nor a
	// fallback can bring one back.
	candidates := make([]int, 0, len(own))
	judged := make([]domain.StreamDecision, 0, len(own))
	for _, position := range own {
		if profile.DropBitmap && bitmap(subtitleStreams[position]) {
			decision.Streams[position].Reason = domain.StreamDroppedBitmap
			continue
		}
		candidates = append(candidates, position)
		judged = append(judged, decision.Streams[position])
	}
	if len(candidates) == 0 {
		decision.Rule = domain.StreamSelectionRuleBitmapOnly
		decision.MissingLanguages = missing(nil)
		return selection, nil
	}
	if reason, disabled := cleanupDisabled(profile, metadata, selection); disabled {
		decision.Rule = domain.StreamSelectionRuleCleanupDisabled
		decision.CleanupDisabledReason = reason
		for _, position := range candidates {
			keep(position, domain.StreamKeptCleanupDisabled)
		}
		return selection, nil
	}
	// A profile without languages keeps every track. That is what it asks
	// for, not a disabled cleanup, so it is recorded without a warning.
	if len(selection.LanguagesToKeep) == 0 {
		decision.Rule = domain.StreamSelectionRuleKeepAll
		for _, position := range candidates {
			keep(position, domain.StreamKeptKeepAll)
		}
		return selection, nil
	}

	wanted := languageSet(selection.LanguagesToKeep)
	matched := slices.ContainsFunc(brought, func(record domain.StreamDecision) bool { return wanted[record.ResolvedLanguage] })
	for _, position := range candidates {
		stream := subtitleStreams[position]
		record := &decision.Streams[position]
		switch {
		case !wanted[record.ResolvedLanguage]:
			record.Reason = domain.StreamDroppedLanguage
		case !profile.KeepForced && forced(stream):
			record.Reason = domain.StreamDroppedForced
		case !profile.KeepSDH && sdh(stream):
			record.Reason = domain.StreamDroppedSDH
		case !profile.KeepCommentary && commentary(stream):
			record.Reason = domain.StreamDroppedCommentary
		default:
			keep(position, keepReason(*record, requested, selection.OriginalLanguage))
			matched = true
		}
	}
	// A language that only exists as a dropped image-based track is missing.
	decision.MissingLanguages = missing(judged)
	if matched {
		decision.Rule = domain.StreamSelectionRuleLanguageFilter
		return selection, nil
	}

	switch profile.Fallback {
	case domain.StreamFallbackFailJob:
		decision.Rule = domain.StreamSelectionRuleFallbackFailJob
		return selection, fmt.Errorf("no subtitle streams matched languages %v", selection.LanguagesToKeep)
	case domain.StreamFallbackKeepFirst:
		decision.Rule = domain.StreamSelectionRuleFallbackKeepFirst
		keep(candidates[0], domain.StreamKeptFallbackKeepFirst)
	default:
		decision.Rule = domain.StreamSelectionRuleFallbackKeepAll
		for _, position := range candidates {
			keep(position, domain.StreamKeptFallbackKeepAll)
		}
	}
	return selection, nil
}

// bitmap reports whether the track is image-based. These are the subtitle
// codecs ffmpeg flags as bitmap, by their ffprobe names.
func bitmap(stream domain.MediaStream) bool {
	switch strings.ToLower(strings.TrimSpace(stream.Codec)) {
	case "hdmv_pgs_subtitle", "dvd_subtitle", "dvb_subtitle", "xsub":
		return true
	default:
		return false
	}
}

// Block is the subtitle-cleanup step: it decides which subtitle tracks of
// the input stay, and which subtitle files beside it become tracks.
type Block struct {
	Selector Selector
	// Files inspects the subtitle files beside the input. Its zero value
	// runs the real ffprobe.
	Files sidecar.Inspector
	// PrepareStagingDir creates the per-attempt staging directory when a
	// subtitle file is staged for ffmpeg. Nil skips persistent staging.
	PrepareStagingDir func(*pipeline.JobContext) (string, error)
}

func (Block) Name() string {
	return "subtitle-cleanup"
}

func (b Block) Run(ctx context.Context, job *pipeline.JobContext) error {
	var files sidecar.Selection
	if job.Profile.Subtitles.Files.Embed {
		inspector := b.Files
		var subDir string
		if inspector.StageDir == "" && b.PrepareStagingDir != nil {
			// Only create the staging directory when subtitle files actually
			// sit beside the video, so a processed input with none touches
			// nothing under temp_dir.
			entries, err := sidecar.Files(job.InputPath)
			if err != nil {
				return fmt.Errorf("inspect the subtitle files beside the input: %w", err)
			}
			if len(entries) > 0 {
				dir, err := b.PrepareStagingDir(job)
				if err != nil {
					return fmt.Errorf("prepare subtitle staging dir: %w", err)
				}
				subDir = filepath.Join(dir, "subtitles")
				inspector.StageDir = subDir
			}
		}
		found, err := inspector.Select(ctx, job.Profile.Subtitles.Files, job.InputPath, job.Probe)
		if err != nil {
			if subDir != "" {
				_ = os.RemoveAll(subDir) //nolint:errcheck // best-effort scratch cleanup on error
			}
			return fmt.Errorf("inspect the subtitle files beside the input: %w", err)
		}
		if len(found.Embed) == 0 && subDir != "" {
			_ = os.RemoveAll(subDir) //nolint:errcheck // nothing staged to keep
		}
		files = found
	}
	selection, err := b.Selector.Select(job.Probe, job.Profile.Subtitles, job.Metadata, files)
	if selection.Decision == nil {
		return err
	}
	if job.ProcessedInput != "" {
		selection.Decision.Rule = domain.StreamSelectionRuleProcessed
		if len(selection.Files) == 0 {
			// Nothing to add leaves nothing to do. What was decided about
			// each file is still put on record: it is the only place that
			// says why a file beside the video is not in it.
			if len(files.Seen) > 0 {
				job.Subtitles = &selection
				pipeline.LogStreamSelection(job, *selection.Decision)
			}
			return pipeline.ErrProcessedInput
		}
	}
	// A fail_job fallback returns both a decision and an error. The decision is
	// attached anyway because it is the only record of why nothing matched, and
	// the pipeline aborts on the returned error before any later block can read
	// the empty selection.
	job.Subtitles = &selection
	pipeline.LogStreamSelection(job, *selection.Decision)
	return err
}

// Decision exposes the selection record so the pipeline runner can persist it
// as an attempt event. Dropped tracks leave no trace once the source file is
// deleted, so the decision has to be recoverable from Anvil alone.
func (Block) Decision(job *pipeline.JobContext) (domain.StreamSelectionDecision, bool) {
	if job == nil || job.Subtitles == nil || job.Subtitles.Decision == nil {
		return domain.StreamSelectionDecision{}, false
	}
	return *job.Subtitles.Decision, true
}

// cleanupDisabled reports why the language rules cannot be trusted for this
// job. A profile that names no language at all is not such a case.
func cleanupDisabled(profile domain.SubtitleProfile, metadata domain.JobMetadata, selection domain.SubtitleSelection) (string, bool) {
	switch {
	case metadata.StreamCleanupDisabled:
		reason := strings.TrimSpace(metadata.StreamCleanupDisabledReason)
		if reason == "" {
			reason = "stream cleanup disabled for job"
		}
		return reason, true
	case selection.OriginalLanguage == "" && NeedsOriginalLanguage(profile):
		// Only this stream kind's own rules decide: an "orig" among the other
		// kind's languages, or a blank language without such a rule, leaves
		// these rules in force.
		if reason := strings.TrimSpace(metadata.StreamCleanupDisabledReason); reason != "" {
			return reason, true
		}
		return "original language is unavailable", true
	default:
		return "", false
	}
}

// NeedsOriginalLanguage reports whether the profile's language rules depend
// on knowing the original language: it keeps "orig", or it filters by
// language and counts untagged tracks as the original.
func NeedsOriginalLanguage(profile domain.SubtitleProfile) bool {
	if requiresOriginalLanguage(profile) {
		return true
	}
	return profile.UnknownAsOriginal && len(configuredLanguages(profile.LanguagesToKeep)) > 0
}

// requestedLanguage links a configured token to the language it resolves to,
// so a kept stream can report whether it matched an explicit language or the
// original-language token.
type requestedLanguage struct {
	Token    string
	Language string
}

func requestedLanguages(profile domain.SubtitleProfile, metadata domain.JobMetadata) []requestedLanguage {
	original := language.Normalize(metadata.OriginalLanguage)
	result := make([]requestedLanguage, 0, len(profile.LanguagesToKeep))
	for _, value := range profile.LanguagesToKeep {
		token := strings.TrimSpace(strings.ToLower(value))
		if token == "" {
			continue
		}
		resolved := original
		if token != OriginalLanguageToken {
			resolved = language.Normalize(token)
		}
		if resolved == "" {
			continue
		}
		index := slices.IndexFunc(result, func(entry requestedLanguage) bool { return entry.Language == resolved })
		if index < 0 {
			result = append(result, requestedLanguage{Token: token, Language: resolved})
			continue
		}
		if result[index].Token == OriginalLanguageToken && token != OriginalLanguageToken {
			result[index].Token = token
		}
	}
	return result
}

func resolvedLanguages(requested []requestedLanguage) []string {
	result := make([]string, 0, len(requested))
	for _, entry := range requested {
		result = append(result, entry.Language)
	}
	return result
}

func configuredLanguages(values []string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(strings.ToLower(value))
		if value != "" && !slices.Contains(result, value) {
			result = append(result, value)
		}
	}
	return result
}

func keepReason(record domain.StreamDecision, requested []requestedLanguage, originalLanguage string) domain.StreamDecisionReason {
	if originalLanguage != "" && record.ResolvedLanguage == originalLanguage && language.IsUnknown(record.Language) {
		return domain.StreamKeptUnknownAsOriginal
	}
	for _, entry := range requested {
		if entry.Language != record.ResolvedLanguage {
			continue
		}
		if entry.Token == OriginalLanguageToken {
			return domain.StreamKeptOriginalLanguage
		}
		return domain.StreamKeptLanguageMatch
	}
	return domain.StreamKeptLanguageMatch
}

func requiresOriginalLanguage(profile domain.SubtitleProfile) bool {
	for _, value := range profile.LanguagesToKeep {
		if strings.EqualFold(strings.TrimSpace(value), OriginalLanguageToken) {
			return true
		}
	}
	return false
}

func subtitleStreams(streams []domain.MediaStream) []domain.MediaStream {
	var result []domain.MediaStream
	for _, stream := range streams {
		if stream.Type == "subtitle" {
			result = append(result, stream)
		}
	}
	return result
}

func streamLanguage(value string, originalLanguage string, unknownAsOriginal bool) string {
	if unknownAsOriginal && originalLanguage != "" && language.IsUnknown(value) {
		return originalLanguage
	}
	return language.Normalize(value)
}

func languageSet(languages []string) map[string]bool {
	set := make(map[string]bool, len(languages))
	for _, language := range languages {
		if language != "" {
			set[language] = true
		}
	}
	return set
}

func forced(stream domain.MediaStream) bool {
	if stream.Disposition["forced"] {
		return true
	}
	return strings.Contains(strings.ToLower(stream.Title), "forced")
}

func sdh(stream domain.MediaStream) bool {
	if stream.Disposition["hearing_impaired"] || stream.Disposition["captions"] || stream.Disposition["descriptions"] {
		return true
	}
	title := strings.ToLower(stream.Title)
	return strings.Contains(title, "sdh") ||
		strings.Contains(title, "hearing impaired") ||
		strings.Contains(title, "closed caption")
}

func commentary(stream domain.MediaStream) bool {
	if stream.Disposition["comment"] || stream.Disposition["commentary"] {
		return true
	}
	title := strings.ToLower(stream.Title)
	return strings.Contains(title, "commentary") || strings.Contains(title, "commentar")
}
