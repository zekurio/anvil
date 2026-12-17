package sidecar

import (
	"fmt"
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
	// Language is normalized, and empty when the name carries none (or "und").
	Language        string
	Forced          bool
	HearingImpaired bool
	Default         bool
	// Problem explains why the name was not understood, or is empty when every
	// part was recognized. A name with a problem leaves the file alone: what
	// an unknown part means for the track cannot be guessed.
	Problem string
}

// languageAliases are the codes Bazarr and subtitle providers write for the
// variants ISO 639 has no code for. The track gets the language; Matroska's
// legacy language element holds no region.
var languageAliases = map[string]string{
	"pb":  "por", // Brazilian Portuguese
	"pob": "por", // Brazilian Portuguese (3-letter)
	"zt":  "zho", // Traditional Chinese
	"zht": "zho", // Traditional Chinese (3-letter)
	"zhs": "zho", // Simplified Chinese (3-letter)
	"ea":  "spa", // Latin American Spanish
}

// ParseName reads the name of a subtitle file that belongs to video (see
// Owner). The parts between the video's name and the extension are, in any
// order, a language (a code, a BCP 47 tag with a script/region, a name, or
// "und") and the marks forced (or foreign), sdh, cc, hi, and default. A part
// may also join a language and trailing marks with "-" or "_" (such as
// "en-forced" or "pt-BR_sdh").
//
// "hi" is both Hindi and the mark Bazarr writes for hearing impaired. It is
// the mark when another part names the language, and Hindi otherwise.
func ParseName(video, name string) Name {
	rest := strings.ToLower(strings.TrimPrefix(name, stemOf(video)+"."))
	parsed := Name{Slot: rest}
	parts := strings.Split(rest, ".")
	// The last part is the extension.
	parts = parts[:len(parts)-1]

	hasLang := false
	ambiguous := 0
	setProblem := func(message string) {
		if parsed.Problem == "" {
			parsed.Problem = message
		}
	}
	applyMark := func(token string) bool {
		switch token {
		case "forced", "foreign":
			parsed.Forced = true
			return true
		case "sdh", "cc":
			parsed.HearingImpaired = true
			return true
		case "default":
			parsed.Default = true
			return true
		case "hi":
			ambiguous++
			return true
		default:
			return false
		}
	}
	applyLang := func(code, raw string) {
		if hasLang {
			setProblem(fmt.Sprintf("%q names a second language", raw))
			return
		}
		hasLang = true
		parsed.Language = code
	}

	for _, part := range parts {
		if part == "" {
			setProblem("contains an empty part between dots")
			continue
		}
		if applyMark(part) {
			continue
		}
		if part == "und" {
			applyLang("", part)
			continue
		}
		if code, ok := lookupLanguage(part); ok {
			applyLang(code, part)
			continue
		}
		if lang, hasCompoundLang, marks, ok := splitCompoundPart(part); ok {
			if hasCompoundLang {
				applyLang(lang, part)
			}
			for _, mark := range marks {
				applyMark(mark)
			}
			continue
		}
		setProblem(fmt.Sprintf("%q is neither a language nor one of forced, sdh, cc, hi, default", part))
	}
	if ambiguous > 0 && !hasLang {
		parsed.Language = "hin"
		ambiguous--
	}
	if ambiguous > 0 {
		parsed.HearingImpaired = true
	}
	return parsed
}

func lookupLanguage(part string) (string, bool) {
	if code, ok := languageAliases[part]; ok {
		return code, true
	}
	return language.Code(part)
}

func isMark(token string) bool {
	switch token {
	case "forced", "foreign", "sdh", "cc", "hi", "default":
		return true
	default:
		return false
	}
}

// splitCompoundPart parses a single dot-part that joins a language tag and
// trailing marks with "-" or "_", such as "en-forced", "pt-br_sdh", or
// "sdh-forced". Any unrecognized or empty token rejects the whole part.
func splitCompoundPart(part string) (lang string, hasLang bool, marks []string, ok bool) {
	if !strings.ContainsAny(part, "-_") {
		return "", false, nil, false
	}
	tokens := strings.Split(strings.ReplaceAll(part, "_", "-"), "-")
	for _, token := range tokens {
		if token == "" {
			return "", false, nil, false
		}
	}
	// All tokens are marks (for example "hi-forced" or "sdh-default").
	if allMarks(tokens) {
		return "", false, tokens, true
	}
	// Match the longest leading language tag (up to lang-script-region), and
	// require every remaining token to be a known mark.
	for k := min(3, len(tokens)-1); k >= 1; k-- {
		if !allMarks(tokens[k:]) {
			continue
		}
		prefix := strings.Join(tokens[:k], "-")
		if prefix == "und" {
			return "", true, tokens[k:], true
		}
		if code, found := lookupLanguage(prefix); found {
			return code, true, tokens[k:], true
		}
	}
	return "", false, nil, false
}

func allMarks(tokens []string) bool {
	if len(tokens) == 0 {
		return false
	}
	for _, token := range tokens {
		if !isMark(token) {
			return false
		}
	}
	return true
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
