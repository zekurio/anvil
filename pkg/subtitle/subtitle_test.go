package subtitle

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/marker"
	"github.com/zekurio/anvil/pkg/pipeline"
	"github.com/zekurio/anvil/pkg/process"
	"github.com/zekurio/anvil/pkg/sidecar"
)

func TestSelect(t *testing.T) {
	probe := &domain.ProbeResult{Streams: []domain.MediaStream{
		{Index: 0, Type: "video", Codec: "hevc"},
		{Index: 3, Type: "subtitle", Codec: "hdmv_pgs_subtitle", Language: "eng"},
		{Index: 4, Type: "subtitle", Codec: "subrip", Language: "deu"},
		{Index: 5, Type: "subtitle", Codec: "dvd_subtitle", Language: "deu"},
		{Index: 6, Type: "subtitle", Codec: "ass", Language: "jpn"},
	}}
	bitmapOnly := &domain.ProbeResult{Streams: []domain.MediaStream{
		{Index: 2, Type: "subtitle", Codec: "hdmv_pgs_subtitle", Language: "eng"},
		{Index: 3, Type: "subtitle", Codec: "dvb_subtitle", Language: "eng"},
		{Index: 4, Type: "subtitle", Codec: "XSUB", Language: "eng"},
	}}
	const (
		bitmap   = domain.StreamDroppedBitmap
		language = domain.StreamDroppedLanguage
	)
	tests := []struct {
		name        string
		probe       *domain.ProbeResult
		profile     domain.SubtitleProfile
		metadata    domain.JobMetadata
		files       sidecar.Selection
		wantRule    domain.StreamSelectionRule
		wantKept    []int
		wantReasons []domain.StreamDecisionReason
		wantMissing []string
		wantErr     bool
	}{
		{
			name:        "no languages keeps every track",
			probe:       probe,
			wantRule:    domain.StreamSelectionRuleKeepAll,
			wantKept:    []int{3, 4, 5, 6},
			wantReasons: []domain.StreamDecisionReason{domain.StreamKeptKeepAll, domain.StreamKeptKeepAll, domain.StreamKeptKeepAll, domain.StreamKeptKeepAll},
		},
		{
			name:        "remove all overrides languages and fallback",
			probe:       probe,
			profile:     domain.SubtitleProfile{RemoveAll: true, LanguagesToKeep: []string{"deu"}, Fallback: domain.StreamFallbackKeepAll, DropBitmap: true},
			wantRule:    domain.StreamSelectionRuleRemoveAll,
			wantReasons: []domain.StreamDecisionReason{domain.StreamDroppedRemoveAll, domain.StreamDroppedRemoveAll, domain.StreamDroppedRemoveAll, domain.StreamDroppedRemoveAll},
		},
		{
			name:     "remove all overrides a disabled cleanup",
			probe:    probe,
			profile:  domain.SubtitleProfile{RemoveAll: true, LanguagesToKeep: []string{"orig"}},
			metadata: domain.JobMetadata{StreamCleanupDisabled: true},
			wantRule: domain.StreamSelectionRuleRemoveAll,
			wantReasons: []domain.StreamDecisionReason{
				domain.StreamDroppedRemoveAll, domain.StreamDroppedRemoveAll, domain.StreamDroppedRemoveAll, domain.StreamDroppedRemoveAll,
			},
		},
		{
			name:        "drop bitmap without languages keeps the text tracks",
			probe:       probe,
			profile:     domain.SubtitleProfile{DropBitmap: true},
			wantRule:    domain.StreamSelectionRuleKeepAll,
			wantKept:    []int{4, 6},
			wantReasons: []domain.StreamDecisionReason{bitmap, domain.StreamKeptKeepAll, bitmap, domain.StreamKeptKeepAll},
		},
		{
			name:        "drop bitmap runs before the language rules",
			probe:       probe,
			profile:     domain.SubtitleProfile{DropBitmap: true, LanguagesToKeep: []string{"deu"}},
			wantRule:    domain.StreamSelectionRuleLanguageFilter,
			wantKept:    []int{4},
			wantReasons: []domain.StreamDecisionReason{bitmap, domain.StreamKeptLanguageMatch, bitmap, language},
		},
		{
			name:        "a language that only exists as a bitmap track is missing",
			probe:       probe,
			profile:     domain.SubtitleProfile{DropBitmap: true, LanguagesToKeep: []string{"eng"}, Fallback: domain.StreamFallbackKeepFirst},
			wantRule:    domain.StreamSelectionRuleFallbackKeepFirst,
			wantKept:    []int{4},
			wantReasons: []domain.StreamDecisionReason{bitmap, domain.StreamKeptFallbackKeepFirst, bitmap, language},
			wantMissing: []string{"eng"},
		},
		{
			name:        "keep-all fallback does not resurrect bitmap tracks",
			probe:       probe,
			profile:     domain.SubtitleProfile{DropBitmap: true, LanguagesToKeep: []string{"fra"}, Fallback: domain.StreamFallbackKeepAll},
			wantRule:    domain.StreamSelectionRuleFallbackKeepAll,
			wantKept:    []int{4, 6},
			wantReasons: []domain.StreamDecisionReason{bitmap, domain.StreamKeptFallbackKeepAll, bitmap, domain.StreamKeptFallbackKeepAll},
			wantMissing: []string{"fra"},
		},
		{
			name:        "a source with only bitmap tracks keeps none, whatever the fallback",
			probe:       bitmapOnly,
			profile:     domain.SubtitleProfile{DropBitmap: true, LanguagesToKeep: []string{"eng"}, Fallback: domain.StreamFallbackFailJob},
			wantRule:    domain.StreamSelectionRuleBitmapOnly,
			wantReasons: []domain.StreamDecisionReason{bitmap, bitmap, bitmap},
			wantMissing: []string{"eng"},
		},
		{
			name:        "a disabled cleanup still drops bitmap tracks",
			probe:       probe,
			profile:     domain.SubtitleProfile{DropBitmap: true, LanguagesToKeep: []string{"orig"}},
			metadata:    domain.JobMetadata{StreamCleanupDisabled: true},
			wantRule:    domain.StreamSelectionRuleCleanupDisabled,
			wantKept:    []int{4, 6},
			wantReasons: []domain.StreamDecisionReason{bitmap, domain.StreamKeptCleanupDisabled, bitmap, domain.StreamKeptCleanupDisabled},
		},
		{
			name:     "a disabled cleanup keeps every track otherwise",
			probe:    probe,
			profile:  domain.SubtitleProfile{LanguagesToKeep: []string{"orig"}},
			metadata: domain.JobMetadata{StreamCleanupDisabled: true},
			wantRule: domain.StreamSelectionRuleCleanupDisabled,
			wantKept: []int{3, 4, 5, 6},
			wantReasons: []domain.StreamDecisionReason{
				domain.StreamKeptCleanupDisabled, domain.StreamKeptCleanupDisabled, domain.StreamKeptCleanupDisabled, domain.StreamKeptCleanupDisabled,
			},
		},
		{
			name:        "language filter keeps bitmap tracks unless told otherwise",
			probe:       probe,
			profile:     domain.SubtitleProfile{LanguagesToKeep: []string{"deu"}},
			wantRule:    domain.StreamSelectionRuleLanguageFilter,
			wantKept:    []int{4, 5},
			wantReasons: []domain.StreamDecisionReason{language, domain.StreamKeptLanguageMatch, domain.StreamKeptLanguageMatch, language},
		},
		{
			// An "orig" among the audio languages records why the original
			// language is missing. It must not disable an explicit filter here.
			name:        "explicit languages ignore a missing original language",
			probe:       probe,
			profile:     domain.SubtitleProfile{LanguagesToKeep: []string{"deu"}},
			metadata:    domain.JobMetadata{StreamCleanupDisabledReason: "original language metadata is unavailable"},
			wantRule:    domain.StreamSelectionRuleLanguageFilter,
			wantKept:    []int{4, 5},
			wantReasons: []domain.StreamDecisionReason{language, domain.StreamKeptLanguageMatch, domain.StreamKeptLanguageMatch, language},
		},
		{
			name:     "original token without an original language disables cleanup",
			probe:    probe,
			profile:  domain.SubtitleProfile{LanguagesToKeep: []string{"orig"}},
			metadata: domain.JobMetadata{StreamCleanupDisabledReason: "sonarr metadata did not match input path or release title"},
			wantRule: domain.StreamSelectionRuleCleanupDisabled,
			wantKept: []int{3, 4, 5, 6},
			wantReasons: []domain.StreamDecisionReason{
				domain.StreamKeptCleanupDisabled, domain.StreamKeptCleanupDisabled, domain.StreamKeptCleanupDisabled, domain.StreamKeptCleanupDisabled,
			},
		},
		{
			name:     "unknown as original without an original language disables cleanup",
			probe:    probe,
			profile:  domain.SubtitleProfile{LanguagesToKeep: []string{"deu"}, UnknownAsOriginal: true},
			wantRule: domain.StreamSelectionRuleCleanupDisabled,
			wantKept: []int{3, 4, 5, 6},
			wantReasons: []domain.StreamDecisionReason{
				domain.StreamKeptCleanupDisabled, domain.StreamKeptCleanupDisabled, domain.StreamKeptCleanupDisabled, domain.StreamKeptCleanupDisabled,
			},
		},
		{
			name:        "fail-job fallback reports its decision with the error",
			probe:       probe,
			profile:     domain.SubtitleProfile{LanguagesToKeep: []string{"fra"}, Fallback: domain.StreamFallbackFailJob},
			wantRule:    domain.StreamSelectionRuleFallbackFailJob,
			wantReasons: []domain.StreamDecisionReason{language, language, language, language},
			wantMissing: []string{"fra"},
			wantErr:     true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			selection, err := (Selector{}).Select(tt.probe, tt.profile, tt.metadata, tt.files)
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, want error %v", err, tt.wantErr)
			}
			decision := selection.Decision
			if decision == nil || decision.Rule != tt.wantRule {
				t.Fatalf("decision = %+v, want rule %q", decision, tt.wantRule)
			}
			if !reflect.DeepEqual(selection.StreamIndexes, tt.wantKept) || !reflect.DeepEqual(decision.KeptIndexes(), append([]int{}, tt.wantKept...)) {
				t.Fatalf("kept = %v, decision kept = %v, want %v", selection.StreamIndexes, decision.KeptIndexes(), tt.wantKept)
			}
			reasons := make([]domain.StreamDecisionReason, 0, len(decision.Streams))
			for _, stream := range decision.Streams {
				reasons = append(reasons, stream.Reason)
			}
			if !reflect.DeepEqual(reasons, tt.wantReasons) {
				t.Fatalf("reasons = %v\nwant      %v", reasons, tt.wantReasons)
			}
			if !reflect.DeepEqual(decision.MissingLanguages, tt.wantMissing) {
				t.Fatalf("missing = %v, want %v", decision.MissingLanguages, tt.wantMissing)
			}
		})
	}
}

func TestSelectWithoutSubtitleStreams(t *testing.T) {
	probe := &domain.ProbeResult{Streams: []domain.MediaStream{{Index: 0, Type: "video"}}}
	selection, err := (Selector{}).Select(probe, domain.SubtitleProfile{RemoveAll: true, DropBitmap: true}, domain.JobMetadata{}, sidecar.Selection{})
	if err != nil || selection.Decision.Rule != domain.StreamSelectionRuleNoStreams || len(selection.StreamIndexes) != 0 {
		t.Fatalf("selection = %+v, %v", selection, err)
	}
}

func TestCleanupDisabledReportsTheRecordedReason(t *testing.T) {
	probe := &domain.ProbeResult{Streams: []domain.MediaStream{{Index: 1, Type: "subtitle", Codec: "subrip", Language: "eng"}}}
	metadata := domain.JobMetadata{StreamCleanupDisabledReason: "sonarr metadata did not match input path or release title"}
	selection, err := (Selector{}).Select(probe, domain.SubtitleProfile{LanguagesToKeep: []string{"orig"}}, metadata, sidecar.Selection{})
	if err != nil {
		t.Fatal(err)
	}
	if selection.Decision.CleanupDisabledReason != metadata.StreamCleanupDisabledReason {
		t.Fatalf("reason = %q", selection.Decision.CleanupDisabledReason)
	}
}

// fromFile is a subtitle track an earlier job embedded from a file.
func fromFile(index int, language, slot string) domain.MediaStream {
	return domain.MediaStream{
		Index: index, Type: "subtitle", Codec: "subrip", Language: language,
		Tags: map[string]string{"ANVIL.SUBTITLE_FILE": marker.SubtitleFileMark(slot, "aa")},
	}
}

func TestSelectWithSubtitleFiles(t *testing.T) {
	embedding := domain.SubtitleFilePolicy{Embed: true}
	probe := &domain.ProbeResult{Streams: []domain.MediaStream{
		{Index: 0, Type: "video"},
		{Index: 2, Type: "subtitle", Codec: "subrip", Language: "eng"},
		fromFile(3, "deu", "de.srt"),
		fromFile(4, "fra", "fr.srt"),
	}}
	french := sidecar.Selection{
		Embed:     []domain.SubtitleFile{{Name: "Movie.fr.srt", Slot: "fr.srt", Language: "fra"}},
		Replaced:  []int{4},
		Decisions: []domain.SubtitleFileDecision{{Name: "Movie.fr.srt", Embedded: true, Reason: domain.SubtitleFileEmbedded}},
	}
	const (
		fileTrack = domain.StreamKeptEmbeddedFile
		replaced  = domain.StreamDroppedReplacedByFile
	)
	tests := []struct {
		name        string
		profile     domain.SubtitleProfile
		files       sidecar.Selection
		wantRule    domain.StreamSelectionRule
		wantKept    []int
		wantReasons []domain.StreamDecisionReason
		wantMissing []string
		wantErr     bool
	}{
		{
			name:        "tracks from files stay, and a newer file replaces its track",
			profile:     domain.SubtitleProfile{Files: embedding},
			files:       french,
			wantRule:    domain.StreamSelectionRuleKeepAll,
			wantKept:    []int{2, 3},
			wantReasons: []domain.StreamDecisionReason{domain.StreamKeptKeepAll, fileTrack, replaced},
		},
		{
			name:        "remove all leaves the tracks from files",
			profile:     domain.SubtitleProfile{RemoveAll: true, Files: embedding},
			wantRule:    domain.StreamSelectionRuleRemoveAll,
			wantKept:    []int{3, 4},
			wantReasons: []domain.StreamDecisionReason{domain.StreamDroppedRemoveAll, fileTrack, fileTrack},
		},
		{
			name:        "the language list does not judge tracks from files",
			profile:     domain.SubtitleProfile{LanguagesToKeep: []string{"eng"}, Files: embedding},
			wantRule:    domain.StreamSelectionRuleLanguageFilter,
			wantKept:    []int{2, 3, 4},
			wantReasons: []domain.StreamDecisionReason{domain.StreamKeptLanguageMatch, fileTrack, fileTrack},
		},
		{
			// Without the file's track the fail_job fallback would end the job.
			name:        "a language a track from a file holds is neither missing nor a reason to fall back",
			profile:     domain.SubtitleProfile{LanguagesToKeep: []string{"deu"}, Fallback: domain.StreamFallbackFailJob, Files: embedding},
			wantRule:    domain.StreamSelectionRuleLanguageFilter,
			wantKept:    []int{3, 4},
			wantReasons: []domain.StreamDecisionReason{domain.StreamDroppedLanguage, fileTrack, fileTrack},
		},
		{
			name:    "a language a file brings is neither missing nor a reason to fall back",
			profile: domain.SubtitleProfile{LanguagesToKeep: []string{"ita", "spa"}, Fallback: domain.StreamFallbackKeepAll, Files: embedding},
			files: sidecar.Selection{
				Embed: []domain.SubtitleFile{{Name: "Movie.it.srt", Slot: "it.srt", Language: "ita"}},
			},
			wantRule:    domain.StreamSelectionRuleLanguageFilter,
			wantKept:    []int{3, 4},
			wantReasons: []domain.StreamDecisionReason{domain.StreamDroppedLanguage, fileTrack, fileTrack},
			wantMissing: []string{"spa"},
		},
		{
			name:        "a profile that embeds no files judges every track alike",
			profile:     domain.SubtitleProfile{LanguagesToKeep: []string{"eng"}},
			wantRule:    domain.StreamSelectionRuleLanguageFilter,
			wantKept:    []int{2},
			wantReasons: []domain.StreamDecisionReason{domain.StreamKeptLanguageMatch, domain.StreamDroppedLanguage, domain.StreamDroppedLanguage},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			selection, err := (Selector{}).Select(probe, tt.profile, domain.JobMetadata{}, tt.files)
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, want error %v", err, tt.wantErr)
			}
			decision := selection.Decision
			if decision.Rule != tt.wantRule {
				t.Errorf("rule = %q, want %q", decision.Rule, tt.wantRule)
			}
			if !reflect.DeepEqual(selection.StreamIndexes, tt.wantKept) {
				t.Errorf("kept = %v, want %v", selection.StreamIndexes, tt.wantKept)
			}
			reasons := make([]domain.StreamDecisionReason, 0, len(decision.Streams))
			for _, stream := range decision.Streams {
				reasons = append(reasons, stream.Reason)
			}
			if !reflect.DeepEqual(reasons, tt.wantReasons) {
				t.Errorf("reasons = %v\nwant      %v", reasons, tt.wantReasons)
			}
			if !reflect.DeepEqual(decision.MissingLanguages, tt.wantMissing) {
				t.Errorf("missing = %v, want %v", decision.MissingLanguages, tt.wantMissing)
			}
			if !reflect.DeepEqual(selection.Files, tt.files.Embed) || !reflect.DeepEqual(decision.Files, tt.files.Decisions) {
				t.Errorf("files = %+v, decisions = %+v; want those of the inspection", selection.Files, decision.Files)
			}
		})
	}
}

func TestSelectWithOnlyTracksFromFiles(t *testing.T) {
	probe := &domain.ProbeResult{Streams: []domain.MediaStream{fromFile(2, "deu", "de.srt")}}
	profile := domain.SubtitleProfile{LanguagesToKeep: []string{"deu", "eng"}, Fallback: domain.StreamFallbackFailJob, Files: domain.SubtitleFilePolicy{Embed: true}}
	selection, err := (Selector{}).Select(probe, profile, domain.JobMetadata{}, sidecar.Selection{})
	if err != nil {
		t.Fatal(err)
	}
	if selection.Decision.Rule != domain.StreamSelectionRuleNoStreams || !reflect.DeepEqual(selection.StreamIndexes, []int{2}) {
		t.Fatalf("selection = %+v, want the track kept under no_streams", selection)
	}
	if want := []string{"eng"}; !reflect.DeepEqual(selection.Decision.MissingLanguages, want) {
		t.Fatalf("missing = %v, want %v", selection.Decision.MissingLanguages, want)
	}
}

// countRunner is ffprobe reading three subtitles from whatever it is given.
type countRunner struct{ ran int }

func (r *countRunner) Run(context.Context, process.Command) (process.Result, error) {
	r.ran++
	return process.Result{Stdout: []byte(`{"streams":[{"codec_type":"subtitle","nb_read_packets":"3"}]}`)}, nil
}

func TestBlockEmbedsSubtitleFiles(t *testing.T) {
	const text = "1\n00:00:01,000 --> 00:00:02,000\nHello\n"
	sum := sha256.Sum256([]byte(text))
	held := marker.SubtitleFileMark("en.srt", hex.EncodeToString(sum[:]))
	embedding := domain.Profile{Subtitles: domain.SubtitleProfile{Files: domain.SubtitleFilePolicy{Embed: true}}}
	plain := &domain.ProbeResult{Streams: []domain.MediaStream{{Index: 0, Type: "video"}}}
	holding := &domain.ProbeResult{Streams: []domain.MediaStream{
		{Index: 0, Type: "video"},
		{Index: 1, Type: "subtitle", Codec: "subrip", Language: "eng", Tags: map[string]string{"ANVIL.SUBTITLE_FILE": held}},
	}}
	tests := []struct {
		name         string
		withFile     bool
		profile      domain.Profile
		probe        *domain.ProbeResult
		processed    string
		wantErr      error
		wantRule     domain.StreamSelectionRule
		wantEmbedded int
		wantRecorded bool
		wantProbes   int
	}{
		{name: "a file is embedded", withFile: true, profile: embedding, probe: plain, wantRule: domain.StreamSelectionRuleNoStreams, wantEmbedded: 1, wantRecorded: true, wantProbes: 1},
		{name: "a profile that embeds nothing does not look", withFile: true, probe: plain, wantRule: domain.StreamSelectionRuleNoStreams, wantRecorded: true},
		{name: "a processed input takes a new file", withFile: true, profile: embedding, probe: plain, processed: "already processed: tag", wantRule: domain.StreamSelectionRuleProcessed, wantEmbedded: 1, wantRecorded: true, wantProbes: 1},
		{name: "a processed input without files is done", profile: embedding, probe: plain, processed: "already processed: tag", wantErr: pipeline.ErrProcessedInput},
		{name: "a processed input that holds its file is done, on record", withFile: true, profile: embedding, probe: holding, processed: "already processed: tag", wantErr: pipeline.ErrProcessedInput, wantRule: domain.StreamSelectionRuleProcessed, wantRecorded: true},
		{name: "a fresh input that holds its file keeps the track", withFile: true, profile: embedding, probe: holding, wantRule: domain.StreamSelectionRuleNoStreams, wantRecorded: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			input := filepath.Join(dir, "Movie.mkv")
			if err := os.WriteFile(input, []byte("video"), 0o644); err != nil {
				t.Fatal(err)
			}
			if tt.withFile {
				if err := os.WriteFile(filepath.Join(dir, "Movie.en.srt"), []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			runner := &countRunner{}
			job := &pipeline.JobContext{InputPath: input, Profile: tt.profile, Probe: tt.probe, ProcessedInput: tt.processed}
			err := Block{Files: sidecar.Inspector{Runner: runner}}.Run(context.Background(), job)
			if !errors.Is(err, tt.wantErr) || (tt.wantErr == nil && err != nil) {
				t.Fatalf("Run = %v, want %v", err, tt.wantErr)
			}
			if runner.ran != tt.wantProbes {
				t.Errorf("ffprobe ran %d times, want %d", runner.ran, tt.wantProbes)
			}
			decision, recorded := Block{}.Decision(job)
			if recorded != tt.wantRecorded {
				t.Fatalf("decision recorded = %v, want %v", recorded, tt.wantRecorded)
			}
			if !recorded {
				return
			}
			if decision.Rule != tt.wantRule || len(job.Subtitles.Files) != tt.wantEmbedded {
				t.Errorf("rule = %q with %d embedded files, want %q with %d", decision.Rule, len(job.Subtitles.Files), tt.wantRule, tt.wantEmbedded)
			}
		})
	}
}

func TestBlockStagesSubtitleFiles(t *testing.T) {
	const text = "1\n00:00:01,000 --> 00:00:02,000\nHello\n"
	embedding := domain.Profile{Subtitles: domain.SubtitleProfile{Files: domain.SubtitleFilePolicy{Embed: true}}}
	plain := &domain.ProbeResult{Streams: []domain.MediaStream{{Index: 0, Type: "video"}}}

	t.Run("stages embedded files under staging dir", func(t *testing.T) {
		dir := t.TempDir()
		stageRoot := filepath.Join(t.TempDir(), "attempt-1")
		input := filepath.Join(dir, "Movie.mkv")
		if err := os.WriteFile(input, []byte("video"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "Movie.en.srt"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		prepared := 0
		block := Block{
			Files: sidecar.Inspector{Runner: &countRunner{}},
			PrepareStagingDir: func(job *pipeline.JobContext) (string, error) {
				prepared++
				if err := os.MkdirAll(stageRoot, 0o755); err != nil {
					return "", err
				}
				job.StagingDir = stageRoot
				return stageRoot, nil
			},
		}
		job := &pipeline.JobContext{InputPath: input, Profile: embedding, Probe: plain}
		if err := block.Run(context.Background(), job); err != nil {
			t.Fatal(err)
		}
		if prepared != 1 || len(job.Subtitles.Files) != 1 {
			t.Fatalf("prepared = %d, files = %+v", prepared, job.Subtitles.Files)
		}
		staged := job.Subtitles.Files[0].StagedPath
		if staged == "" || filepath.Dir(filepath.Dir(staged)) != filepath.Join(stageRoot, "subtitles") {
			t.Fatalf("StagedPath = %q, want under %q", staged, filepath.Join(stageRoot, "subtitles"))
		}
		got, err := os.ReadFile(staged)
		if err != nil || string(got) != text {
			t.Fatalf("staged file = %q, %v; want %q", got, err, text)
		}
	})

	t.Run("removes subtitles dir when nothing is embedded", func(t *testing.T) {
		dir := t.TempDir()
		stageRoot := filepath.Join(t.TempDir(), "attempt-2")
		input := filepath.Join(dir, "Movie.mkv")
		if err := os.WriteFile(input, []byte("video"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "Movie.en.srt"), []byte{0x80, 0xff}, 0o644); err != nil {
			t.Fatal(err)
		}
		block := Block{
			Files: sidecar.Inspector{Runner: &countRunner{}},
			PrepareStagingDir: func(job *pipeline.JobContext) (string, error) {
				if err := os.MkdirAll(stageRoot, 0o755); err != nil {
					return "", err
				}
				job.StagingDir = stageRoot
				return stageRoot, nil
			},
		}
		job := &pipeline.JobContext{InputPath: input, Profile: embedding, Probe: plain}
		if err := block.Run(context.Background(), job); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(stageRoot, "subtitles")); !os.IsNotExist(err) {
			t.Fatalf("subtitles dir still exists: %v", err)
		}
	})

	t.Run("skips preparing staging dir when no sidecar files exist", func(t *testing.T) {
		dir := t.TempDir()
		input := filepath.Join(dir, "Movie.mkv")
		if err := os.WriteFile(input, []byte("video"), 0o644); err != nil {
			t.Fatal(err)
		}
		prepared := 0
		block := Block{
			Files: sidecar.Inspector{Runner: &countRunner{}},
			PrepareStagingDir: func(job *pipeline.JobContext) (string, error) {
				prepared++
				return t.TempDir(), nil
			},
		}
		job := &pipeline.JobContext{InputPath: input, Profile: embedding, Probe: plain, ProcessedInput: "already processed: tag"}
		err := block.Run(context.Background(), job)
		if !errors.Is(err, pipeline.ErrProcessedInput) {
			t.Fatalf("Run = %v, want ErrProcessedInput", err)
		}
		if prepared != 0 || job.StagingDir != "" {
			t.Fatalf("prepared = %d, StagingDir = %q; want untouched", prepared, job.StagingDir)
		}
	})
}
