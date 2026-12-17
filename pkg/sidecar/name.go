package sidecar

import (
	"path"
	"slices"
	"strings"

	"github.com/zekurio/anvil/pkg/language"
	"github.com/zekurio/anvil/pkg/mediapath"
)

// formats are the subtitle files anvil embeds, by extension: the ffmpeg
// demuxer that reads the file and the codec that gives. All of them are
// text. An image-based file (.sup, .idx with .sub) is not listed and stays a
// file.
var formats = map[string]struct{ demuxer, codec string }{
	".srt": {"srt", "subrip"},
	".ass": {"ass", "ass"},
	".ssa": {"ass", "ass"},
	".vtt": {"webvtt", "webvtt"},
}

// IsSubtitleFile reports whether a file name has one of the extensions of
// the subtitle files anvil embeds. It looks at the name only.
func IsSubtitleFile(name string) bool {
	_, ok := formats[strings.ToLower(path.Ext(name))]
	return ok
}

// Owner returns the video among videos, the base names of one directory,
// that the subtitle file name belongs to: the one whose name without its
// extension, followed by a dot, starts name. Movie.en.srt belongs to
// Movie.mkv. When several match, the longest wins, so Movie.Extended.en.srt
// goes to Movie.Extended.mkv and not to Movie.mkv; two videos of the same
// name share the first in name order.
func Owner(videos []string, name string) (string, bool) {
	owner, ownerStem := "", ""
	for _, video := range videos {
		stem := stemOf(video)
		if stem == "" || !strings.HasPrefix(name, stem+".") {
			continue
		}
		if owner == "" || len(stem) > len(ownerStem) || (len(stem) == len(ownerStem) && video < owner) {
			owner, ownerStem = video, stem
		}
	}
	return owner, owner != ""
}

func stemOf(video string) string {
	return strings.TrimSuffix(video, path.Ext(video))
}

// Name is what a subtitle file's name says about it.
type Name struct {
	// Slot is the name without the video's, lowercased: "en.forced.srt".
	Slot string
	// Language is normalized, and empty when the name carries none.
	Language        string
	Forced          bool
	HearingImpaired bool
	Default         bool
	// Unknown is the first part of the name that is neither a language nor
	// a known mark. A name with one is not understood, and the file is left
	// alone: what the part means for the track cannot be guessed.
	Unknown string
}

// languageAliases are the codes Bazarr writes for the variants ISO 639 has
// no code for. The track gets the language; Matroska's legacy language
// element holds no region.
var languageAliases = map[string]string{
	"pb": "por", // Brazilian Portuguese
	"zt": "zho", // Traditional Chinese
	"ea": "spa", // Latin American Spanish
}

// ParseName reads the name of a subtitle file that belongs to video (see
// Owner). The parts between the video's name and the extension are, in any
// order, a language as a code, a tag with a region, or a name, and the marks
// forced (or foreign), sdh, cc, hi, and default.
//
// "hi" is both Hindi and the mark Bazarr writes for hearing impaired. It is
// the mark when another part names the language, and Hindi otherwise.
func ParseName(video, name string) Name {
	rest := strings.ToLower(strings.TrimPrefix(name, stemOf(video)+"."))
	parsed := Name{Slot: rest}
	parts := strings.Split(rest, ".")
	// The last part is the extension.
	parts = parts[:len(parts)-1]
	ambiguous := 0
	for _, part := range parts {
		switch part {
		case "forced", "foreign":
			parsed.Forced = true
			continue
		case "sdh", "cc":
			parsed.HearingImpaired = true
			continue
		case "default":
			parsed.Default = true
			continue
		case "hi":
			ambiguous++
			continue
		}
		code, ok := languageAliases[part]
		if !ok {
			code, ok = language.Code(part)
		}
		if !ok || parsed.Language != "" {
			if parsed.Unknown == "" {
				parsed.Unknown = part
			}
			continue
		}
		parsed.Language = code
	}
	if ambiguous > 0 && parsed.Language == "" {
		parsed.Language = "hin"
		ambiguous--
	}
	if ambiguous > 0 {
		parsed.HearingImpaired = true
	}
	return parsed
}

// Videos returns the names among names that are videos, sorted.
func Videos(names []string) []string {
	var videos []string
	for _, name := range names {
		if mediapath.IsVideo(name) {
			videos = append(videos, name)
		}
	}
	slices.Sort(videos)
	return videos
}
