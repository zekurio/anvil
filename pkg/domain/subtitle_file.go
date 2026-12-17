package domain

import "time"

// SubtitleFile is a subtitle file beside a video that a job embeds as a
// track: what its name says about it, and the file as it was when the job
// read it.
type SubtitleFile struct {
	Path string
	// StagedPath is the attempt-local UTF-8 copy of the file that ffmpeg reads
	// so the muxed bytes always match Hash (and BOM-marked UTF-16 is decoded
	// before ffmpeg sees it). Empty falls back to Path, as in a flow dry run.
	StagedPath string `json:"-"`
	// Name is the file's base name, and Slot what is left of it without the
	// video's name, lowercased: "en.forced.srt" for Movie.en.forced.srt
	// beside Movie.mkv. A track embedded from a file carries the slot, so a
	// newer file of the same name replaces the track instead of joining it.
	Name string
	Slot string
	// Format is the ffmpeg demuxer the file is read with and Codec the
	// subtitle codec that gives, by ffprobe's name.
	Format string
	Codec  string
	// Language is normalized (language.Normalize), and empty when the name
	// carries none.
	Language        string
	Forced          bool
	HearingImpaired bool
	Default         bool
	// SizeBytes and ModTime are the file's as the job read it. A scan tells
	// by them whether the file is one the job accounted for (sidecar.Digest).
	SizeBytes int64
	ModTime   time.Time
	// Hash is the SHA-256 of the content. The track carries it too, which is
	// how a later job knows the file is already in the video, and the
	// publish step deletes the file only while it still has that content.
	Hash string
}

// SubtitleFileTag is the mark a subtitle track embedded from a file carries,
// for one subtitle track of an output.
type SubtitleFileTag struct {
	Index int
	Value string
}

// SubtitleFileReason says why a subtitle file was embedded or left alone.
// The values are stored in attempt events: never rename or reuse one.
type SubtitleFileReason string

const (
	SubtitleFileEmbedded SubtitleFileReason = "embedded"
	// SubtitleFileAlreadyEmbedded is a file whose content the video already
	// holds as a track, from a job that kept the file.
	SubtitleFileAlreadyEmbedded SubtitleFileReason = "already_embedded"
	// SubtitleFileLanguage is a file in a language the profile does not list.
	SubtitleFileLanguage SubtitleFileReason = "language_not_requested"
	// SubtitleFileName is a file whose name holds a part that is neither a
	// language nor one of the known marks.
	SubtitleFileName SubtitleFileReason = "name_not_understood"
	// SubtitleFileEncoding is a file whose text is neither UTF-8 nor
	// BOM-marked UTF-16. Any other encoding would have to be guessed.
	SubtitleFileEncoding SubtitleFileReason = "not_utf8"
	// SubtitleFileUnreadable is a file that is not a regular file, is too
	// large, or holds no subtitle of the format its extension names.
	SubtitleFileUnreadable SubtitleFileReason = "unreadable"
	// SubtitleFileDuplicate is a second file of the same slot, which differs
	// from the first in the case of its name only.
	SubtitleFileDuplicate SubtitleFileReason = "duplicate"
)

// SubtitleFileDecision records what happened to one subtitle file found
// beside the input.
type SubtitleFileDecision struct {
	Name            string             `json:"name"`
	Codec           string             `json:"codec,omitempty"`
	Language        string             `json:"language,omitempty"`
	Forced          bool               `json:"forced,omitempty"`
	HearingImpaired bool               `json:"hearing_impaired,omitempty"`
	Default         bool               `json:"default,omitempty"`
	Embedded        bool               `json:"embedded"`
	Reason          SubtitleFileReason `json:"reason"`
	// Detail adds what the reason alone does not say, such as the part of
	// the name that was not understood.
	Detail string `json:"detail,omitempty"`
}

// Outcome says in a few words what happened to the file, for a list an
// operator reads.
func (d SubtitleFileDecision) Outcome() string {
	text := string(d.Reason)
	switch d.Reason {
	case SubtitleFileEmbedded:
		text = "embedded"
	case SubtitleFileAlreadyEmbedded:
		text = "already in the video"
	case SubtitleFileLanguage:
		text = "left alone, its language is not listed"
	case SubtitleFileName:
		text = "left alone, its name is not understood"
	case SubtitleFileEncoding:
		text = "left alone, its text is not UTF-8 or UTF-16"
	case SubtitleFileUnreadable:
		text = "left alone, it cannot be read as subtitles"
	case SubtitleFileDuplicate:
		text = "left alone, another file has the same name"
	}
	if d.Detail != "" {
		text += " (" + d.Detail + ")"
	}
	return text
}

// SubtitleFileCleanup records what the publish step did with one subtitle
// file the result holds as a track: deleted it, or left it with the reason.
type SubtitleFileCleanup struct {
	Name    string `json:"name"`
	Deleted bool   `json:"deleted"`
	Reason  string `json:"reason,omitempty"`
}
