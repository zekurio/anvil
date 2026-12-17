# Audio and subtitles

Without an audio node every audio track is kept and copied. Keep audio tracks
filters by language. Its commentary switch only applies once languages are
listed. With an empty list every track stays, commentary included.

Encode audio re-encodes the kept tracks its source codec list names. A track
that is already in the target codec is copied, and so is every track the list
does not name. Downmix audio re-encodes tracks that have more channels than
its layout and leaves the others alone. When both nodes claim a track, the
downmix uses the Encode audio codec and bitrate.

Bitrates are per channel. A 5.1 track at 96 kb/s per channel is encoded at
576 kb/s. Zero uses the encoder's default, and FLAC takes no bitrate. Anvil
keeps the result inside what each encoder accepts and records a note on the
track when it adjusts something:

| Codec | Encoder | Layouts | Bitrate limits |
| --- | --- | --- | --- |
| `opus` | `libopus` | Mono to 7.1 | At most 256 kb/s per channel. |
| `aac` | `aac` | Mono to 5.1, and 7.1. A 6.1 track becomes 5.1. | None. |
| `ac3` | `ac3` | Mono to 5.1. Wider tracks become 5.1. | At least 32 kb/s per channel, 640 kb/s in total. |
| `eac3` | `eac3` | Mono to 5.1. Wider tracks become 5.1. | At least 32 kb/s per channel, 4096 kb/s in total. |
| `flac` | `flac` | Mono to 7.1 | Lossless. |

A track with more than eight channels, or with an unknown channel count, is
copied. Validation checks every re-encoded track against the codec and channel
count that was planned.

Subtitle tracks are copied, never converted. Keep subtitles filters by language,
and its forced, SDH, and commentary switches also apply only once languages
are listed. Remove image subtitles drops `hdmv_pgs_subtitle`, `dvd_subtitle`,
`dvb_subtitle`, and `xsub` tracks before the language rules run, so no
fallback brings one back. Remove all subtitles wins over a Keep subtitles
node on the same path.

When a flow keeps `orig` and Anvil cannot learn the original language, because
the library has no Arr connection or the lookup failed, the language filters
are turned off for that job and no track is dropped by language. Dropping
tracks on a guess is how the only useful audio track gets lost. Test on a file
never asks an Arr, so it shows this case for every flow that uses `orig`.

## Subtitle files

Embed subtitle files adds the subtitle files that sit beside a video, such as
the ones Bazarr downloads, to the output as tracks. A file belongs to the
video whose name it starts with: `Film (2020).en.srt` belongs to
`Film (2020).mkv`. When two videos match, the one with the longer name gets
the file.

Anvil reads `.srt`, `.ass`, `.ssa`, and `.vtt` files. SubRip and ASS text goes
into the track as it is, and WebVTT becomes SubRip. Between the video's name
and the extension the file name may carry these parts, in any order:

| Part | Meaning |
| --- | --- |
| A language | A code (`en`, `eng`, `ger`, `fil`, `yue`), a tag with a script or region (`pt-BR`, `zh-Hans`, `es-419`), a name (`german`), `und` for untagged, or Bazarr's `pb`/`pob`, `zt`/`zht`, `zhs`, and `ea`. It becomes the track's language. A file without one is embedded untagged. |
| `forced`, `foreign` | A forced track. |
| `sdh`, `cc`, `hi` | A track for the hearing impaired. `hi` on its own is Hindi. |
| `default` | The default subtitle track. |

Marks may also be joined to a language with `-` or `_`, as in `Film.en-forced.srt`
or `Film.pt-BR_sdh.srt`.

A file is embedded only when nothing about it has to be guessed. It stays
where it is, and the job says why, when:

- its name has a part that is none of the above, as in `Film.en.2.srt` or `Film.en-commentary.srt`,
- its language is not in the node's list,
- its text is not UTF-8 or UTF-16 with a byte order mark,
- FFmpeg reads no subtitle from it in the format its extension names, or
- it is a link, not a regular file, or larger than 32 MiB.

Anvil decodes BOM-marked UTF-16 to UTF-8 itself before handing the file to
FFmpeg, so Windows-saved UTF-16 files embed cleanly. Legacy 8-bit encodings
(such as Windows-1252) and BOM-less UTF-16 are never guessed; save them as
UTF-8. Bazarr can convert what it downloads to UTF-8. Image subtitles (`.sup`,
`.idx` with `.sub`) and files in a `Subs` folder are not picked up.

The new tracks follow the ones the video already has, in name order. Each
carries the name and a hash of its file in the `anvil.subtitle_file` tag, so
Anvil knows later which file a track came from. On a path with this node,
Keep subtitles and Remove all subtitles do not apply to tracks that came from
a file: the node's own language list decides which files go in, and Remove
all subtitles together with Embed subtitle files leaves exactly the tracks
from the files.

By default the file is deleted once the result is published. Anvil deletes
only a file whose track it found in the published result, and only while the
file still has the content that was embedded. A file that changed in the
meantime stays and is picked up by the next job. A Move file output that
keeps the source keeps its subtitle files too. With Keep the files on, the
files stay, and a later job sees the tag and does not embed them twice.

A subtitle file that arrives after its video was processed queues the video
again, and so does one that changed. That job copies every stream and only
adds the file, and a file that changed replaces the track of the same name.
When the flow standardizes track titles, only the newly added subtitle tracks
are titled and existing tracks keep their titles. The job shows as Subtitles
added. The flow still decides: the processed file runs through it again, and
the file is embedded only when the path it takes reaches an Embed subtitle
files node. A flow that skips video that is already AV1 can place a Check
subtitle files node on the AV1 branch to route videos with sidecar files
through Copy video and Embed subtitle files while still skipping the rest.

If you use Bazarr and leave Keep the files off, enable **Use Embedded
Subtitles** (and disable **Ignore Embedded Subtitles**) in Bazarr's settings
so Bazarr sees the embedded tracks and does not keep re-downloading files
Anvil just deleted.

Adding the node to a flow refreshes its libraries and queues every video that
has subtitle files beside it. Test on a file lists the files and what would
happen to each, without checking whether Anvil processed the video before.
