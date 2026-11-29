package ffmpeg

import (
	"testing"

	"github.com/zekurio/anvil/pkg/domain"
)

func TestVideoCopyResultNamesWhatDecidedTheCopy(t *testing.T) {
	profile5 := domain.MediaStream{DolbyVision: &domain.DolbyVision{Profile: 5}}
	noFit := &domain.SearchResult{SkipVideoEncode: true, VideoEncodeSkipReason: "CRF search found no candidate satisfying quality and size constraints"}
	for _, test := range []struct {
		name   string
		video  domain.VideoProfile
		source domain.MediaStream
		search *domain.SearchResult
		want   domain.VideoResult
	}{
		{"encoded", domain.VideoProfile{}, domain.MediaStream{}, &domain.SearchResult{CRF: 30}, domain.VideoResultEncoded},
		{"the flow copies", domain.VideoProfile{SkipEncode: true}, domain.MediaStream{}, nil, domain.VideoResultCopiedByFlow},
		{"Dolby Vision", domain.VideoProfile{}, profile5, nil, domain.VideoResultCopiedDolbyVision},
		{"no fit", domain.VideoProfile{}, domain.MediaStream{}, noFit, domain.VideoResultCopiedNoFit},
		// A search skipped because the video was already being copied
		// repeats that reason and decides nothing.
		{"search after a flow copy", domain.VideoProfile{SkipEncode: true}, domain.MediaStream{},
			&domain.SearchResult{SkipVideoEncode: true, VideoEncodeSkipReason: "video encoding disabled by profile"}, domain.VideoResultCopiedByFlow},
		{"search after Dolby Vision", domain.VideoProfile{}, profile5,
			&domain.SearchResult{SkipVideoEncode: true}, domain.VideoResultCopiedDolbyVision},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, reason := videoCopyResult(test.video, test.source, test.search)
			if got != test.want {
				t.Fatalf("result = %q (%s), want %q", got, reason, test.want)
			}
			copied, wantReason := VideoCopyState(test.video, test.source, test.search)
			if copied != (got != domain.VideoResultEncoded) || reason != wantReason {
				t.Fatalf("VideoCopyState = %t, %q; disagrees with %q, %q", copied, wantReason, got, reason)
			}
		})
	}
}
