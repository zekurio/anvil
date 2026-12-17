package sidecar

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/language"
	"github.com/zekurio/anvil/pkg/marker"
	"github.com/zekurio/anvil/pkg/process"
)

// maxFileBytes bounds how much of a subtitle file is read. Text subtitles
// of a whole film stay far below it; a file above it is not one.
const maxFileBytes = 32 << 20

// Selection is what a job decided about the subtitle files beside its input.
type Selection struct {
	// Embed lists the files to write as tracks, in name order.
	Embed []domain.SubtitleFile
	// Replaced lists the input streams, by index, that an earlier job
	// embedded from a file and that a file in Embed supersedes.
	Replaced []int
	// Seen is every subtitle file of the input, embedded or not.
	Seen []domain.SubtitleFile
	// Decisions holds one record per file in Seen, in the same order.
	Decisions []domain.SubtitleFileDecision
}

// Inspector reads the subtitle files beside a video and decides which of
// them a job embeds.
type Inspector struct {
	Runner process.Runner
	Binary string
	// StageDir, when non-empty, receives a validated UTF-8 copy of every
	// embedded subtitle file (recorded on SubtitleFile.StagedPath) so ffmpeg
	// muxes the exact bytes hashed here and BOM-marked UTF-16 is converted
	// safely. When empty, a temporary directory is used only during probing
	// and removed before Select returns.
	StageDir string
}

// Select decides what happens to every subtitle file of the video at
// videoPath under policy. probe is the video's: a track an earlier job
// embedded names its file, so the same file is not embedded twice and a
// newer one replaces its track.
//
// A file is embedded only when nothing about it has to be guessed. Its name
// must be understood (ParseName), its text must be UTF-8 or BOM-marked UTF-16,
// and ffprobe must read at least one subtitle from it with the demuxer its
// extension names. Everything else stays a file, with the reason on record.
func (i Inspector) Select(ctx context.Context, policy domain.SubtitleFilePolicy, videoPath string, probe *domain.ProbeResult) (Selection, error) {
	entries, err := Files(videoPath)
	if err != nil {
		return Selection{}, err
	}
	wanted := make(map[string]bool, len(policy.Languages))
	for _, value := range policy.Languages {
		if code := language.Normalize(value); code != "" {
			wanted[code] = true
		}
	}
	type mark struct {
		hash  string
		index int
	}
	embedded := make(map[string]mark)
	if probe != nil {
		for _, stream := range probe.Streams {
			if slot, hash, ok := marker.SubtitleFile(stream); ok {
				embedded[slot] = mark{hash: hash, index: stream.Index}
			}
		}
	}

	var selection Selection
	taken := make(map[string]bool, len(entries))
	video := filepath.Base(videoPath)
	for index, entry := range entries {
		name := ParseName(video, entry.Name)
		format := formats[strings.ToLower(path.Ext(entry.Name))]
		file := domain.SubtitleFile{
			Path:            filepath.Join(filepath.Dir(videoPath), entry.Name),
			Name:            entry.Name,
			Slot:            name.Slot,
			Format:          format.demuxer,
			Codec:           format.codec,
			Language:        name.Language,
			Forced:          name.Forced,
			HearingImpaired: name.HearingImpaired,
			Default:         name.Default,
			SizeBytes:       entry.SizeBytes,
			ModTime:         entry.ModTime,
		}
		var (
			reason domain.SubtitleFileReason
			detail string
		)
		switch {
		case name.Problem != "":
			reason, detail = domain.SubtitleFileName, name.Problem
		case taken[file.Slot]:
			reason = domain.SubtitleFileDuplicate
		case len(wanted) > 0 && !wanted[file.Language]:
			reason = domain.SubtitleFileLanguage
		default:
			reason, detail, err = i.inspect(ctx, &file, embedded[file.Slot].hash, index)
			if err != nil {
				return Selection{}, err
			}
		}
		switch reason {
		case domain.SubtitleFileEmbedded:
			taken[file.Slot] = true
			selection.Embed = append(selection.Embed, file)
			if replaced, ok := embedded[file.Slot]; ok {
				selection.Replaced = append(selection.Replaced, replaced.index)
			}
		case domain.SubtitleFileAlreadyEmbedded:
			taken[file.Slot] = true
		}
		selection.Seen = append(selection.Seen, file)
		selection.Decisions = append(selection.Decisions, domain.SubtitleFileDecision{
			Name:            file.Name,
			Codec:           file.Codec,
			Language:        file.Language,
			Forced:          file.Forced,
			HearingImpaired: file.HearingImpaired,
			Default:         file.Default,
			Embedded:        reason == domain.SubtitleFileEmbedded,
			Reason:          reason,
			Detail:          detail,
		})
	}
	return selection, nil
}

// inspect reads the file and fills in what only its content tells: the
// hash, the staged UTF-8 copy (when StageDir is set), and the identity of
// the file that was read. embeddedHash is the hash of the track an earlier
// job embedded from a file of the same slot, or "".
// The error is the context's or a staging I/O failure; everything wrong with
// the file itself is a reason.
func (i Inspector) inspect(ctx context.Context, file *domain.SubtitleFile, embeddedHash string, index int) (domain.SubtitleFileReason, string, error) {
	content, err := readFile(file)
	if err != nil {
		return domain.SubtitleFileUnreadable, err.Error(), nil
	}
	sum := sha256.Sum256(content)
	file.Hash = hex.EncodeToString(sum[:])
	if file.Hash == embeddedHash {
		return domain.SubtitleFileAlreadyEmbedded, "", nil
	}
	text, ok := decodeSubtitleText(content)
	if !ok {
		return domain.SubtitleFileEncoding, "", nil
	}
	stagedDir, stagedPath, keepStaged, err := i.writeStaged(index, file.Name, text)
	if err != nil {
		return "", "", err
	}
	defer func() {
		if !keepStaged {
			_ = os.RemoveAll(stagedDir) //nolint:errcheck // best-effort scratch cleanup
		}
	}()
	events, err := i.events(ctx, stagedPath, file.Format)
	if err != nil {
		keepStaged = false
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		return domain.SubtitleFileUnreadable, err.Error(), nil
	}
	if events == 0 {
		keepStaged = false
		return domain.SubtitleFileUnreadable, fmt.Sprintf("ffprobe finds no subtitle in it with the %s demuxer", file.Format), nil
	}
	if keepStaged {
		file.StagedPath = stagedPath
	}
	return domain.SubtitleFileEmbedded, "", nil
}

// writeStaged writes the validated UTF-8 subtitle bytes into a private
// scratch file so ffprobe (and ffmpeg when StageDir is set) never reads the
// library path directly. Keeping file.Name as the base name preserves clear
// command logs.
func (i Inspector) writeStaged(index int, name string, text []byte) (dir, staged string, keep bool, err error) {
	base := filepath.Base(name)
	if base == "" || base == "." || base == ".." {
		return "", "", false, fmt.Errorf("invalid subtitle file name %q", name)
	}
	if i.StageDir != "" {
		dir = filepath.Join(i.StageDir, strconv.Itoa(index))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", "", false, fmt.Errorf("create subtitle stage dir: %w", err)
		}
		keep = true
	} else {
		dir, err = os.MkdirTemp("", "anvil-sidecar-*")
		if err != nil {
			return "", "", false, fmt.Errorf("create temporary subtitle dir: %w", err)
		}
	}
	staged = filepath.Join(dir, base)
	if err := os.WriteFile(staged, text, 0o600); err != nil {
		_ = os.RemoveAll(dir) //nolint:errcheck // clean up directory we just created
		return "", "", false, fmt.Errorf("stage subtitle file %q: %w", name, err)
	}
	return dir, staged, keep, nil
}

// readFile reads a subtitle file without following a link, and records on
// file the size and time of what it read.
func readFile(file *domain.SubtitleFile) (content []byte, err error) {
	opened, err := os.OpenFile(file.Path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := opened.Close(); closeErr != nil {
			err = errors.Join(err, closeErr)
		}
	}()
	info, err := opened.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	if info.Size() > maxFileBytes {
		return nil, fmt.Errorf("larger than %d MiB", maxFileBytes>>20)
	}
	content, err = io.ReadAll(io.LimitReader(opened, maxFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(content) > maxFileBytes {
		return nil, fmt.Errorf("larger than %d MiB", maxFileBytes>>20)
	}
	file.SizeBytes = info.Size()
	file.ModTime = info.ModTime().UTC()
	return content, nil
}

// ContentHash is the SHA-256 of the subtitle file at path, read the way
// Select reads it: a regular file, never through a link, and no larger than
// a subtitle file gets.
func ContentHash(path string) (string, error) {
	content, err := readFile(&domain.SubtitleFile{Path: path})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:]), nil
}

// decodeSubtitleText returns UTF-8 text ready for ffmpeg, or false when the
// encoding would have to be guessed. UTF-8 (with or without a byte order
// mark, and without NUL bytes) is passed through as written. BOM-marked
// UTF-16 (LE or BE) is unambiguous and decoded to UTF-8 here, because ffmpeg
// 7.1's own UTF-16 subtitle reader corrupts non-ASCII characters at line
// starts. UTF-16 without a BOM is still refused: its byte order is unknown.
func decodeSubtitleText(content []byte) ([]byte, bool) {
	if len(content) >= 2 {
		switch {
		case content[0] == 0xFF && content[1] == 0xFE:
			return decodeUTF16(content[2:], binary.LittleEndian)
		case content[0] == 0xFE && content[1] == 0xFF:
			return decodeUTF16(content[2:], binary.BigEndian)
		}
	}
	if utf8.Valid(content) && bytes.IndexByte(content, 0) < 0 {
		return content, true
	}
	return nil, false
}

func decodeUTF16(body []byte, order binary.ByteOrder) ([]byte, bool) {
	if len(body)%2 != 0 {
		return nil, false
	}
	units := make([]uint16, len(body)/2)
	for i := range units {
		unit := order.Uint16(body[2*i:])
		// A NUL code unit in text means UTF-32 (such as FF FE 00 00) or binary data.
		if unit == 0 {
			return nil, false
		}
		units[i] = unit
	}
	var out bytes.Buffer
	out.Grow(len(body))
	for i := 0; i < len(units); i++ {
		unit := units[i]
		if utf16.IsSurrogate(rune(unit)) {
			if unit < 0xD800 || unit > 0xDBFF || i+1 >= len(units) {
				return nil, false
			}
			low := units[i+1]
			if low < 0xDC00 || low > 0xDFFF {
				return nil, false
			}
			out.WriteRune(utf16.DecodeRune(rune(unit), rune(low)))
			i++
			continue
		}
		out.WriteRune(rune(unit))
	}
	return out.Bytes(), true
}

// eventArgs makes ffprobe read path with one demuxer and count what it
// reads. Naming the demuxer keeps ffprobe from taking the file for whatever
// its content looks like, a playlist that names other files included.
func eventArgs(path, demuxer string) []string {
	return []string{"-v", "error", "-f", demuxer, "-count_packets",
		"-show_entries", "stream=codec_type,nb_read_packets", "-print_format", "json", path}
}

// events counts the subtitles ffprobe reads from the file.
func (i Inspector) events(ctx context.Context, path, demuxer string) (int, error) {
	runner := i.Runner
	if runner == nil {
		runner = process.OSRunner{}
	}
	binary := i.Binary
	if binary == "" {
		binary = "ffprobe"
	}
	result, err := runner.Run(ctx, process.Command{Name: binary, RequireFullStdout: true, Args: eventArgs(path, demuxer)})
	if err != nil {
		return 0, fmt.Errorf("ffprobe cannot read it: %w", err)
	}
	var raw struct {
		Streams []struct {
			CodecType string `json:"codec_type"`
			// ffprobe leaves the count out when it read nothing.
			Packets string `json:"nb_read_packets"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(result.Stdout, &raw); err != nil {
		return 0, fmt.Errorf("parse ffprobe output: %w", err)
	}
	if len(raw.Streams) != 1 || raw.Streams[0].CodecType != "subtitle" {
		return 0, nil
	}
	count, err := strconv.Atoi(raw.Streams[0].Packets)
	if err != nil {
		return 0, nil
	}
	return count, nil
}

// Remaining lists what a job leaves of the subtitle files it saw, for the
// digest its occurrence accounts for: every file that is still there, as
// the job saw it. A file the publish step deleted is not, and neither is
// one that went away by itself. A file replaced since is listed as it was,
// so the next scan finds another digest and queues the video again.
func Remaining(seen []domain.SubtitleFile) []Entry {
	var entries []Entry
	for _, file := range seen {
		if _, err := os.Lstat(file.Path); errors.Is(err, os.ErrNotExist) {
			continue
		}
		entries = append(entries, Entry{Name: file.Name, SizeBytes: file.SizeBytes, ModTime: file.ModTime})
	}
	return entries
}
