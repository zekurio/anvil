package marker

import (
	"testing"

	"github.com/zekurio/anvil/pkg/domain"
)

func TestSubtitleFileMarkRoundTrips(t *testing.T) {
	// A slot may hold a colon; a hash never does.
	mark := SubtitleFileMark("en.part:2.srt", "c0ffee")
	tests := []struct {
		name   string
		stream domain.MediaStream
		slot   string
		hash   string
		ok     bool
	}{
		{"as written", domain.MediaStream{Type: "subtitle", Tags: map[string]string{TagSubtitleFile: mark}}, "en.part:2.srt", "c0ffee", true},
		// Matroska stores tag names in upper case.
		{"as matroska returns it", domain.MediaStream{Type: "subtitle", Tags: map[string]string{"ANVIL.SUBTITLE_FILE": " " + mark + " "}}, "en.part:2.srt", "c0ffee", true},
		{"no tag", domain.MediaStream{Type: "subtitle", Tags: map[string]string{"title": "English"}}, "", "", false},
		{"an audio track", domain.MediaStream{Type: "audio", Tags: map[string]string{TagSubtitleFile: mark}}, "", "", false},
		{"no slot", domain.MediaStream{Type: "subtitle", Tags: map[string]string{TagSubtitleFile: "c0ffee:"}}, "", "", false},
		{"no hash", domain.MediaStream{Type: "subtitle", Tags: map[string]string{TagSubtitleFile: ":en.srt"}}, "", "", false},
		{"no separator", domain.MediaStream{Type: "subtitle", Tags: map[string]string{TagSubtitleFile: "c0ffee"}}, "", "", false},
	}
	for _, tt := range tests {
		slot, hash, ok := SubtitleFile(tt.stream)
		if slot != tt.slot || hash != tt.hash || ok != tt.ok {
			t.Errorf("%s: SubtitleFile = %q, %q, %v; want %q, %q, %v", tt.name, slot, hash, ok, tt.slot, tt.hash, tt.ok)
		}
	}
}
