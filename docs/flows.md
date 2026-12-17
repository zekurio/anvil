# Flows

A flow is a chart of nodes with exactly one input. Anvil evaluates it for each
file right after probing it, on every attempt:

- A condition node tests a fact from the probe and continues on its `true`
  or `false` output.
- An action node sets one part of the plan. When two nodes on a file's path
  set the same part, the last one wins. Encode video and Copy video share the
  video part.
- An output node ends the flow. Replace file runs the pipeline and swaps the
  source for the result. Move file runs it and publishes the result to its
  destination folder, below the same subfolders as in the library unless you
  turn that off. It deletes the source, and the folders it leaves empty when
  asked, or keeps the source for a downloader that still seeds it. Skip file
  marks the job skipped and leaves the file alone.

Whatever no node sets is left alone. A flow that is only Input file and
Replace file is a remux to MKV. It copies video, audio, and subtitles, and
keeps every track, title, attachment, and chapter.

Every output of every node on a path has to be connected, and a flow cannot
loop. A flow can have at most 500 nodes and 2000 edges. The editor will not
save a flow with errors. Saving changes what the
next attempt of every job in the assigned libraries does. Attempts that are
already running keep the flow they started with.

A flow cannot change what the engine does itself. Anvil always probes the
input, writes the output as MKV on the destination filesystem, validates it,
and publishes through the journal. It never overwrites an existing
destination. It tags the video stream of what it publishes with
`anvil.processed=true` and records a sample of the file's content, and a later
job whose input has either is skipped. Requeueing a file runs it again anyway.
The one thing a job still does to a processed file is add subtitle files, when
the flow has an [Embed subtitle files](audio-subtitles.md#subtitle-files) node
on the file's path.

A completed job says what it did with the video: Done for an encode, Remuxed
when the flow copies the video, Video kept when the encode had to copy it,
because no quality setting met the target within the size limit or because a
Dolby Vision profile has no base layer that plays without the RPU, and
Subtitles added when the file was already processed and the job only embedded
subtitle files.

There is no per-file flow override, no scaling node, and no tone mapping.

## Node reference

Condition nodes read where the file came from, the main video stream, the
audio tracks, subtitle files beside the video, or the file as a whole. Each has
a `true` and a `false` output.

| Node | True when | Options and defaults |
| --- | --- | --- |
| `check.library` Check library | The file was queued from one of the chosen libraries. | Library names. Default none, which is a warning: every file takes the false branch. A name no library has is a warning too. |
| `check.path` Check path | The file's path below the library root matches any of the globs. | Globs as library rules write them, such as `Anime/**`; one without `/` also matches the file name. Default `Anime/**`. |
| `check.video_codec` Check video codec | The video codec is one of the chosen ones. | `h264`, `hevc`, `av1`, `vp9`, `vp8`, `mpeg2`, `mpeg4`, `mpeg1`, `vc1`, `wmv3`, `theora`, `prores`. Default `av1`. |
| `check.resolution` Check resolution | The resolution class is at least, or at most, the chosen one. | `480p`, `720p`, `1080p`, `1440p`, `2160p`. Default at least `1080p`. A frame reaches a class by width or by height, so 1920x800 is `1080p`. |
| `check.hdr` Check HDR | The video is any of the chosen formats. | `hdr10`, `hlg`, `dolby_vision`. Default all three. Dolby Vision on an HDR10 or HLG base layer counts as both. |
| `check.bitrate` Check bitrate | The overall bitrate, from file size and duration, is above or below a value. | Default above 8000 kb/s. False when the duration is unknown. |
| `check.file_size` Check file size | The file is above or below a size. | Default above 1024 MiB. |
| `check.audio_language` Check audio language | Any audio track is in one of the languages. | Language tags, or `orig`. Default `eng`. An untagged track never matches. |
| `check.audio_codec` Check audio codec | Any audio track uses one of the codecs. | Codec names as ffprobe prints them. Default `truehd`, `dts`. |
| `check.audio_channels` Check audio channels | Any audio track has more channels than a layout. | Stereo or 5.1. Default stereo. |
| `check.subtitle_files` Check subtitle files | Supported subtitle files with recognized names sit beside the video (in one of the listed languages, when given). | Languages, empty for any valid subtitle file. |

Action nodes each have one output.

| Node | Sets | Options and defaults |
| --- | --- | --- |
| `video.encode` Encode video | Re-encodes the video. | Codec `av1`, `hevc`, or `h264`. Backend `software`, `qsv`, `vaapi`, or `amf`. Preset `6`. Bit depth 10 or 8. Quality is a target or a fixed CRF. Target: metric `vmaf` or `xpsnr`, score 95, CRF 18 to 40, smallest saving 20%, copy or encode when no CRF fits. Fixed CRF: 28. Search: samples to take, sample length `20s`, samples to test (0, all). Advanced: extra encoder arguments. |
| `video.copy` Copy video | Keeps the source video stream. | None. |
| `video.crop` Crop black bars | Turns black bar detection on. | Smallest picture to keep 70%. Advanced: sample windows, frames per window 300, offsets, black threshold 64, rounding 16 px, alignment 2 px, narrowest and shortest crop 128 px. |
| `audio.keep` Keep audio tracks | Which audio tracks stay. | Languages, empty for all. When no track matches: keep every track, keep the first, or fail the job. Keep commentary. Count untagged tracks as the original language. |
| `audio.encode` Encode audio | Re-encodes kept tracks to one codec. | Codec `opus`, `aac`, `ac3`, `eac3`, or `flac`. Default `eac3` at 96 kb/s per channel. Only these source codecs: default `truehd`, `dts`, empty for every kept track. |
| `audio.downmix` Downmix audio | Reduces tracks with more channels than a layout. | Largest layout 5.1 or stereo. Default 5.1, `eac3`, 96 kb/s per channel. |
| `subtitles.keep` Keep subtitles | Which subtitle tracks stay. | Languages, empty for all. The same fallback choices as audio. Keep forced, SDH, and commentary tracks. Count untagged tracks as the original language. |
| `subtitles.drop_bitmap` Remove image subtitles | Drops image-based tracks. | None. |
| `subtitles.remove_all` Remove all subtitles | Drops every subtitle track. | None. |
| `subtitles.embed_files` Embed subtitle files | Adds the subtitle files beside the video as tracks. | Languages, empty for every file. Keep the files, off by default: an embedded file is deleted after the publish. See [Subtitle files](audio-subtitles.md#subtitle-files). |
| `container.metadata` Clean metadata | Container metadata, track titles, attachments, chapters. | Each is preserve or strip. Track titles can also be standardized, and default to strip. The rest default to preserve. |

`input` Input file starts the flow. `output.replace` Replace file,
`output.move` Move file, and `output.skip` Skip file end it. Move file takes a
destination folder, an absolute path with no default. It keeps the folder
structure and deletes the source by default, and removes emptied folders only
when asked.
