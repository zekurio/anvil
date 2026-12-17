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
		{"Movie.und.srt", Name{Slot: "und.srt"}},
		{"Movie.EN.Forced.SRT", Name{Slot: "en.forced.srt", Language: "eng", Forced: true}},
		{"Movie.de.sdh.ass", Name{Slot: "de.sdh.ass", Language: "deu", HearingImpaired: true}},
		{"Movie.ger.cc.default.vtt", Name{Slot: "ger.cc.default.vtt", Language: "deu", HearingImpaired: true, Default: true}},
		{"Movie.foreign.fr.srt", Name{Slot: "foreign.fr.srt", Language: "fra", Forced: true}},
		// BCP 47 script/region subtags.
		{"Movie.pt-BR.srt", Name{Slot: "pt-br.srt", Language: "por"}},
		{"Movie.zh-Hans.srt", Name{Slot: "zh-hans.srt", Language: "zho"}},
		{"Movie.zh-Hant-TW.srt", Name{Slot: "zh-hant-tw.srt", Language: "zho"}},
		{"Movie.es-419.forced.srt", Name{Slot: "es-419.forced.srt", Language: "spa", Forced: true}},
		// Hyphenated and underscored marks must keep their flags.
		{"Movie.en-forced.srt", Name{Slot: "en-forced.srt", Language: "eng", Forced: true}},
		{"Movie.en_forced.srt", Name{Slot: "en_forced.srt", Language: "eng", Forced: true}},
		{"Movie.en-sdh.srt", Name{Slot: "en-sdh.srt", Language: "eng", HearingImpaired: true}},
		{"Movie.en_hi.srt", Name{Slot: "en_hi.srt", Language: "eng", HearingImpaired: true}},
		{"Movie.en-cc.srt", Name{Slot: "en-cc.srt", Language: "eng", HearingImpaired: true}},
		{"Movie.pt-BR-forced.srt", Name{Slot: "pt-br-forced.srt", Language: "por", Forced: true}},
		{"Movie.en-US_hi_default.srt", Name{Slot: "en-us_hi_default.srt", Language: "eng", HearingImpaired: true, Default: true}},
		{"Movie.en.hi-forced.srt", Name{Slot: "en.hi-forced.srt", Language: "eng", HearingImpaired: true, Forced: true}},
		// Bazarr and provider codes beyond ISO 639-1.
		{"Movie.pb.srt", Name{Slot: "pb.srt", Language: "por"}},
		{"Movie.pob.srt", Name{Slot: "pob.srt", Language: "por"}},
		{"Movie.zt.srt", Name{Slot: "zt.srt", Language: "zho"}},
		{"Movie.zht.srt", Name{Slot: "zht.srt", Language: "zho"}},
		{"Movie.zhs.srt", Name{Slot: "zhs.srt", Language: "zho"}},
		{"Movie.ea.srt", Name{Slot: "ea.srt", Language: "spa"}},
		{"Movie.fil.srt", Name{Slot: "fil.srt", Language: "fil"}},
		{"Movie.yue.srt", Name{Slot: "yue.srt", Language: "yue"}},
		// "hi" is Hindi alone, and hearing impaired beside a language.
		{"Movie.hi.srt", Name{Slot: "hi.srt", Language: "hin"}},
		{"Movie.en.hi.srt", Name{Slot: "en.hi.srt", Language: "eng", HearingImpaired: true}},
		{"Movie.hi.hi.srt", Name{Slot: "hi.hi.srt", Language: "hin", HearingImpaired: true}},
		// Names that cannot be understood without guessing.
		{"Movie.en.2.srt", Name{Slot: "en.2.srt", Language: "eng", Problem: `"2" is neither a language nor one of forced, sdh, cc, hi, default`}},
		{"Movie.en.de.srt", Name{Slot: "en.de.srt", Language: "eng", Problem: `"de" names a second language`}},
		{"Movie.en.und.srt", Name{Slot: "en.und.srt", Language: "eng", Problem: `"und" names a second language`}},
		{"Movie..en.srt", Name{Slot: ".en.srt", Language: "eng", Problem: "contains an empty part between dots"}},
		{"Movie.en..srt", Name{Slot: "en..srt", Language: "eng", Problem: "contains an empty part between dots"}},
		{"Movie..srt", Name{Slot: ".srt", Problem: "contains an empty part between dots"}},
		{"Movie.en-commentary.srt", Name{Slot: "en-commentary.srt", Problem: `"en-commentary" is neither a language nor one of forced, sdh, cc, hi, default`}},
		{"Movie.en-2.srt", Name{Slot: "en-2.srt", Problem: `"en-2" is neither a language nor one of forced, sdh, cc, hi, default`}},
		{"Movie.hi-res.srt", Name{Slot: "hi-res.srt", Problem: `"hi-res" is neither a language nor one of forced, sdh, cc, hi, default`}},
		{"Movie.no-subs.srt", Name{Slot: "no-subs.srt", Problem: `"no-subs" is neither a language nor one of forced, sdh, cc, hi, default`}},
		{"Movie.it-temp.srt", Name{Slot: "it-temp.srt", Problem: `"it-temp" is neither a language nor one of forced, sdh, cc, hi, default`}},
		{"Movie.directors-cut.srt", Name{Slot: "directors-cut.srt", Problem: `"directors-cut" is neither a language nor one of forced, sdh, cc, hi, default`}},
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
	// UTF-8 with BOM and BOM-marked UTF-16 (LE/BE) are unambiguous and accepted;
	// UTF-16 without a BOM is refused because its byte order would be guessed.
	write(t, filepath.Join(dir, "Movie.ja.default.srt"), "\xef\xbb\xbf"+cue)
	write(t, filepath.Join(dir, "Movie.ko.srt"), "\xff\xfe1\x00\n\x00")
	write(t, filepath.Join(dir, "Movie.pl.srt"), "\xfe\xff\x001\x00\n")
	write(t, filepath.Join(dir, "Movie.zh.srt"), "1\x00\n\x00")

	runner := &packetRunner{packets: map[string]string{"Movie.it.vtt": ""}}
	stageDir := filepath.Join(t.TempDir(), "subtitles")
	selection, err := Inspector{Runner: runner, Binary: "ffprobe-test", StageDir: stageDir}.Select(context.Background(),
		domain.SubtitleFilePolicy{Embed: true, Languages: []string{"en", "ger", "spa", "ita", "jpn", "kor", "pol", "zho"}}, video, nil)
	if err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		reason   domain.SubtitleFileReason
		embedded bool
	}
	got := make(map[string]outcome)
	var jaDecision domain.SubtitleFileDecision
	for _, decision := range selection.Decisions {
		got[decision.Name] = outcome{decision.Reason, decision.Embedded}
		if decision.Name == "Movie.ja.default.srt" {
			jaDecision = decision
		}
	}
	want := map[string]outcome{
		"Movie.en.srt":         {domain.SubtitleFileEmbedded, true},
		"Movie.de.forced.ass":  {domain.SubtitleFileEmbedded, true},
		"Movie.fr.srt":         {domain.SubtitleFileLanguage, false},
		"Movie.es.srt":         {domain.SubtitleFileEncoding, false},
		"Movie.it.vtt":         {domain.SubtitleFileUnreadable, false},
		"Movie.en.2.srt":       {domain.SubtitleFileName, false},
		"Movie.ja.default.srt": {domain.SubtitleFileEmbedded, true},
		"Movie.ko.srt":         {domain.SubtitleFileEmbedded, true},
		"Movie.pl.srt":         {domain.SubtitleFileEmbedded, true},
		"Movie.zh.srt":         {domain.SubtitleFileEncoding, false},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("decisions = %v\nwant      %v", got, want)
	}
	if !jaDecision.Default {
		t.Errorf("Movie.ja.default.srt decision.Default = false, want true")
	}
	if len(selection.Seen) != len(want) {
		t.Errorf("seen %d files, want %d", len(selection.Seen), len(want))
	}
	var embedded []string
	for _, file := range selection.Embed {
		embedded = append(embedded, file.Name)
		if file.StagedPath == "" {
			t.Errorf("%s has no StagedPath", file.Name)
		}
	}
	if want := []string{"Movie.de.forced.ass", "Movie.en.srt", "Movie.ja.default.srt", "Movie.ko.srt", "Movie.pl.srt"}; !slices.Equal(embedded, want) {
		t.Fatalf("embedded = %v, want %v", embedded, want)
	}
	forced := selection.Embed[0]
	if forced.Format != "ass" || forced.Codec != "ass" || forced.Language != "deu" || !forced.Forced || forced.Slot != "de.forced.ass" ||
		forced.Hash != hashOf("[Script Info]\n") || forced.Path != filepath.Join(dir, "Movie.de.forced.ass") || forced.SizeBytes != int64(len("[Script Info]\n")) {
		t.Errorf("embedded file = %+v", forced)
	}
	// UTF-16 files stage as decoded UTF-8 while keeping the raw source hash
	// so already-embedded matching and cleanup verification still match disk.
	ko := selection.Embed[3]
	if ko.Hash != hashOf("\xff\xfe1\x00\n\x00") {
		t.Errorf("UTF-16 hash = %q, want raw file hash", ko.Hash)
	}
	if data, err := os.ReadFile(ko.StagedPath); err != nil || string(data) != "1\n" {
		t.Errorf("staged UTF-16 LE = %q, %v; want decoded UTF-8", data, err)
	}
	pl := selection.Embed[4]
	if data, err := os.ReadFile(pl.StagedPath); err != nil || string(data) != "1\n" {
		t.Errorf("staged UTF-16 BE = %q, %v; want decoded UTF-8", data, err)
	}
	// Only a file that passed every check before reaches ffprobe, and it is
	// read from the staged copy with the demuxer its extension names.
	for _, command := range runner.ran {
		if command[0] != "ffprobe-test" || !slices.Contains(command, "-f") {
			t.Errorf("command = %v, want ffprobe-test with a forced demuxer", command)
		}
		probedPath := command[len(command)-1]
		if filepath.Dir(probedPath) == dir {
			t.Errorf("ffprobe read raw library path %s instead of staged copy", probedPath)
		}
		switch name := filepath.Base(probedPath); name {
		case "Movie.en.srt", "Movie.de.forced.ass", "Movie.it.vtt", "Movie.ja.default.srt", "Movie.ko.srt", "Movie.pl.srt":
		default:
			t.Errorf("ffprobe read %s, which is refused before", name)
		}
	}
	// Rejected Movie.it.vtt must not leave a staged file behind.
	entries, err := os.ReadDir(stageDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(selection.Embed) {
		t.Errorf("staged dirs = %d, want only the %d embedded files", len(entries), len(selection.Embed))
	}
}

func TestDecodeSubtitleTextRejectsMalformedUTF16(t *testing.T) {
	for name, raw := range map[string][]byte{
		"UTF-32 LE BOM": {0xFF, 0xFE, 0x00, 0x00, '1', 0x00, 0x00, 0x00},
		"odd-length LE": {0xFF, 0xFE, '1', 0x00, '2'},
		"unpaired high": {0xFF, 0xFE, 0x00, 0xD8},
		"unpaired low":  {0xFF, 0xFE, 0x00, 0xDC},
		"embedded NUL":  {0xFF, 0xFE, '1', 0x00, 0x00, 0x00},
		"UTF-16 no BOM": {'1', 0x00, '\n', 0x00},
		"Windows-1252":  []byte("Se\xf1or\n"),
	} {
		if got, ok := decodeSubtitleText(raw); ok {
			t.Errorf("%s: decodeSubtitleText succeeded with %q, want false", name, got)
		}
	}
	// Surrogate pair (U+1F600 grinning face = D83D DE00) decodes cleanly.
	le := []byte{0xFF, 0xFE, 0x3D, 0xD8, 0x00, 0xDE}
	if got, ok := decodeSubtitleText(le); !ok || string(got) != "😀" {
		t.Errorf("surrogate pair = %q, %t; want 😀, true", got, ok)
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
