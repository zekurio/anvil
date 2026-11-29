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

Subtitles are copied, never converted. Keep subtitles filters by language,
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
