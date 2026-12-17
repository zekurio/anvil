package sidecar

import (
	"bytes"
	"context"
	"crypto/sha256"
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
}

// Select decides what happens to every subtitle file of the video at
// videoPath under policy. probe is the video's: a track an earlier job
// embedded names its file, so the same file is not embedded twice and a
// newer one replaces its track.
//
// A file is embedded only when nothing about it has to be guessed. Its name
// must be understood (ParseName), its text must be UTF-8, and ffprobe must
// read at least one subtitle from it with the demuxer its extension names. Everything else stays a file, with the
// reason on record.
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
	for _, entry := range entries {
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
		case name.Unknown != "":
			reason, detail = domain.SubtitleFileName, fmt.Sprintf("%q is neither a language nor one of forced, sdh, cc, hi, default", name.Unknown)
		case taken[file.Slot]:
			reason = domain.SubtitleFileDuplicate
		case len(wanted) > 0 && !wanted[file.Language]:
			reason = domain.SubtitleFileLanguage
		default:
			reason, detail, err = i.inspect(ctx, &file, embedded[file.Slot].hash)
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
			Embedded:        reason == domain.SubtitleFileEmbedded,
			Reason:          reason,
			Detail:          detail,
		})
	}
	return selection, nil
}

// inspect reads the file and fills in what only its content tells: the
// hash, and the identity of the file that was read. embeddedHash is the hash
// of the track an earlier job embedded from a file of the same slot, or "".
// The error is the context's; everything wrong with the file is a reason.
func (i Inspector) inspect(ctx context.Context, file *domain.SubtitleFile, embeddedHash string) (domain.SubtitleFileReason, string, error) {
	content, err := readFile(file)
	if err != nil {
		return domain.SubtitleFileUnreadable, err.Error(), nil
	}
	sum := sha256.Sum256(content)
	file.Hash = hex.EncodeToString(sum[:])
	if file.Hash == embeddedHash {
		return domain.SubtitleFileAlreadyEmbedded, "", nil
	}
	if !utf8Text(content) {
		return domain.SubtitleFileEncoding, "", nil
	}
	events, err := i.events(ctx, file.Path, file.Format)
	if err != nil {
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		return domain.SubtitleFileUnreadable, err.Error(), nil
	}
	if events == 0 {
		return domain.SubtitleFileUnreadable, fmt.Sprintf("ffprobe finds no subtitle in it with the %s demuxer", file.Format), nil
	}
	return domain.SubtitleFileEmbedded, "", nil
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

// utf8Text reports whether ffmpeg reads the text as it was written: UTF-8,
// with or without a byte order mark. Any other encoding would have to be
// guessed, and a wrong guess is a track of garbled text.
//
// UTF-16 is refused although ffmpeg converts it, because the conversion is
// broken: ffmpeg 7.1 drops the rest of a character outside ASCII that starts
// a line, and writes the track without an error. A zero byte is refused with
// it. It is valid UTF-8, but in a text file it means UTF-16 without a byte
// order mark, and ffmpeg stops reading there.
func utf8Text(content []byte) bool {
	return utf8.Valid(content) && bytes.IndexByte(content, 0) < 0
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
