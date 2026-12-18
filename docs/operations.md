# Operational behavior

Flow node options, encoder limits, and CLI flags live in the product itself
(the flow editor, `Test on a file`, `anvilctl help`, and
`anvild check-config --show`). This guide covers only the runtime contracts and
external-tool interactions you cannot see by clicking through the UI.

## Publishing, staging, and conflict recovery

Anvil always writes its encode on the destination filesystem as
`<name>.mkv.job-<id>.anvil-part`: beside the source for `Replace file`, and
under `<destination>/.anvil-work` for `Move file` (the destination's package
folder is only created at publish time so importers cannot sweep a sibling job's
unpublished artifact). After validation, Anvil hardlinks the part file into its
final path (falling back to an atomic exclusive copy only if the filesystem
refuses hardlinks), so a destination never appears half-written.

Every publish is journaled before the filesystem changes: `prepared` ->
`published` -> `source_cleaned` -> `committed`, or `conflict` when the
destination already exists or a recorded artifact/source/backup/residue identity
changed mid-publish. `Replace file` keeps the original beside it as
`<file>.anvil.bak` until cleanup finishes. After a crash, the job's next attempt
resumes the journaled publish before doing anything else, and an in-flight
publish keeps retrying past `daemon.max_attempts` so it is never stranded.

A `conflict` journal stops automatic progress and waits for an operator.
`anvilctl show JOB` prints the full journal (artifact, destination, backup, and
cleanup paths). Unlike an in-flight publish, a `conflict` job can be canceled
(leaving its part file and any backup untouched for inspection), and its library
can be deleted (which removes the job's `.anvil-part` file and leaves any
destination or backup files on disk).

Validation is observational for quality findings (such as duration drift or
changed color tags), recording them on the job without failing it. A missing,
empty, non-regular, or unreadable artifact is a hard failure so a broken output
is never published.

`daemon.temp_dir` holds only scratch that is never published: CRF search
samples, per-attempt `ffmpeg` logs, staged UTF-8 copies of sidecar subtitle
files, and (when `control_socket` is unset) `anvild.sock`.

## Already-processed inputs

A scan queues every new or changed file, even at a path seen before. Right after
probing, the worker checks whether Anvil produced the input — first by matching
a content sample against the `published_outputs` ledger (which survives tag
rewrites, renames, moves, pruning, and library deletion), and then by checking
the `anvil.processed=true` tag on the video stream.

An already-processed input is never re-encoded; it is skipped unless:

- an operator explicitly requeues it (creating a forced job), or
- the path it takes through the flow reaches an `Embed subtitle files` node and
  there are new or changed subtitle files beside it, in which case Anvil remuxes
  the file to add or replace only those tracks (and standardizes titles only on
  the newly added subtitle tracks, if the flow standardizes track titles).

## Sidecar subtitle files and Bazarr

`Embed subtitle files` embeds `.srt`, `.ass`, `.ssa`, and `.vtt` files (WebVTT
is written as SubRip) sitting in the same directory as their video. A file
belongs to the video whose stem + `.` starts its name (longest stem wins).

Between the video stem and the extension, dot-separated parts (or `-`/`_`
compounds like `en-forced` or `pt-BR_sdh`) may contain in any order:

- one language: an ISO code (`en`, `eng`, `ger`, `fil`, `yue`), BCP 47 tag
  (`pt-BR`, `zh-Hans`, `es-419`), language name (`german`), `und`, or Bazarr's
  `pb`/`pob`, `zt`/`zht`, `zhs`, and `ea` (omitting a language embeds untagged),
- `forced` or `foreign`,
- `sdh`, `cc`, or `hi` (`hi` alone is Hindi; with another language it is HI),
- `default`.

Anvil never guesses. A sidecar file is left on disk (with the reason recorded on
the job) if its name has an unrecognized part, second language, or empty part;
if it duplicates another file's lowercased slot; if its language is not on the
node's list; if it is not valid UTF-8 or BOM-marked UTF-16 (decoded to UTF-8
before `ffmpeg` reads it; legacy 8-bit encodings and BOM-less UTF-16 are
refused); if `ffprobe` reads no subtitle packets with its extension's demuxer;
or if it is a symlink, non-regular file, or larger than 32 MiB. Image sidecars
(`.sup`, `.idx`/`.sub`) and `Subs/` subdirectories are ignored.

Embedded tracks carry `anvil.subtitle_file=<sha256>:<slot>`. A later job skips
the same slot and hash, and replaces the track if the file's hash changed.
`Keep subtitles` and `Remove all subtitles` do not drop tracks embedded from
sidecar files.

By default, embedded sidecar files are deleted after publication — only for
tracks validation verified in the output, and only while the file's content hash
still matches (changed, missing, or undeletable files are left without failing
the job). Files are kept when `Keep the files` is enabled on the node or when
`Move file` has `Keep source` enabled.

If you run **Bazarr** and let Anvil delete embedded sidecars, enable **Use
Embedded Subtitles** and disable **Ignore Embedded Subtitles** in Bazarr so it
does not keep re-downloading subtitles Anvil just embedded.

## Original language (`orig`) fail-safe

When a library has a Radarr or Sonarr connection, Anvil queries it for the
title's original language (`orig`). If the original language cannot be
determined (no Arr connection, lookup failure, or `Test on a file`, which never
calls an Arr), Anvil turns off language filtering **for whichever stream kind
depends on it** — audio and subtitles are guarded independently. A stream kind
depends on the original language when its keep list contains `orig`, or when
`Count untagged tracks as the original language` is enabled alongside a
non-empty language list. `Remove image subtitles` and `Remove all subtitles`
still run either way.

## HDR and Dolby Vision

HDR10 and HLG color tags (range, matrix, transfer, primaries) and HDR10 static
metadata (mastering display and content light level) pass through to the output.
HDR10+ dynamic metadata is not carried, so those sources play as HDR10.

The probe inspects the Dolby Vision configuration record and the first decoded
frames for an RPU. Re-encoding drops the RPU and keeps the base layer (profiles
7 and 8.1 become HDR10, 8.4 becomes HLG, 8.2 becomes SDR). Profiles 5 and 10.0
have no base layer that displays correct colors without the RPU, so Anvil always
stream-copies their video regardless of the flow (still applying audio and
subtitle nodes). `ffmpeg` cannot stream-copy MP4 `dvh1`/`dvhe` streams into
Matroska, so those jobs fail without modifying the source.

## Scanner exclusions

The scanner discovers `.mkv`, `.mp4`, `.m4v`, `.mov`, `.avi`, `.webm`, `.ts`,
and `.m2ts` files. Regardless of library rules, it never queues:

- files with more than one hard link (`nlink > 1`),
- files with `sample` in the filename or under a `sample*` directory,
- Anvil's own `.anvil` copies (`<stem>.anvil.<ext>`) and `.anvil-part` files.

Deny path rules placed above every allow rule prune directory walks: the scanner
does not descend into matching directories, ignores inotify events beneath them,
and excludes them from download package size and stability checks.
