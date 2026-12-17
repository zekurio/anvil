package sidecar

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/marker"
	"github.com/zekurio/anvil/pkg/process"
)

func TestParseName(t *testing.T) {
	tests := []struct {
		name string
		want Name
	}{
		{"Movie.en.srt", Name{Slot: "en.srt", Language: "eng"}},
		{"Movie.srt", Name{Slot: "srt"}},
		{"Movie.EN.Forced.SRT", Name{Slot: "en.forced.srt", Language: "eng", Forced: true}},
		{"Movie.de.sdh.ass", Name{Slot: "de.sdh.ass", Language: "deu", HearingImpaired: true}},
		{"Movie.ger.cc.default.vtt", Name{Slot: "ger.cc.default.vtt", Language: "deu", HearingImpaired: true, Default: true}},
		{"Movie.foreign.fr.srt", Name{Slot: "foreign.fr.srt", Language: "fra", Forced: true}},
		// Bazarr's codes for the variants ISO 639 has no code for.
		{"Movie.pb.srt", Name{Slot: "pb.srt", Language: "por"}},
		{"Movie.zt.srt", Name{Slot: "zt.srt", Language: "zho"}},
		// "hi" is Hindi alone, and hearing impaired beside a language.
		{"Movie.hi.srt", Name{Slot: "hi.srt", Language: "hin"}},
		{"Movie.en.hi.srt", Name{Slot: "en.hi.srt", Language: "eng", HearingImpaired: true}},
		{"Movie.hi.hi.srt", Name{Slot: "hi.hi.srt", Language: "hin", HearingImpaired: true}},
		{"Movie.en.2.srt", Name{Slot: "en.2.srt", Language: "eng", Unknown: "2"}},
		{"Movie.en.de.srt", Name{Slot: "en.de.srt", Language: "eng", Unknown: "de"}},
		{"Movie.directors-cut.srt", Name{Slot: "directors-cut.srt", Unknown: "directors-cut"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ParseName("Movie.mkv", tt.name); got != tt.want {
				t.Fatalf("ParseName = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestOwner(t *testing.T) {
	videos := Videos([]string{"notes.txt", "Movie.mkv", "Movie.Extended.mkv", "Movie.mp4", "Other.mkv", "Movie.en.srt"})
	if want := []string{"Movie.Extended.mkv", "Movie.mkv", "Movie.mp4", "Other.mkv"}; !slices.Equal(videos, want) {
		t.Fatalf("Videos = %v, want %v", videos, want)
	}
	tests := []struct {
		name  string
		owner string
		found bool
	}{
		// Two videos of one name share the first in name order.
		{"Movie.en.srt", "Movie.mkv", true},
		// The longest name wins.
		{"Movie.Extended.en.srt", "Movie.Extended.mkv", true},
		{"Other.srt", "Other.mkv", true},
		{"Movies.en.srt", "", false},
		{"movie.en.srt", "", false},
		{"Unrelated.en.srt", "", false},
	}
	for _, tt := range tests {
		owner, found := Owner(videos, tt.name)
		if owner != tt.owner || found != tt.found {
			t.Errorf("Owner(%q) = %q, %v; want %q, %v", tt.name, owner, found, tt.owner, tt.found)
		}
	}
}

func TestIsSubtitleFile(t *testing.T) {
	for name, want := range map[string]bool{
		"a.srt": true, "a.SRT": true, "a.ass": true, "a.ssa": true, "a.vtt": true,
		"a.sup": false, "a.idx": false, "a.sub": false, "a.mkv": false, "srt": false,
	} {
		if got := IsSubtitleFile(name); got != want {
			t.Errorf("IsSubtitleFile(%q) = %v, want %v", name, got, want)
		}
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReadDirListsRegularFilesByVideo(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"Movie.mkv", "Movie.Extended.mkv", "Movie.en.srt", "Movie.de.ass", "Movie.Extended.en.srt", "Stray.en.srt", "Movie.en.sup"} {
		write(t, filepath.Join(dir, name), name)
	}
	// A link is never followed, and neither is a folder a subtitle file.
	if err := os.Symlink(filepath.Join(dir, "Movie.en.srt"), filepath.Join(dir, "Movie.fr.srt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "Movie.it.srt"), 0o755); err != nil {
		t.Fatal(err)
	}
	found, err := ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := func(entries []Entry) []string {
		var list []string
		for _, entry := range entries {
			list = append(list, entry.Name)
		}
		return list
	}
	if got, want := names(found["Movie.mkv"]), []string{"Movie.de.ass", "Movie.en.srt"}; !slices.Equal(got, want) {
		t.Errorf("files of Movie.mkv = %v, want %v", got, want)
	}
	if got, want := names(found["Movie.Extended.mkv"]), []string{"Movie.Extended.en.srt"}; !slices.Equal(got, want) {
		t.Errorf("files of Movie.Extended.mkv = %v, want %v", got, want)
	}
	if len(found) != 2 {
		t.Errorf("found = %v, want two videos", found)
	}
	files, err := Files(filepath.Join(dir, "Movie.mkv"))
	if err != nil || len(files) != 2 || files[0].SizeBytes != int64(len("Movie.de.ass")) {
		t.Errorf("Files = %+v, %v", files, err)
	}
}

func TestReadDirWithoutAVideo(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "Movie.en.srt"), "1")
	found, err := ReadDir(dir)
	if err != nil || len(found) != 0 {
		t.Fatalf("ReadDir = %v, %v; want nothing", found, err)
	}
	if _, err := ReadDir(filepath.Join(dir, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ReadDir of a missing folder = %v, want a not-exist error", err)
	}
}

func TestDigestAndAdded(t *testing.T) {
	at := time.Unix(1_700_000_000, 5)
	en := Entry{Name: "Movie.en.srt", SizeBytes: 10, ModTime: at}
	de := Entry{Name: "Movie.de.srt", SizeBytes: 20, ModTime: at}
	if Digest(nil) != "" {
		t.Errorf("Digest(nil) = %q, want empty", Digest(nil))
	}
	both := Digest([]Entry{en, de})
	if both != Digest([]Entry{de, en}) {
		t.Error("Digest depends on the order of entries")
	}
	rewritten := en
	rewritten.ModTime = at.Add(time.Nanosecond)
	larger := en
	larger.SizeBytes++
	tests := []struct {
		name        string
		known, seen string
		want        bool
	}{
		{"nothing known, nothing seen", "", "", false},
		{"same files", both, both, false},
		{"a file arrived", Digest([]Entry{en}), both, true},
		{"the first file arrived", "", Digest([]Entry{en}), true},
		{"a file went away", both, Digest([]Entry{en}), false},
		{"every file went away", both, "", false},
		{"a file was rewritten", Digest([]Entry{en}), Digest([]Entry{rewritten}), true},
		{"a file grew", Digest([]Entry{en}), Digest([]Entry{larger}), true},
		{"one went away and one arrived", Digest([]Entry{en}), Digest([]Entry{de}), true},
	}
	for _, tt := range tests {
		if got := Added(tt.known, tt.seen); got != tt.want {
			t.Errorf("%s: Added = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// packetRunner answers ffprobe's packet count per file name, and records
// every command it was asked to run.
type packetRunner struct {
	packets map[string]string
	err     error
	ran     [][]string
}

func (r *packetRunner) Run(_ context.Context, command process.Command) (process.Result, error) {
	r.ran = append(r.ran, append([]string{command.Name}, command.Args...))
	if r.err != nil {
		return process.Result{}, r.err
	}
	count, ok := r.packets[filepath.Base(command.Args[len(command.Args)-1])]
	if !ok {
		count = "3"
	}
	if count == "" {
		return process.Result{Stdout: []byte(`{"streams":[{"codec_type":"subtitle"}]}`)}, nil
	}
	return process.Result{Stdout: []byte(`{"streams":[{"codec_type":"subtitle","nb_read_packets":"` + count + `"}]}`)}, nil
}

func hashOf(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

const cue = "1\n00:00:01,000 --> 00:00:02,000\nHello\n"

func TestSelectDecidesEveryFile(t *testing.T) {
	dir := t.TempDir()
	video := filepath.Join(dir, "Movie.mkv")
	write(t, video, "video")
	write(t, filepath.Join(dir, "Movie.en.srt"), cue)
	write(t, filepath.Join(dir, "Movie.de.forced.ass"), "[Script Info]\n")
	write(t, filepath.Join(dir, "Movie.fr.srt"), cue)
	write(t, filepath.Join(dir, "Movie.es.srt"), "1\n00:00:01,000 --> 00:00:02,000\nSe\xf1or\n")
	write(t, filepath.Join(dir, "Movie.it.vtt"), "not a subtitle")
	write(t, filepath.Join(dir, "Movie.en.2.srt"), cue)
	// A byte order mark in front of UTF-8 is fine. UTF-16 is not, with or
	// without one: ffmpeg damages what it converts.
	write(t, filepath.Join(dir, "Movie.ja.srt"), "\xef\xbb\xbf"+cue)
	write(t, filepath.Join(dir, "Movie.ko.srt"), "\xff\xfe1\x00\n\x00")
	write(t, filepath.Join(dir, "Movie.zh.srt"), "1\x00\n\x00")

	runner := &packetRunner{packets: map[string]string{"Movie.it.vtt": ""}}
	selection, err := Inspector{Runner: runner, Binary: "ffprobe-test"}.Select(context.Background(),
		domain.SubtitleFilePolicy{Embed: true, Languages: []string{"en", "ger", "spa", "ita", "jpn", "kor", "zho"}}, video, nil)
	if err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		reason   domain.SubtitleFileReason
		embedded bool
	}
	got := make(map[string]outcome)
	for _, decision := range selection.Decisions {
		got[decision.Name] = outcome{decision.Reason, decision.Embedded}
	}
	want := map[string]outcome{
		"Movie.en.srt":        {domain.SubtitleFileEmbedded, true},
		"Movie.de.forced.ass": {domain.SubtitleFileEmbedded, true},
		"Movie.fr.srt":        {domain.SubtitleFileLanguage, false},
		"Movie.es.srt":        {domain.SubtitleFileEncoding, false},
		"Movie.it.vtt":        {domain.SubtitleFileUnreadable, false},
		"Movie.en.2.srt":      {domain.SubtitleFileName, false},
		"Movie.ja.srt":        {domain.SubtitleFileEmbedded, true},
		"Movie.ko.srt":        {domain.SubtitleFileEncoding, false},
		"Movie.zh.srt":        {domain.SubtitleFileEncoding, false},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("decisions = %v\nwant      %v", got, want)
	}
	if len(selection.Seen) != len(want) {
		t.Errorf("seen %d files, want %d", len(selection.Seen), len(want))
	}
	var embedded []string
	for _, file := range selection.Embed {
		embedded = append(embedded, file.Name)
	}
	if want := []string{"Movie.de.forced.ass", "Movie.en.srt", "Movie.ja.srt"}; !slices.Equal(embedded, want) {
		t.Fatalf("embedded = %v, want %v", embedded, want)
	}
	forced := selection.Embed[0]
	if forced.Format != "ass" || forced.Codec != "ass" || forced.Language != "deu" || !forced.Forced || forced.Slot != "de.forced.ass" ||
		forced.Hash != hashOf("[Script Info]\n") || forced.Path != filepath.Join(dir, "Movie.de.forced.ass") || forced.SizeBytes != int64(len("[Script Info]\n")) {
		t.Errorf("embedded file = %+v", forced)
	}
	// Only a file that passed every check before reaches ffprobe, and it is
	// read with the demuxer its extension names.
	for _, command := range runner.ran {
		if command[0] != "ffprobe-test" || !slices.Contains(command, "-f") {
			t.Errorf("command = %v, want ffprobe-test with a forced demuxer", command)
		}
		switch name := filepath.Base(command[len(command)-1]); name {
		case "Movie.en.srt", "Movie.de.forced.ass", "Movie.it.vtt", "Movie.ja.srt":
		default:
			t.Errorf("ffprobe read %s, which is refused before", name)
		}
	}
}

func TestSelectTakesOneFileOfASlot(t *testing.T) {
	dir := t.TempDir()
	video := filepath.Join(dir, "Movie.mkv")
	write(t, video, "video")
	write(t, filepath.Join(dir, "Movie.EN.srt"), cue)
	write(t, filepath.Join(dir, "Movie.en.srt"), cue+"again")
	if listing, err := os.ReadDir(dir); err != nil || len(listing) != 3 {
		t.Skipf("the filesystem does not tell names apart by case: %v, %v", listing, err)
	}
	selection, err := Inspector{Runner: &packetRunner{}}.Select(context.Background(), domain.SubtitleFilePolicy{Embed: true}, video, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Name order puts the upper-case spelling first.
	if len(selection.Embed) != 1 || selection.Embed[0].Name != "Movie.EN.srt" {
		t.Fatalf("embedded = %+v, want Movie.EN.srt alone", selection.Embed)
	}
	if len(selection.Decisions) != 2 || selection.Decisions[1].Reason != domain.SubtitleFileDuplicate {
		t.Fatalf("decisions = %+v, want the second file a duplicate", selection.Decisions)
	}
}

func TestSelectKnowsWhatTheVideoAlreadyHolds(t *testing.T) {
	dir := t.TempDir()
	video := filepath.Join(dir, "Movie.mkv")
	write(t, video, "video")
	write(t, filepath.Join(dir, "Movie.en.srt"), cue)
	write(t, filepath.Join(dir, "Movie.de.srt"), cue+"new")
	probe := &domain.ProbeResult{Streams: []domain.MediaStream{
		{Index: 0, Type: "video"},
		{Index: 2, Type: "subtitle", Tags: map[string]string{"ANVIL.SUBTITLE_FILE": marker.SubtitleFileMark("en.srt", hashOf(cue))}},
		{Index: 3, Type: "subtitle", Tags: map[string]string{"ANVIL.SUBTITLE_FILE": marker.SubtitleFileMark("de.srt", hashOf(cue+"old"))}},
	}}
	runner := &packetRunner{}
	selection, err := Inspector{Runner: runner}.Select(context.Background(), domain.SubtitleFilePolicy{Embed: true}, video, probe)
	if err != nil {
		t.Fatal(err)
	}
	if len(selection.Embed) != 1 || selection.Embed[0].Name != "Movie.de.srt" {
		t.Fatalf("embedded = %+v, want the changed file only", selection.Embed)
	}
	if !slices.Equal(selection.Replaced, []int{3}) {
		t.Errorf("replaced = %v, want stream 3", selection.Replaced)
	}
	reasons := []domain.SubtitleFileReason{selection.Decisions[0].Reason, selection.Decisions[1].Reason}
	if want := []domain.SubtitleFileReason{domain.SubtitleFileEmbedded, domain.SubtitleFileAlreadyEmbedded}; !slices.Equal(reasons, want) {
		t.Errorf("reasons = %v, want %v", reasons, want)
	}
	// The file the video already holds is not probed again.
	if len(runner.ran) != 1 {
		t.Errorf("ffprobe ran %d times, want once", len(runner.ran))
	}
}

func TestSelectLeavesLinksAndFailedProbesAlone(t *testing.T) {
	dir := t.TempDir()
	video := filepath.Join(dir, "Movie.mkv")
	write(t, video, "video")
	write(t, filepath.Join(dir, "Movie.en.srt"), cue)
	runner := &packetRunner{err: errors.New("exit status 1")}
	selection, err := Inspector{Runner: runner}.Select(context.Background(), domain.SubtitleFilePolicy{Embed: true}, video, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(selection.Embed) != 0 || len(selection.Decisions) != 1 || selection.Decisions[0].Reason != domain.SubtitleFileUnreadable {
		t.Fatalf("selection = %+v, want one unreadable file", selection)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (Inspector{Runner: runner}).Select(canceled, domain.SubtitleFilePolicy{Embed: true}, video, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("Select under a canceled context = %v, want context.Canceled", err)
	}
}

func TestContentHashRefusesLinks(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "Movie.en.srt")
	write(t, file, cue)
	hash, err := ContentHash(file)
	if err != nil || hash != hashOf(cue) {
		t.Fatalf("ContentHash = %q, %v; want %q", hash, err, hashOf(cue))
	}
	link := filepath.Join(dir, "Movie.de.srt")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	if _, err := ContentHash(link); err == nil {
		t.Error("ContentHash followed a link")
	}
	if _, err := ContentHash(filepath.Join(dir, "missing.srt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("ContentHash of a missing file = %v, want a not-exist error", err)
	}
	if _, err := ContentHash(dir); err == nil {
		t.Error("ContentHash read a folder")
	}
}

func TestRemainingListsWhatIsStillThereAsItWasSeen(t *testing.T) {
	dir := t.TempDir()
	kept := filepath.Join(dir, "Movie.en.srt")
	write(t, kept, cue)
	at := time.Unix(1_700_000_000, 0).UTC()
	seen := []domain.SubtitleFile{
		{Path: kept, Name: "Movie.en.srt", SizeBytes: 7, ModTime: at},
		{Path: filepath.Join(dir, "Movie.de.srt"), Name: "Movie.de.srt", SizeBytes: 9, ModTime: at},
	}
	// The file on disk has another size than the job saw: it is listed as
	// seen, so a scan finds the difference.
	if got, want := Remaining(seen), []Entry{{Name: "Movie.en.srt", SizeBytes: 7, ModTime: at}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Remaining = %+v, want %+v", got, want)
	}
	current, err := Files(filepath.Join(dir, "Movie.mkv"))
	if err != nil {
		t.Fatal(err)
	}
	if len(current) != 0 {
		t.Fatalf("Files without the video = %+v, want none", current)
	}
}
