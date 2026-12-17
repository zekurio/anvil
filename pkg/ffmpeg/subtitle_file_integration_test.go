package ffmpeg_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/ffmpeg"
	"github.com/zekurio/anvil/pkg/marker"
	"github.com/zekurio/anvil/pkg/probe"
	"github.com/zekurio/anvil/pkg/process"
	"github.com/zekurio/anvil/pkg/sidecar"
	"github.com/zekurio/anvil/pkg/subtitle"
	"github.com/zekurio/anvil/pkg/validate"
)

// utf16LE encodes text as UTF-16 little endian with a byte order mark, the
// way some Windows tools write subtitle files.
func utf16LE(text string) []byte {
	encoded := []byte{0xFF, 0xFE}
	for _, unit := range utf16.Encode([]rune(text)) {
		encoded = append(encoded, byte(unit), byte(unit>>8))
	}
	return encoded
}

// utf16BE encodes text as UTF-16 big endian with a byte order mark.
func utf16BE(text string) []byte {
	encoded := []byte{0xFE, 0xFF}
	for _, unit := range utf16.Encode([]rune(text)) {
		encoded = append(encoded, byte(unit>>8), byte(unit))
	}
	return encoded
}

// fileTrack is what ffprobe reports for a subtitle track made from a file.
type fileTrack struct {
	codec, language, flags, slot string
}

func fileTracks(streams []domain.MediaStream) []fileTrack {
	var result []fileTrack
	for _, stream := range streams {
		slot, _, ok := marker.SubtitleFile(stream)
		if !ok {
			continue
		}
		var flags []string
		for _, flag := range []string{"default", "forced", "hearing_impaired"} {
			if stream.Disposition[flag] {
				flags = append(flags, flag)
			}
		}
		result = append(result, fileTrack{stream.Codec, stream.Language, strings.Join(flags, ","), slot})
	}
	return result
}

// Run with ANVIL_MEDIA_TEST=1 inside nix develop. Subtitle files go through
// the real ffprobe and ffmpeg: what is embedded, how each track is described,
// and what a second job does with a file that is already in the video or has
// changed since.
func TestSubtitleFilesWithFFmpeg(t *testing.T) {
	if os.Getenv("ANVIL_MEDIA_TEST") != "1" {
		t.Skip("set ANVIL_MEDIA_TEST=1 to run real FFmpeg encodes")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	root := t.TempDir()
	input := streamFixture(ctx, t, root)
	const cue = "1\n00:00:00,500 --> 00:00:02,000\n"
	files := map[string][]byte{
		// A byte order mark, Windows line ends, and lines that start outside
		// ASCII: what ffmpeg's text readers have to get right.
		"source.de.srt":         []byte("\xef\xbb\xbf1\r\n00:00:00,500 --> 00:00:02,000\r\nÜber allen\r\nÄpfeln\r\n"),
		"source.fr.forced.ass":  []byte("[Script Info]\nScriptType: v4.00+\n\n[V4+ Styles]\nFormat: Name, Fontname, Fontsize\nStyle: Default,Arial,20\n\n[Events]\nFormat: Layer, Start, End, Style, Text\nDialogue: 0,0:00:00.50,0:00:02.00,Default,Bonjour\n"),
		"source.en.sdh.vtt":     []byte("WEBVTT\n\n00:00.500 --> 00:02.000\n[door closes]\n"),
		"source.ja.default.srt": []byte(cue + "こんにちは\n"),
		// BOM-marked UTF-16 (LE and BE): decoded to UTF-8 in staging so ffmpeg
		// 7.1's broken UTF-16 reader never touches them.
		"source.ko.srt": utf16LE(cue + "안녕하세요\n"),
		"source.pl.srt": utf16BE(cue + "Żółć\n"),
		// UTF-16 without a BOM: byte order cannot be guessed.
		"source.zh.srt": utf16LE(cue + "你好\n")[2:],
		// Windows-1252: its encoding would have to be guessed.
		"source.es.srt": []byte(cue + "Se\xf1or\n"),
		// Valid text that is no subtitle.
		"source.it.srt": []byte("these are just some notes\n"),
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(root, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	policy := domain.SubtitleFilePolicy{Embed: true}
	profile := domain.Profile{
		Container: "mkv",
		Video:     domain.VideoProfile{SkipEncode: true},
		Subtitles: domain.SubtitleProfile{Files: policy},
		Metadata:  domain.MetadataPolicy{Mode: domain.MetadataModePreserve, TrackTitles: domain.TrackTitleModePreserve},
	}
	// run is one job: inspect the files, select, encode, validate, and put
	// the result in place of the input, as a publish does.
	run := func(profile domain.Profile, round string) (sidecar.Selection, domain.ProbeResult, domain.ValidationResult) {
		t.Helper()
		source, err := (probe.FFProbe{}).Probe(ctx, input)
		if err != nil {
			t.Fatal(err)
		}
		found, err := (sidecar.Inspector{StageDir: t.TempDir()}).Select(ctx, profile.Subtitles.Files, input, &source)
		if err != nil {
			t.Fatal(err)
		}
		for _, decision := range found.Decisions {
			t.Logf("%s: %s: %s", round, decision.Name, decision.Outcome())
		}
		selection, err := (subtitle.Selector{}).Select(&source, profile.Subtitles, domain.JobMetadata{}, found)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := ffmpeg.BuildPlanFromRequest(ffmpeg.BuildPlanRequest{
			Profile: profile, InputPath: input, OutputPath: filepath.Join(root, round+".anvil-part"),
			Probe: &source, Subtitles: &selection,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: ffmpeg %q", round, ffmpeg.Args(plan))
		if encoded, err := (ffmpeg.Encoder{}).Encode(ctx, plan); err != nil {
			t.Fatalf("%s: %v\n%s", round, err, encoded.Stderr)
		}
		result, err := (validate.Validator{}).Validate(ctx, validate.Request{
			SourceProbe: &source, SourcePath: input, OutputPath: plan.OutputPath, Profile: profile,
			EncodePlan: &plan, Subtitles: &selection,
		})
		if err != nil {
			t.Errorf("%s: validation = %v: %q", round, err, result.Errors)
		}
		if err := os.Rename(plan.OutputPath, input); err != nil {
			t.Fatal(err)
		}
		output, err := (probe.FFProbe{}).Probe(ctx, input)
		if err != nil {
			t.Fatal(err)
		}
		return found, output, result
	}
	reasons := func(found sidecar.Selection) map[string]domain.SubtitleFileReason {
		got := make(map[string]domain.SubtitleFileReason, len(found.Decisions))
		for _, decision := range found.Decisions {
			got[decision.Name] = decision.Reason
		}
		return got
	}
	// text extracts one subtitle track of the input as SubRip.
	text := func(position string) string {
		t.Helper()
		result, err := (process.OSRunner{}).Run(ctx, process.Command{Name: "ffmpeg", RequireFullStdout: true, Args: []string{
			"-hide_banner", "-v", "error", "-i", input, "-map", "0:s:" + position, "-f", "srt", "-",
		}})
		if err != nil {
			t.Fatalf("extract subtitle track %s: %v\n%s", position, err, result.Stderr)
		}
		return string(result.Stdout)
	}

	first, output, validation := run(profile, "first")
	wantReasons := map[string]domain.SubtitleFileReason{
		"source.de.srt": domain.SubtitleFileEmbedded, "source.fr.forced.ass": domain.SubtitleFileEmbedded,
		"source.en.sdh.vtt": domain.SubtitleFileEmbedded, "source.ja.default.srt": domain.SubtitleFileEmbedded,
		"source.ko.srt": domain.SubtitleFileEmbedded, "source.pl.srt": domain.SubtitleFileEmbedded,
		"source.zh.srt": domain.SubtitleFileEncoding, "source.es.srt": domain.SubtitleFileEncoding,
		"source.it.srt": domain.SubtitleFileUnreadable,
	}
	if got := reasons(first); !mapsEqual(got, wantReasons) {
		t.Fatalf("decisions = %v\nwant      %v", got, wantReasons)
	}
	// The input's three tracks stay in front, as they were.
	own := tracks(output.Streams, "subtitle")
	if len(own) != 9 || own[0] != (track{"subrip", 0, "", "eng", "", "default"}) || own[1].codec != "hdmv_pgs_subtitle" || own[2].codec != "dvd_subtitle" {
		t.Fatalf("subtitle tracks = %+v", own)
	}
	// The files follow in name order. WebVTT became SubRip, and a file is the
	// default track only when its name says so.
	wantTracks := []fileTrack{
		{"subrip", "ger", "", "de.srt"},
		{"subrip", "eng", "hearing_impaired", "en.sdh.vtt"},
		{"ass", "fre", "forced", "fr.forced.ass"},
		{"subrip", "jpn", "default", "ja.default.srt"},
		{"subrip", "kor", "", "ko.srt"},
		{"subrip", "pol", "", "pl.srt"},
	}
	if got := fileTracks(output.Streams); !slices.Equal(got, wantTracks) {
		t.Fatalf("tracks from files = %+v\nwant              %+v", got, wantTracks)
	}
	if len(validation.EmbeddedSubtitleFiles) != 6 {
		t.Errorf("validation found %v, want all six files in the output", validation.EmbeddedSubtitleFiles)
	}
	// The text arrives as written, at the time it was written for, including
	// non-ASCII characters at line starts from UTF-16 LE and BE files.
	// ffmpeg keeps the line end inside a cue as the file has it.
	if german := text("3"); !strings.Contains(german, "00:00:00,500 --> 00:00:02,000\nÜber allen\r\nÄpfeln\n") {
		t.Errorf("german track = %q", german)
	}
	if japanese := text("6"); !strings.Contains(japanese, "こんにちは") {
		t.Errorf("japanese track = %q", japanese)
	}
	if korean := text("7"); !strings.Contains(korean, "안녕하세요") {
		t.Errorf("korean UTF-16 LE track = %q", korean)
	}
	if polish := text("8"); !strings.Contains(polish, "Żółć") {
		t.Errorf("polish UTF-16 BE track = %q", polish)
	}
	if english := text("4"); !strings.Contains(english, "00:00:00,500 --> 00:00:02,000") || !strings.Contains(english, "[door closes]") {
		t.Errorf("the WebVTT track = %q", english)
	}

	// A second job finds every file in the video already and adds nothing.
	second, output, _ := run(profile, "second")
	if len(second.Embed) != 0 || len(second.Replaced) != 0 {
		t.Fatalf("second job embeds %+v and replaces %v, want nothing", second.Embed, second.Replaced)
	}
	for _, name := range []string{"source.de.srt", "source.fr.forced.ass", "source.en.sdh.vtt", "source.ja.default.srt", "source.ko.srt", "source.pl.srt"} {
		if reason := reasons(second)[name]; reason != domain.SubtitleFileAlreadyEmbedded {
			t.Errorf("%s: %s, want it found in the video", name, reason)
		}
	}
	if got := fileTracks(output.Streams); !slices.Equal(got, wantTracks) {
		t.Fatalf("tracks after the second job = %+v\nwant                        %+v", got, wantTracks)
	}

	// A file that changed replaces its track, also under a profile that
	// strips metadata: the marks are anvil's own record and survive it.
	if err := os.WriteFile(filepath.Join(root, "source.de.srt"), []byte(cue+"Neue Grüße\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stripping := profile
	stripping.Metadata.Mode = domain.MetadataModeStrip
	third, output, _ := run(stripping, "third")
	if len(third.Embed) != 1 || third.Embed[0].Name != "source.de.srt" || len(third.Replaced) != 1 {
		t.Fatalf("third job embeds %+v and replaces %v, want the changed file in place of its track", third.Embed, third.Replaced)
	}
	// The new track is written behind the kept ones.
	wantTracks = []fileTrack{wantTracks[1], wantTracks[2], wantTracks[3], wantTracks[4], wantTracks[5], wantTracks[0]}
	if got := fileTracks(output.Streams); !slices.Equal(got, wantTracks) {
		t.Fatalf("tracks after the third job = %+v\nwant                       %+v", got, wantTracks)
	}
	if len(tracks(output.Streams, "subtitle")) != 9 {
		t.Fatalf("subtitle tracks = %+v, want nine", tracks(output.Streams, "subtitle"))
	}
	if german := text("8"); !strings.Contains(german, "Neue Grüße") {
		t.Errorf("replaced german track = %q", german)
	}
	// And the job after that has nothing left to do.
	fourth, _, _ := run(stripping, "fourth")
	if len(fourth.Embed) != 0 || len(fourth.Replaced) != 0 {
		t.Fatalf("fourth job embeds %+v and replaces %v, want nothing", fourth.Embed, fourth.Replaced)
	}
}

func mapsEqual(got, want map[string]domain.SubtitleFileReason) bool {
	if len(got) != len(want) {
		return false
	}
	for name, reason := range want {
		if got[name] != reason {
			return false
		}
	}
	return true
}
