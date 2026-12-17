package marker

import (
	"strings"

	"github.com/zekurio/anvil/pkg/domain"
)

const TagProcessed = "anvil.processed"

func Processed(probe domain.ProbeResult) bool {
	for _, stream := range probe.Streams {
		if stream.Type != "video" || stream.AttachedPic() {
			continue
		}
		for key, value := range stream.Tags {
			if strings.EqualFold(strings.TrimSpace(key), TagProcessed) && strings.EqualFold(strings.TrimSpace(value), "true") {
				return true
			}
		}
	}
	return false
}

// TagSubtitleFile marks a subtitle track anvil embedded from a file beside
// the video. Its value names the file, by what was left of its name without
// the video's (its slot), and the SHA-256 of its content. A later job reads
// it to replace the track when a newer file of the same name turns up, and
// to leave a file alone that is already in the video.
const TagSubtitleFile = "anvil.subtitle_file"

// SubtitleFileMark is the value of TagSubtitleFile for a file.
func SubtitleFileMark(slot, hash string) string {
	return hash + ":" + slot
}

// SubtitleFile reads the mark of a subtitle track. ok is false for a track
// that carries none, which is every track anvil did not embed from a file.
func SubtitleFile(stream domain.MediaStream) (slot, hash string, ok bool) {
	if stream.Type != "subtitle" {
		return "", "", false
	}
	for key, value := range stream.Tags {
		// Matroska stores tag names in upper case.
		if !strings.EqualFold(strings.TrimSpace(key), TagSubtitleFile) {
			continue
		}
		hash, slot, found := strings.Cut(strings.TrimSpace(value), ":")
		if !found || hash == "" || slot == "" {
			return "", "", false
		}
		return slot, hash, true
	}
	return "", "", false
}
