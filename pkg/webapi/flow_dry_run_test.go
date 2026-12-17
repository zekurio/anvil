package webapi

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/ffmpeg"
	"github.com/zekurio/anvil/pkg/flow"
	"github.com/zekurio/anvil/pkg/process"
	"github.com/zekurio/anvil/pkg/sidecar"
)

func TestFlowDryRun(t *testing.T) {
	f := newFixture(t, "", nil)
	film := f.writeMedia("film.mkv")
	f.mediaLibrary("movies", f.defaultFlow().ID)
	test := func(graph flow.Graph, path string) FlowTest {
		t.Helper()
		return want[FlowTest](t, f.send(http.MethodPost, "/api/v1/flows/test", FlowTestRequest{Graph: graph, Path: path}), http.StatusOK)
	}

	// A fixed CRF is in the command as it is, and the output is a placeholder.
	fixed := test(skipHEVC(), film)
	if fixed.Outcome != flow.OutcomeProcess || !fixed.Check.Valid ||
		!slices.Equal(fixed.Path, []string{"in", "is-hevc", "encode", "audio", "publish"}) || len(fixed.Decisions) != 1 {
		t.Fatalf("dry run = %+v", fixed)
	}
	if fixed.File.Path != film || fixed.File.VideoCodec != "h264" || fixed.File.Container != "mkv" || fixed.File.Height != 1080 ||
		len(fixed.File.Audio) != 1 || fixed.File.Audio[0].Channels != 2 || !fixed.File.Audio[0].Default || len(fixed.File.Subtitles) != 1 {
		t.Fatalf("file facts = %+v", fixed.File)
	}
	if value := after(fixed.Command, "-crf"); value != "30" {
		t.Fatalf("command = %q, want -crf 30", fixed.Command)
	}
	if fixed.Command[len(fixed.Command)-1] != outputPlaceholder || after(fixed.Command, "-i") != film {
		t.Fatalf("command = %q, want the input and the {output} placeholder", fixed.Command)
	}
	plan := strings.Join(fixed.Plan, "\n")
	// The flow keeps the original-language audio, and a dry run looks no
	// language up: it has to say that it kept everything for that reason.
	if !strings.Contains(plan, "Original language") || strings.Contains(plan, "CRF:") {
		t.Fatalf("plan = %q", fixed.Plan)
	}

	// A quality search has yet to pick the CRF, and the crop is detected at
	// run time: the command says so with a placeholder, the plan in words.
	searched := test(flow.Default(), film)
	if searched.Outcome != flow.OutcomeProcess || after(searched.Command, "-crf") != crfPlaceholder {
		t.Fatalf("dry run of a search = %+v, want -crf {crf}", searched.Command)
	}
	plan = strings.Join(searched.Plan, "\n")
	if !strings.Contains(plan, "CRF:") || !strings.Contains(plan, "Crop:") || strings.Contains(strings.Join(searched.Command, " "), "crop=") {
		t.Fatalf("plan = %q, command = %q", searched.Plan, searched.Command)
	}

	// A skipped file has a plan and no command.
	f.codec = "hevc"
	skipped := test(skipHEVC(), film)
	if skipped.Outcome != flow.OutcomeSkip || skipped.Command == nil || len(skipped.Command) != 0 || len(skipped.Plan) != 1 ||
		!slices.Equal(skipped.Path, []string{"in", "is-hevc", "skip"}) {
		t.Fatalf("dry run of a skip = %+v", skipped)
	}

	// A graph with errors is checked, not evaluated.
	broken := test(flow.Graph{Nodes: []flow.Node{{ID: "in", Type: "input"}}}, film)
	if broken.Check.Valid || len(broken.Check.Issues) == 0 || broken.Outcome != "" || broken.Path == nil || broken.Command == nil || broken.File.Audio == nil {
		t.Fatalf("dry run of a broken graph = %+v", broken)
	}
}

// A dry run knows the library that holds the file, and its path below the
// root, as a job does. A library condition that names no stored library
// gets a warning, not an error.
func TestFlowDryRunKnowsTheLibraryAndPath(t *testing.T) {
	f := newFixture(t, "", nil)
	film := f.writeMedia("film.mkv")
	f.mediaLibrary("movies", f.defaultFlow().ID)
	graph := flow.Graph{
		Nodes: []flow.Node{
			{ID: "in", Type: "input"},
			{ID: "library", Type: "check.library", Options: map[string]any{"libraries": []string{"movies", "gone"}}},
			{ID: "path", Type: "check.path", Options: map[string]any{"globs": []string{"*.mkv"}}},
			{ID: "publish", Type: "output.replace"},
			{ID: "skip", Type: "output.skip"},
		},
		Edges: []flow.Edge{
			{From: "in", To: "library"},
			{From: "library", To: "path"},
			{From: "library", Port: 1, To: "skip"},
			{From: "path", To: "publish"},
			{From: "path", Port: 1, To: "skip"},
		},
	}
	result := want[FlowTest](t, f.send(http.MethodPost, "/api/v1/flows/test", FlowTestRequest{Graph: graph, Path: film}), http.StatusOK)
	if !result.Check.Valid || result.Outcome != flow.OutcomeProcess || len(result.Decisions) != 2 ||
		!strings.HasSuffix(result.Decisions[0], "(library is movies)") || !strings.Contains(result.Decisions[1], "(path is ") {
		t.Fatalf("dry run = %+v", result)
	}
	warned := slices.ContainsFunc(result.Check.Issues, func(issue flow.Issue) bool {
		return issue.Severity == flow.SeverityWarning && issue.NodeID == "library" && issue.Field == "libraries" && strings.Contains(issue.Message, `"gone"`)
	})
	if !warned || slices.ContainsFunc(result.Check.Issues, func(issue flow.Issue) bool { return strings.Contains(issue.Message, `"movies"`) }) {
		t.Fatalf("issues = %+v, want one warning about gone", result.Check.Issues)
	}
}

func TestFlowDryRunOnlyReadsLibraryFiles(t *testing.T) {
	f := newFixture(t, "", nil)
	f.writeMedia("film.mkv")
	f.mediaLibrary("movies", f.defaultFlow().ID)
	outside := filepath.Join(t.TempDir(), "secret.mkv")
	if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(f.media, "link.mkv")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{
		"no path":                  "",
		"a relative path":          "film.mkv",
		"a file outside":           outside,
		"a link that leads out":    link,
		"a path that climbs out":   f.media + "/../" + filepath.Base(filepath.Dir(outside)) + "/secret.mkv",
		"a missing file":           filepath.Join(f.media, "gone.mkv"),
		"the library root":         f.media,
		"a directory in a library": filepath.Dir(f.writeMedia("show/episode.mkv")),
	} {
		refused := wantError(t, f.send(http.MethodPost, "/api/v1/flows/test", FlowTestRequest{Graph: skipHEVC(), Path: path}), http.StatusBadRequest, CodeInvalid)
		if refused.Field != "path" {
			t.Errorf("%s: %+v, want the path field named", name, refused)
		}
	}

	// What lies outside the libraries gets one answer, whether it exists or not.
	message := func(path string) string {
		refused := wantError(t, f.send(http.MethodPost, "/api/v1/flows/test", FlowTestRequest{Graph: skipHEVC(), Path: path}), http.StatusBadRequest, CodeInvalid)
		return strings.ReplaceAll(refused.Message, path, "PATH")
	}
	if there, missing := message(outside), message(outside+".gone"); there != missing || !strings.Contains(there, "not inside a library") {
		t.Errorf("an existing file outside answers %q, a missing one %q", there, missing)
	}
}

// after returns the argument that follows a flag, or "" without the flag.
func after(command []string, flag string) string {
	index := slices.Index(command, flag)
	if index < 0 || index+1 >= len(command) {
		return ""
	}
	return command[index+1]
}

// A dry run refuses an encoder this host cannot run the way the flow step
// does: no command a job would never reach, and the plan says why.
func TestFlowDryRunReportsAnUnavailableEncoder(t *testing.T) {
	f := newFixture(t, "", nil)
	film := f.writeMedia("film.mkv")
	f.mediaLibrary("movies", f.defaultFlow().ID)
	f.server.EncoderCapabilities = func() ffmpeg.EncoderCapabilities {
		return ffmpeg.EncoderCapabilities{State: ffmpeg.EncoderProbeReady, Encoders: []ffmpeg.EncoderCapability{{
			Name: "libsvtav1", Codec: "av1", Available: true, BitDepths: []ffmpeg.BitDepthCapability{
				{BitDepth: 8, Reason: "8-bit is broken here"}, {BitDepth: 10, Reason: "10-bit is broken here"},
			},
		}}}
	}
	result := want[FlowTest](t, f.send(http.MethodPost, "/api/v1/flows/test", FlowTestRequest{Graph: skipHEVC(), Path: film}), http.StatusOK)
	plan := strings.Join(result.Plan, "\n")
	if len(result.Command) != 0 || !strings.Contains(plan, "Encode: a job would fail here: encoder libsvtav1 is unavailable on this host") {
		t.Fatalf("dry run = %+v, want no command and the encoder named", result)
	}

	// A file whose video is copied never reaches the encoder.
	f.codec = "hevc"
	copied := want[FlowTest](t, f.send(http.MethodPost, "/api/v1/flows/test", FlowTestRequest{Graph: skipHEVC(), Path: film}), http.StatusOK)
	if copied.Outcome != flow.OutcomeSkip {
		t.Fatalf("dry run of a skip = %+v", copied)
	}
}

// Without a video stream the quality search has nothing to sample: a dry run
// says the job would fail instead of showing a command with a {crf}.
func TestFlowDryRunOfAFileWithoutVideo(t *testing.T) {
	f := newFixture(t, "", nil)
	album := f.writeMedia("album.mka")
	f.mediaLibrary("music", f.defaultFlow().ID)
	f.streams = []domain.MediaStream{
		{Index: 0, Type: "audio", Codec: "flac", Channels: 2, Language: "eng"},
		{Index: 1, Type: "video", Codec: "mjpeg", Disposition: map[string]bool{"attached_pic": true}},
	}
	searched := want[FlowTest](t, f.send(http.MethodPost, "/api/v1/flows/test", FlowTestRequest{Graph: flow.Default(), Path: album}), http.StatusOK)
	if len(searched.Command) != 0 || !strings.Contains(strings.Join(searched.Plan, "\n"), "a job would fail here: search input has no video stream") {
		t.Fatalf("dry run = %+v, want the search failure", searched)
	}
	if after(searched.Command, "-crf") == crfPlaceholder {
		t.Fatalf("command = %q", searched.Command)
	}
}

// A link to another file of the same library is tested under the name the
// operator gave, as a scan knows it, and the library is the one that held
// the file when the request came in, whatever a concurrent edit does.
func TestFlowDryRunUsesTheNamedPathAndLibrary(t *testing.T) {
	f := newFixture(t, "", nil)
	film := f.writeMedia("film.mkv")
	f.mediaLibrary("movies", f.defaultFlow().ID)
	link := filepath.Join(f.media, "renamed.mp4")
	if err := os.Symlink(film, link); err != nil {
		t.Fatal(err)
	}
	graph := flow.Graph{
		Nodes: []flow.Node{
			{ID: "in", Type: "input"},
			{ID: "library", Type: "check.library", Options: map[string]any{"libraries": []string{"movies"}}},
			{ID: "path", Type: "check.path", Options: map[string]any{"globs": []string{"*.mp4"}}},
			{ID: "publish", Type: "output.replace"},
			{ID: "skip", Type: "output.skip"},
		},
		Edges: []flow.Edge{
			{From: "in", To: "library"},
			{From: "library", To: "path"},
			{From: "library", Port: 1, To: "skip"},
			{From: "path", To: "publish"},
			{From: "path", Port: 1, To: "skip"},
		},
	}
	moviesID := f.libraryID("movies")
	// The library goes away while the file is probed.
	f.probing = func() {
		f.probing = nil
		if _, err := f.state.DeleteLibrary(context.Background(), moviesID, func() []domain.JobID { return nil }); err != nil {
			t.Error(err)
		}
		if err := f.refresh(context.Background()); err != nil {
			t.Error(err)
		}
	}
	result := want[FlowTest](t, f.send(http.MethodPost, "/api/v1/flows/test", FlowTestRequest{Graph: graph, Path: link}), http.StatusOK)
	if result.Outcome != flow.OutcomeProcess || !slices.Equal(result.Path, []string{"in", "library", "path", "publish"}) ||
		!strings.Contains(result.Decisions[1], "renamed.mp4") {
		t.Fatalf("dry run = %+v, want the link's own name inside movies", result)
	}
	if result.File.Path != link {
		t.Fatalf("file path = %q, want %q", result.File.Path, link)
	}
}

// Subtitles that are all removed need no original language, so a flow whose
// audio names languages outright looks nothing up and says nothing about it.
func TestFlowDryRunNotesTheOriginalLanguageOnlyWhenItMatters(t *testing.T) {
	f := newFixture(t, "", nil)
	film := f.writeMedia("film.mkv")
	f.mediaLibrary("movies", f.defaultFlow().ID)
	graph := flow.Graph{
		Nodes: []flow.Node{
			{ID: "in", Type: "input"},
			{ID: "audio", Type: "audio.keep", Options: map[string]any{"languages": []string{"eng"}}},
			{ID: "subs", Type: "subtitles.keep", Options: map[string]any{"languages": []string{"orig"}}},
			{ID: "none", Type: "subtitles.remove_all"},
			{ID: "publish", Type: "output.replace"},
		},
		Edges: []flow.Edge{
			{From: "in", To: "audio"},
			{From: "audio", To: "subs"},
			{From: "subs", To: "none"},
			{From: "none", To: "publish"},
		},
	}
	result := want[FlowTest](t, f.send(http.MethodPost, "/api/v1/flows/test", FlowTestRequest{Graph: graph, Path: film}), http.StatusOK)
	if result.Outcome != flow.OutcomeProcess || strings.Contains(strings.Join(result.Plan, "\n"), "Original language") {
		t.Fatalf("dry run = %+v, want no original-language note", result)
	}
}

// subtitleProbe is ffprobe reading two subtitles from every file it is given.
type subtitleProbe struct{}

func (subtitleProbe) Run(context.Context, process.Command) (process.Result, error) {
	return process.Result{Stdout: []byte(`{"streams":[{"codec_type":"subtitle","nb_read_packets":"2"}]}`)}, nil
}

// A dry run reads the subtitle files beside the file as a job does: the
// command embeds the ones the flow takes, and the notes say what happens to
// each.
func TestFlowDryRunEmbedsSubtitleFiles(t *testing.T) {
	f := newFixture(t, "", nil)
	f.server.SubtitleFiles = sidecar.Inspector{Runner: subtitleProbe{}}
	film := f.writeMedia("Films/film.mkv")
	for name, content := range map[string]string{
		"film.en.srt":        "1\n00:00:01,000 --> 00:00:02,000\nHello\n",
		"film.de.forced.vtt": "WEBVTT\n\n00:01.000 --> 00:02.000\nHallo\n",
		"film.fr.srt":        "1\n00:00:01,000 --> 00:00:02,000\nBonjour\n",
		"film.es.srt":        "1\n00:00:01,000 --> 00:00:02,000\nSe\xf1or\n",
	} {
		if err := os.WriteFile(filepath.Join(filepath.Dir(film), name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f.mediaLibrary("movies", f.defaultFlow().ID)
	graph := flow.Graph{
		Nodes: []flow.Node{
			{ID: "in", Type: "input"},
			{ID: "files", Type: "subtitles.embed_files", Options: map[string]any{"languages": []string{"eng", "deu", "spa"}}},
			{ID: "publish", Type: "output.replace"},
		},
		Edges: []flow.Edge{{From: "in", To: "files"}, {From: "files", To: "publish"}},
	}
	result := want[FlowTest](t, f.send(http.MethodPost, "/api/v1/flows/test", FlowTestRequest{Graph: graph, Path: film}), http.StatusOK)
	if result.Outcome != flow.OutcomeProcess {
		t.Fatalf("dry run = %+v", result)
	}
	if line := "Subtitles: keep every track; embed the eng, deu, spa subtitle files and delete the files"; !slices.Contains(result.Plan, line) {
		t.Errorf("plan = %q, want the line %q", result.Plan, line)
	}
	command := strings.Join(result.Command, " ")
	dir := filepath.Dir(film)
	// Name order: the German file is the second input, the English the third.
	for _, part := range []string{
		"-f webvtt -i " + filepath.Join(dir, "film.de.forced.vtt") + " -f srt -i " + filepath.Join(dir, "film.en.srt"),
		"-map 1:0 -map 2:0",
		"-c:s copy -c:s:1 subrip",
		"-metadata:s:s:1 language=ger",
		"-disposition:s:1 forced",
		"-metadata:s:s:2 language=eng",
	} {
		if !strings.Contains(command, part) {
			t.Errorf("command lacks %q:\n%s", part, command)
		}
	}
	for _, left := range []string{"film.fr.srt", "film.es.srt"} {
		if strings.Contains(command, left) {
			t.Errorf("command reads %s, which the flow leaves alone:\n%s", left, command)
		}
	}
	plan := strings.Join(result.Plan, "\n")
	for _, note := range []string{
		"Subtitle file: film.de.forced.vtt — embedded",
		"Subtitle file: film.en.srt — embedded",
		"Subtitle file: film.fr.srt — left alone, its language is not listed",
		"Subtitle file: film.es.srt — left alone, its text is not UTF-8 or UTF-16",
	} {
		if !strings.Contains(plan, note) {
			t.Errorf("plan lacks the note %q:\n%s", note, plan)
		}
	}

	// A flow that embeds no files does not look at them.
	plain := want[FlowTest](t, f.send(http.MethodPost, "/api/v1/flows/test", FlowTestRequest{Graph: flow.Default(), Path: film}), http.StatusOK)
	if text := strings.Join(plain.Plan, "\n") + strings.Join(plain.Command, " "); strings.Contains(text, ".srt") || strings.Contains(text, "Subtitle file") {
		t.Errorf("a flow without the node mentions subtitle files: %q, %q", plain.Plan, plain.Command)
	}

	// check.subtitle_files inspects the sidecars beside the tested file.
	checkGraph := flow.Graph{
		Nodes: []flow.Node{
			{ID: "in", Type: "input"},
			{ID: "has-de", Type: "check.subtitle_files", Options: map[string]any{"languages": []string{"deu"}}},
			{ID: "out", Type: "output.replace"},
			{ID: "skip", Type: "output.skip"},
		},
		Edges: []flow.Edge{
			{From: "in", Port: 0, To: "has-de"},
			{From: "has-de", Port: 0, To: "out"},
			{From: "has-de", Port: 1, To: "skip"},
		},
	}
	checked := want[FlowTest](t, f.send(http.MethodPost, "/api/v1/flows/test", FlowTestRequest{Graph: checkGraph, Path: film}), http.StatusOK)
	if checked.Outcome != flow.OutcomeProcess {
		t.Fatalf("check.subtitle_files dry run = %+v, want process", checked)
	}
	lonely := f.writeMedia("Films/lonely.mkv")
	skipped := want[FlowTest](t, f.send(http.MethodPost, "/api/v1/flows/test", FlowTestRequest{Graph: checkGraph, Path: lonely}), http.StatusOK)
	if skipped.Outcome != flow.OutcomeSkip {
		t.Fatalf("check.subtitle_files dry run without files = %+v, want skip", skipped)
	}
}
