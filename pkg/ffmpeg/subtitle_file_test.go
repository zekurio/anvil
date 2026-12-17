package ffmpeg

import (
	"slices"
	"strings"
	"testing"

	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/marker"
)

func subtitleFileRequest() BuildPlanRequest {
	request := audioPlanRequest(domain.TrackTitleModePreserve)
	request.Probe.Streams = append(request.Probe.Streams,
		domain.MediaStream{Index: 3, Type: "subtitle", Codec: "subrip", Language: "eng"},
		domain.MediaStream{Index: 4, Type: "subtitle", Codec: "subrip", Language: "fra",
			Tags: map[string]string{"ANVIL.SUBTITLE_FILE": marker.SubtitleFileMark("fr.srt", "f00d")}},
		domain.MediaStream{Index: 5, Type: "subtitle", Codec: "hdmv_pgs_subtitle", Language: "spa"},
	)
	// Stream 5 is dropped; the files follow the two kept tracks.
	request.Subtitles = &domain.SubtitleSelection{
		StreamIndexes: []int{3, 4},
		Files: []domain.SubtitleFile{
			{Path: "/media/Movie.de.forced.srt", Name: "Movie.de.forced.srt", Slot: "de.forced.srt", Format: "srt", Codec: "subrip", Language: "deu", Forced: true, Hash: "aa"},
			{Path: "/media/Movie.en.sdh.default.vtt", Name: "Movie.en.sdh.default.vtt", Slot: "en.sdh.default.vtt", Format: "webvtt", Codec: "webvtt", Language: "eng", HearingImpaired: true, Default: true, Hash: "bb"},
			{Path: "/media/Movie.ass", Name: "Movie.ass", Slot: "ass", Format: "ass", Codec: "ass", Hash: "cc"},
		},
	}
	return request
}

func TestArgsEmbedSubtitleFiles(t *testing.T) {
	plan, err := BuildPlanFromRequest(subtitleFileRequest())
	if err != nil {
		t.Fatal(err)
	}
	args := Args(plan)
	line := strings.Join(args, " ")

	// Every file is an input of its own behind the media file, read with the
	// demuxer of its extension.
	inputs := "-i in.mkv -f srt -i /media/Movie.de.forced.srt -f webvtt -i /media/Movie.en.sdh.default.vtt -f ass -i /media/Movie.ass"
	if !strings.Contains(line, inputs) {
		t.Errorf("inputs: want %q in\n%s", inputs, line)
	}
	// The input's kept tracks come first, in their order, then the files.
	if maps := "-map 0:3 -map 0:4 -map 1:0 -map 2:0 -map 3:0"; !strings.Contains(line, maps) {
		t.Errorf("maps: want %q in\n%s", maps, line)
	}
	// Text is copied, and WebVTT becomes SubRip. The stream option follows
	// the general one, so it wins for its track.
	if codecs := "-c:s copy -c:s:3 subrip"; !strings.Contains(line, codecs) {
		t.Errorf("codecs: want %q in\n%s", codecs, line)
	}
	for _, track := range []string{"-c:s:2", "-c:s:4"} {
		if slices.Contains(args, track) {
			t.Errorf("%s set, want the copy of -c:s", track)
		}
	}
	for _, want := range [][2]string{
		// Matroska's language element holds the bibliographic code.
		{"-metadata:s:s:2", "language=ger"},
		{"-metadata:s:s:2", "anvil.subtitle_file=aa:de.forced.srt"},
		{"-disposition:s:2", "forced"},
		{"-metadata:s:s:3", "language=eng"},
		{"-metadata:s:s:3", "anvil.subtitle_file=bb:en.sdh.default.vtt"},
		{"-disposition:s:3", "default+hearing_impaired"},
		{"-metadata:s:s:4", "anvil.subtitle_file=cc:ass"},
		// Without this ffmpeg would choose a default track by itself.
		{"-disposition:s:4", "0"},
	} {
		if !containsPair(args, want[0], want[1]) {
			t.Errorf("want %s %s in\n%s", want[0], want[1], line)
		}
	}
	// A file without a language in its name gets none.
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-metadata:s:s:4" && strings.HasPrefix(args[i+1], "language=") {
			t.Errorf("the file without a language got %q", args[i+1])
		}
	}
	// The input's own tracks keep the disposition they have.
	for _, track := range []string{"-disposition:s:0", "-disposition:s:1"} {
		if slices.Contains(args, track) {
			t.Errorf("%s set for a track of the input", track)
		}
	}
}

func TestArgsWithoutSubtitleFilesAreUnchanged(t *testing.T) {
	request := subtitleFileRequest()
	request.Subtitles.Files = nil
	plan, err := BuildPlanFromRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	args := Args(plan)
	if slices.Contains(args, "-f") && args[slices.Index(args, "-f")+1] != "matroska" {
		t.Errorf("a demuxer is forced without a subtitle file: %q", args)
	}
	for _, arg := range args {
		if strings.HasPrefix(arg, "-disposition") || strings.HasPrefix(arg, "-c:s:") || strings.Contains(arg, marker.TagSubtitleFile) {
			t.Errorf("%q without a subtitle file: %q", arg, args)
		}
	}
}

func TestStrippingMetadataKeepsSubtitleFileMarks(t *testing.T) {
	request := subtitleFileRequest()
	request.Profile.Metadata.Mode = domain.MetadataModeStrip
	plan, err := BuildPlanFromRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	args := Args(plan)
	// The track an earlier job embedded keeps its mark, or a newer file of
	// that name would join it instead of replacing it.
	if !containsPair(args, "-map_metadata", "-1") || !containsPair(args, "-metadata:s:s:1", "anvil.subtitle_file=f00d:fr.srt") {
		t.Errorf("args = %q", args)
	}
	if slices.Contains(args, "-metadata:s:s:0") && containsPair(args, "-metadata:s:s:0", "anvil.subtitle_file=") {
		t.Errorf("a track of the input got a mark: %q", args)
	}
	// The new files are marked whatever the metadata mode.
	if !containsPair(args, "-metadata:s:s:2", "anvil.subtitle_file=aa:de.forced.srt") {
		t.Errorf("args = %q", args)
	}

	request.Profile.Metadata.Mode = domain.MetadataModePreserve
	if plan, err = BuildPlanFromRequest(request); err != nil || len(plan.SubtitleFileTags) != 0 {
		t.Errorf("preserved metadata needs no marks restored: %+v, %v", plan.SubtitleFileTags, err)
	}
}

func TestStandardizedTitlesNameSubtitleFileTracks(t *testing.T) {
	request := subtitleFileRequest()
	request.Profile.Metadata.TrackTitles = domain.TrackTitleModeStandardize
	plan, err := BuildPlanFromRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	args := Args(plan)
	for _, want := range [][2]string{
		{"-metadata:s:s:2", "title=German Forced SRT Subtitle"},
		// The track is written as SubRip, whatever the file was.
		{"-metadata:s:s:3", "title=English Full SDH SRT Subtitle"},
	} {
		if !containsPair(args, want[0], want[1]) {
			t.Errorf("want %s %s in %q", want[0], want[1], args)
		}
	}
}

func TestProcessedInputStandardizesOnlyNewSubtitleFileTitles(t *testing.T) {
	request := subtitleFileRequest()
	request.Processed = true
	request.Profile.Metadata.Mode = domain.MetadataModePreserve
	request.Profile.Metadata.TrackTitles = domain.TrackTitleModeStandardize
	plan, err := BuildPlanFromRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	args := Args(plan)
	// Must not clear existing track titles or rewrite existing tracks.
	if containsPair(args, "-metadata:s", "title=") {
		t.Errorf("processed input cleared existing track titles: %q", args)
	}
	for _, untouched := range []string{"-metadata:s:v:0", "-metadata:s:a:0", "-metadata:s:s:0", "-metadata:s:s:1"} {
		for i := 0; i+1 < len(args); i++ {
			if args[i] == untouched && strings.HasPrefix(args[i+1], "title=") {
				t.Errorf("processed input rewrote existing track title %s %s", args[i], args[i+1])
			}
		}
	}
	// Newly embedded subtitle files get standardized titles.
	for _, want := range [][2]string{
		{"-metadata:s:s:2", "title=German Forced SRT Subtitle"},
		{"-metadata:s:s:3", "title=English Full SDH SRT Subtitle"},
	} {
		if !containsPair(args, want[0], want[1]) {
			t.Errorf("want %s %s in %q", want[0], want[1], args)
		}
	}
}

func TestProcessedInputReportsItsOwnVideoResult(t *testing.T) {
	request := subtitleFileRequest()
	request.Profile.Video.SkipEncode = true
	plan, err := BuildPlanFromRequest(request)
	if err != nil || plan.VideoResult != domain.VideoResultCopiedByFlow {
		t.Fatalf("video result = %q, %v; want the flow's copy", plan.VideoResult, err)
	}
	request.Processed = true
	plan, err = BuildPlanFromRequest(request)
	if err != nil || plan.VideoResult != domain.VideoResultCopiedProcessed || !plan.VideoCopy {
		t.Fatalf("video result = %q, %v; want %q", plan.VideoResult, err, domain.VideoResultCopiedProcessed)
	}
}

func TestArgsPrefersStagedSubtitlePath(t *testing.T) {
	request := subtitleFileRequest()
	request.Subtitles.Files[0].StagedPath = "/tmp/stage/subtitles/0/Movie.de.forced.srt"
	plan, err := BuildPlanFromRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	args := Args(plan)
	line := strings.Join(args, " ")
	if !strings.Contains(line, "-f srt -i /tmp/stage/subtitles/0/Movie.de.forced.srt") {
		t.Errorf("staged path not used:\n%s", line)
	}
	if strings.Contains(line, "-i /media/Movie.de.forced.srt") {
		t.Errorf("original path still passed when StagedPath is set:\n%s", line)
	}
	if !strings.Contains(line, "-f webvtt -i /media/Movie.en.sdh.default.vtt") {
		t.Errorf("fallback to Path broken:\n%s", line)
	}
}
