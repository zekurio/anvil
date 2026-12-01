# Video

## CRF search

With a quality target, Anvil looks for the highest integer CRF between Lowest
CRF and Highest CRF that still meets the target. It measures the upper
endpoint first, then the midpoint. After that it estimates the next CRF from
the last two scores. Estimates get a fixed budget, the number of bisections the
original range would need. A flat or reversed slope, or a spent budget, falls
back to plain bisection. Good estimates converge fast, and a bad score curve
still can't drag the search through every CRF.

The search assumes quality and size both drop as CRF rises, and it only
accepts CRFs it actually measured. The winner also has to meet the smallest
saving worth encoding. If nothing fits, Anvil copies the video stream. With
"Encode anyway" it also searches the size boundary, then picks the best
measured quality within the size limit, or the best measured quality overall
if no candidate fits the limit. A failed process or score always fails the
attempt, in that mode too.

Samples to take are evenly spaced. Zero takes one sample per 12 minutes of
input, rounded up, and the sample length defaults to `20s`. When the samples
would cover 85% or more of the input, Anvil scores the whole video once
instead. It cuts clips at seekable keyframes, so a clip can include
preroll. Every candidate reuses the same clips and the same encoder settings
as the final encode. Anvil regenerates sample timestamps at the reported frame
rate, or 25 fps when that is unknown, so cutting reordered GOPs leaves no gaps.
Final encodes keep the source timeline and pass every source frame to the
encoder, so duplicate-timestamp and VFR sources come out full length. Each
encoded clip must decode to the same frame count as its reference.

Samples to test cuts the cost of a search over many samples. The
first test, at Highest CRF, encodes and scores every sample, and the rest of
the search measures only that many of the lowest scorers. The first test
also counts as a trial on the kept samples, so no clip is encoded twice at
the same CRF. With 10 samples, 3 kept, and 5 trials, the search encodes 22
clips instead of 50. The score and the saving both come from the kept
samples, so the hardest scenes decide the quality, and the saving estimate
describes those scenes, not the whole file. Zero tests every sample. So does
a value at or above the number of samples a file gets, and so does the
whole-file sample of a short input. With a fixed sample count the value
can't be higher than that count.

VMAF uses ab-av1's default model and scaling. Sources smaller than 1728x972
get bicubic upscaling to 1080p. Sources larger than 2560x1440 use the
`vmaf_4k_v0.6.1` model, and those smaller than 3456x1944 get upscaled to 4K.
That way a VMAF target means the same thing at every resolution. XPSNR takes
the lowest of the Y, U, and V plane averages FFmpeg reports, then the
arithmetic mean across samples. Comparisons pair frames by index at fixed
analysis rates, 25 fps for VMAF and 60 fps for XPSNR. FFmpeg reports infinite
XPSNR for identical images, and Anvil records that as 100 so results stay valid
JSON. There is no HDR-specific metric model.

Savings compare the total bytes of the encoded clips with the reference clips.
Both are video-only Matroska clips, container overhead included. Audio,
subtitles, and attachments don't count. Sample estimates guarantee neither
whole-file quality nor final file size. The checkpoint stores every candidate
CRF, score, and size ratio, plus each sample's screening score and which
samples were kept, and each command writes a per-attempt process log.
An interrupted search starts over. A finished one resumes from its checkpoint.

## Fixed CRF

With a fixed CRF nothing is sampled or measured. There is no quality target,
no savings floor, and no "no fit" outcome, so the video is always encoded. The
editor checks the value against the encoder. `libsvtav1` takes 1 to 63,
`libx265` and `libx264` 0 to 51, QSV and VAAPI 1 to 51, and AMF 0 to 51. The
hardware AV1 encoders count to 255.

## Encoder arguments and crop

Extra encoder arguments are option and value pairs. The editor takes one pair
per line, such as `-svtav1-params tune=0:film-grain=8`, and stores the option
and its value as separate entries, as `ffmpeg_args` in TOML does. They apply to both the search and the final encode.
Only an allow-list is accepted, and everything else is rejected:

- The parameter bundles `-svtav1-params`, `-x265-params`, and `-x264-params`.
  Each takes `key=value` entries separated by `:`, and only keys whose value
  is a number, an enum, or a colour description are accepted: tuning such as
  `tune`, `film-grain`, `aq-mode`, `psy-rd`, `deblock`, `keyint`, `bframes`,
  and `ref`, and HDR signalling such as `mastering-display`, `content-light`,
  `master-display`, and `max-cll`. x265 and x264 also take `no-<key>=1`. Keys
  that read or write a file (`stats`, `csv`, `analysis-save`, `dump-yuv`,
  `fgs-table`, `cqmfile`, x265's `film-grain`) are refused, and so are
  quality, rate control, and speed (`crf`, `qp`, `rc`, `bitrate`, `pass`,
  `preset`, and the like), because Anvil sets those itself. A key or value
  may only contain letters, digits, and `. , + - _ ( )`, so a quote, a
  backslash, a space, or a `/` is refused; the error lists the keys the
  bundle accepts.
- The tuning options `-tune`, `-profile`, `-level`, `-g`, `-keyint_min`,
  `-bf`, `-refs`, `-sc_threshold`, `-aq-mode`, `-aq-strength`,
  `-rc-lookahead`, `-b_strategy`, `-look_ahead`, `-look_ahead_depth`,
  `-extbrc`, `-low_power`, `-async_depth`, `-adaptive_i`, `-adaptive_b`, and
  `-quality`. A stream specifier such as `-profile:v` is allowed.

A value may not start with `-` unless it is a negative number, as in `-g`
followed by `-1`. Nothing that names a file, a URL, a device, a filter, a
stream mapping, or timing gets through.

Cropping is opt-in per flow and happens in the encoder. A path that copies the
video crops nothing, and the editor warns about a crop node on such a path. A
detected crop that keeps less of the frame than the node allows is discarded,
and the file is encoded uncropped.

## HDR and Dolby Vision

HDR10 and HLG come through unchanged. For PQ and HLG sources, Anvil passes the
source's color range, matrix, transfer, and primaries to FFmpeg as explicit
options. FFmpeg carries HDR10 mastering display and content light level
metadata into the output. HDR10+ dynamic metadata is not carried, so those
sources play as HDR10. Validation records a finding when the output's color
tags differ from the source or the static metadata is gone.

The probe reads the Dolby Vision configuration record and the RPU on the first
decoded frames, so remuxes that dropped the record are still recognized. A
re-encode drops the RPU and keeps the base layer: profiles 7 and 8.1 become
HDR10, 8.4 becomes HLG, and 8.2 becomes SDR. Profiles 5 and 10.0 have no base
layer that shows correct colors without the RPU. For those, Anvil copies the
video stream whatever the flow says, and still applies the audio and subtitle
nodes. FFmpeg cannot stream-copy MP4 video tagged `dvh1` or `dvhe` into
Matroska, so those jobs fail and leave the source alone.
