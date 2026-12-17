package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/zekurio/anvil/pkg/control"
	"github.com/zekurio/anvil/pkg/domain"
)

func TestShowListsSubtitleFiles(t *testing.T) {
	report := control.JobShowResponse{
		Job: control.JobDetail{ID: 7, Slug: "calm-otter", State: "replacing", Library: "movies", AttemptCount: 1},
		PublishOperation: &control.PublishOperationDetail{
			Kind: "replacement", Mode: "replace", Stage: "published",
			DestinationPath:      "/media/movies/Film.mkv",
			CleanupSubtitleFiles: []string{"/media/movies/Film.en.srt"},
		},
		StreamSelection: []control.AttemptStreamSelection{{
			AttemptID: 3, AttemptNumber: 1,
			Decision: &domain.StreamSelectionDecision{
				Kind: domain.StreamKindSubtitle, Rule: domain.StreamSelectionRuleKeepAll,
				Files: []domain.SubtitleFileDecision{
					{Name: "Film.en.srt", Language: "eng", Embedded: true, Reason: domain.SubtitleFileEmbedded},
					{Name: "Film.directors-cut.srt", Reason: domain.SubtitleFileName, Detail: `"directors-cut" is neither a language nor one of forced, sdh, cc, hi, default`},
				},
			},
		}},
		Attempts: []control.AttemptDetail{},
	}
	var out bytes.Buffer
	if err := writeJobShow(&out, report); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, value := range []string{
		"Cleanup subtitle files:\n    /media/movies/Film.en.srt",
		`file "Film.en.srt" eng: embedded`,
		`file "Film.directors-cut.srt" <none>: left alone, its name is not understood ("directors-cut" is neither a language nor one of forced, sdh, cc, hi, default)`,
	} {
		if !strings.Contains(text, value) {
			t.Errorf("missing %q\n%s", value, text)
		}
	}
}
