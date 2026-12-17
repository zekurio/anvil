package validate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/marker"
	"github.com/zekurio/anvil/pkg/pipeline"
)

type fixedProber struct{ result domain.ProbeResult }

func (p fixedProber) Probe(context.Context, string) (domain.ProbeResult, error) {
	return p.result, nil
}

func TestValidateChecksReencodedAudioAgainstThePlan(t *testing.T) {
	output := filepath.Join(t.TempDir(), "out.mkv")
	if err := os.WriteFile(output, []byte("artifact"), 0o600); err != nil {
		t.Fatal(err)
	}
	source := &domain.ProbeResult{Streams: []domain.MediaStream{
		{Index: 0, Type: "video", Codec: "hevc"},
		{Index: 1, Type: "audio", Codec: "truehd", Channels: 8},
		{Index: 2, Type: "audio", Codec: "ac3", Channels: 6},
		{Index: 3, Type: "audio", Codec: "dts", Channels: 6},
	}}
	plan := &domain.EncodePlan{
		VideoCodec: "libsvtav1", AudioSelectionApplied: true, AudioStreamIndexes: []int{1, 3},
		AudioTracks: []domain.AudioTrackPlan{
			{StreamIndex: 1, Action: domain.AudioTrackEncode, SourceCodec: "truehd", SourceChannels: 8, Codec: "eac3", Channels: 6},
			{StreamIndex: 3, Action: domain.AudioTrackCopy, SourceCodec: "dts", SourceChannels: 6, Codec: "dts", Channels: 6},
		},
	}
	audio := func(codec string, channels int) domain.MediaStream {
		return domain.MediaStream{Type: "audio", Codec: codec, Channels: channels}
	}
	tests := []struct {
		name   string
		output []domain.MediaStream
		want   []string
	}{
		{"output matches the plan", []domain.MediaStream{audio("eac3", 6), audio("dts", 6)}, nil},
		{"track was copied instead of encoded", []domain.MediaStream{audio("truehd", 8), audio("dts", 6)}, []string{
			`output audio track 0 (source stream 1) codec "truehd" does not match expected "eac3"`,
			"output audio track 0 (source stream 1) has 8 channels, expected 6",
		}},
		{"downmix did not happen", []domain.MediaStream{audio("eac3", 8), audio("dts", 6)}, []string{
			"output audio track 0 (source stream 1) has 8 channels, expected 6",
		}},
		{"copied tracks are not second-guessed", []domain.MediaStream{audio("eac3", 6), audio("dts", 5)}, nil},
		{"a missing track is a count finding only", []domain.MediaStream{audio("eac3", 6)}, []string{
			"output audio stream count 1 does not match expected 2",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			probed := domain.ProbeResult{Streams: append([]domain.MediaStream{{Type: "video", Codec: "av1"}}, tt.output...)}
			validator := Validator{Prober: fixedProber{result: probed}}
			result, err := validator.Validate(context.Background(), Request{SourceProbe: source, OutputPath: output, EncodePlan: plan})
			if err != nil && !errors.Is(err, ErrValidationFailed) {
				t.Fatal(err)
			}
			var findings []string
			for _, finding := range result.Errors {
				if strings.Contains(finding, "audio") {
					findings = append(findings, finding)
				}
			}
			if !reflect.DeepEqual(findings, tt.want) {
				t.Fatalf("audio findings = %q\nwant             %q", findings, tt.want)
			}
		})
	}
}

type failingProber struct{ err error }

func (p failingProber) Probe(context.Context, string) (domain.ProbeResult, error) {
	return domain.ProbeResult{}, p.err
}

// Only quality findings are observational. An artifact that cannot be what
// the encode produced, or a canceled check, fails the step so that publish
// never replaces the source with it.
func TestBlockFailsOnAnUnusableArtifact(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	good := write("good.mkv", []byte("artifact"))
	empty := write("empty.mkv", nil)
	source := &domain.ProbeResult{DurationSeconds: 60, Streams: []domain.MediaStream{{Index: 0, Type: "video", Codec: "hevc"}}}
	plan := &domain.EncodePlan{VideoCodec: "libsvtav1"}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	// A finding: the duration differs by far more than the tolerance.
	short := fixedProber{result: domain.ProbeResult{DurationSeconds: 10, Streams: []domain.MediaStream{{Type: "video", Codec: "av1"}}}}

	tests := []struct {
		name   string
		ctx    context.Context
		output string
		prober Prober
		want   error
	}{
		{name: "quality finding is observational", ctx: context.Background(), output: good, prober: short},
		{name: "missing", ctx: context.Background(), output: filepath.Join(dir, "gone.mkv"), prober: short, want: ErrOutputMissing},
		{name: "no path", ctx: context.Background(), prober: short, want: ErrOutputUnusable},
		{name: "empty", ctx: context.Background(), output: empty, prober: short, want: ErrOutputUnusable},
		{name: "directory", ctx: context.Background(), output: dir, prober: short, want: ErrOutputUnusable},
		{name: "corrupt container", ctx: context.Background(), output: good, prober: failingProber{err: errors.New("invalid data found when processing input")}, want: ErrOutputUnusable},
		{name: "canceled probe", ctx: canceled, output: good, prober: failingProber{err: errors.New("signal: killed")}, want: context.Canceled},
		{name: "canceled after the findings", ctx: canceled, output: good, prober: short, want: context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			job := &pipeline.JobContext{Probe: source, OutputPath: tt.output, EncodePlan: plan}
			err := (Block{Validator: Validator{Prober: tt.prober}}).Run(tt.ctx, job)
			if tt.want == nil {
				if err != nil {
					t.Fatalf("err = %v, want the finding recorded only", err)
				}
				if job.Validation == nil || job.Validation.OK {
					t.Fatalf("validation = %+v, want the finding recorded", job.Validation)
				}
				return
			}
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
			if errors.Is(err, ErrValidationFailed) {
				t.Fatalf("err = %v reads as an observational finding", err)
			}
		})
	}
}

func TestValidateReportsWhichSubtitleFilesTheOutputHolds(t *testing.T) {
	output := filepath.Join(t.TempDir(), "out.mkv")
	if err := os.WriteFile(output, []byte("artifact"), 0o600); err != nil {
		t.Fatal(err)
	}
	source := &domain.ProbeResult{Streams: []domain.MediaStream{
		{Index: 0, Type: "video", Codec: "hevc"},
		{Index: 1, Type: "subtitle", Codec: "subrip"},
	}}
	plan := &domain.EncodePlan{
		VideoCodec: "libsvtav1", SubtitleSelectionApplied: true, SubtitleStreamIndexes: []int{1},
		SubtitleFiles: []domain.SubtitleFile{
			{Name: "Movie.en.srt", Slot: "en.srt", Hash: "aa"},
			{Name: "Movie.de.srt", Slot: "de.srt", Hash: "bb"},
		},
	}
	track := func(mark string) domain.MediaStream {
		stream := domain.MediaStream{Type: "subtitle", Codec: "subrip"}
		if mark != "" {
			// Matroska returns the tag name in upper case.
			stream.Tags = map[string]string{"ANVIL.SUBTITLE_FILE": mark}
		}
		return stream
	}
	en, de := marker.SubtitleFileMark("en.srt", "aa"), marker.SubtitleFileMark("de.srt", "bb")
	tests := []struct {
		name     string
		output   []domain.MediaStream
		wantHeld []string
		want     []string
	}{
		{"every file is a track", []domain.MediaStream{track(""), track(en), track(de)}, []string{en, de}, nil},
		{"a file is missing", []domain.MediaStream{track(""), track(en)}, []string{en}, []string{
			"output subtitle stream count 2 does not match expected 3",
			`output holds no subtitle track for the file "Movie.de.srt"`,
		}},
		// The count alone would pass this output.
		{"a track without its mark is not the file", []domain.MediaStream{track(""), track(en), track("")}, []string{en}, []string{
			`output holds no subtitle track for the file "Movie.de.srt"`,
		}},
		{"a mark of other content is not the file", []domain.MediaStream{track(""), track(en), track(marker.SubtitleFileMark("de.srt", "cc"))}, []string{en}, []string{
			`output holds no subtitle track for the file "Movie.de.srt"`,
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			probed := domain.ProbeResult{Streams: append([]domain.MediaStream{{Type: "video", Codec: "av1"}}, tt.output...)}
			result, err := Validator{Prober: fixedProber{result: probed}}.Validate(context.Background(), Request{SourceProbe: source, OutputPath: output, EncodePlan: plan})
			if err != nil && !errors.Is(err, ErrValidationFailed) {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(result.EmbeddedSubtitleFiles, tt.wantHeld) {
				t.Errorf("embedded = %v, want %v", result.EmbeddedSubtitleFiles, tt.wantHeld)
			}
			var findings []string
			for _, finding := range result.Errors {
				if strings.Contains(finding, "subtitle") {
					findings = append(findings, finding)
				}
			}
			if !reflect.DeepEqual(findings, tt.want) {
				t.Errorf("subtitle findings = %q\nwant                %q", findings, tt.want)
			}
		})
	}
}
