// Package sidecar finds the subtitle files that sit beside a video, such as
// Movie.en.srt beside Movie.mkv, reads what their names and content say, and
// decides which of them a job embeds. The scanner uses the same matching to
// notice a file that arrives after its video was processed.
package sidecar
