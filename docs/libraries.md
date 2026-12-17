# Libraries

A library is a folder Anvil scans, with one flow assigned to it. Its name can
be any text up to 80 characters (no control characters, unique ignoring case)
and can be changed later in the library's settings. Renaming a library updates
its jobs, scan history, and any `Check library` nodes in flows that refer to it.

Where a result goes is the flow's choice, not the library's: its output node
replaces the source or moves the result to another folder (see
[Flows](flows.md)). A library of films or series usually has a flow that
replaces. A download folder has one that moves each result to the folder your
importer watches.

The Files tab compares output sizes with the original inputs. The coloured
part of each bar shows the difference, with a minus sign for smaller outputs
and a plus sign for larger ones. The library percentage uses the combined
input size of completed jobs with both sizes recorded. These totals follow
job history, even after files leave the folder. If a flow keeps the source,
smaller outputs can still increase disk usage.

Anvil queues every new or changed file, also one at a path the library has
seen before, such as a download that replaced an earlier one under the same
name. A file Anvil wrote itself is never processed twice. Its own replace in
place does not count as a change, and a job whose input Anvil produced is
skipped as already processed, wherever the file turns up: renamed by Radarr or
Sonarr, imported into another library, or written back into the download
folder by a flow that replaces. Anvil recognizes such a file by the content
sample it recorded when it published the file, which still holds after a tool
rewrote the tags, and by the `anvil.processed` tag on its video stream, which
covers files published before the sample was recorded. The skipped job names
the job that published the file when Anvil knows it.

When the library's flow has an Embed subtitle files node, a subtitle file
that is new or changed beside a video queues that video as well, also one
Anvil processed long ago. See
[Subtitle files](audio-subtitles.md#subtitle-files). The rules judge the
video, not the subtitle file: a video they deny is not queued for one.

The intake settings matter for download folders: whether each top-level folder
is one package or every file stands alone (the default), the quiet period that
marks a file as complete when Anvil saw no completion event, and the residue
globs, such as `*.nfo`, that never hold a package back.

Library folders must not contain each other, and a move destination must sit
outside every library folder. Anvil refuses a library or a flow that breaks
this, because a file under two libraries would be queued twice and a library
around a move destination would scan what Anvil publishes. Neither may overlap
`daemon.temp_dir`, where Anvil keeps its own working files. When
`daemon.media_roots` is set, library folders and move destinations must also
lie inside one of those roots.

The scanner picks up `.mkv`, `.mp4`, `.m4v`, `.mov`, `.avi`, `.webm`, `.ts`,
and `.m2ts` files. It does not queue files with more than one hard link, files
with `sample` in the name or under a `sample*` directory, or its own
`.anvil.` copies and part files. A full scan runs every
`daemon.scan_interval`, and inotify events queue new files in between.

A paused library is still scanned and still queues files, but no new job
starts. Jobs that are already running finish. Libraries added in the web UI
start paused unless you say otherwise.

A disabled library turns off watching, scheduled and manual scans, queueing,
requeueing, and job leasing altogether, while keeping the library's files,
settings, and job history intact. Re-enabling a disabled library restores its
filesystem watches and schedules a fresh scan.

Each library also has a priority, an optional cap on simultaneous jobs, an
optional scan interval of its own, and an optional Arr connection. Anvil asks
that Radarr or Sonarr instance for a title's original language, which is what
the `orig` language token in a flow refers to. A new priority also applies to
the jobs the library already has in the queue.

Deleting a library removes it, its rules, and its job history from the store.
No media file is touched. Jobs that only wait in the queue are deleted with
it. Anvil refuses while a worker holds one of the library's jobs, or while a
publish that was interrupted part-way still has to be finished by the job's
next run. A publish that stopped in `conflict` does not block the delete.
Anvil then removes the job's own part file and leaves everything else the
conflict put on disk where it is.

## Rules

Rules decide at scan time which files of a library are queued. They run top to
bottom, the first rule that matches a file decides, and the library's fallback
decides when none matches.

| Field | Operator | Value |
| --- | --- | --- |
| `path` | `matches` | Doublestar glob on the path relative to the library, such as `**/Extras/**`. A glob without `/` also matches the file name alone, so `*.mkv` matches at any depth. |
| `path` | `regex` | Go regular expression on the same relative path. |
| `extension` | `is`, `is_not` | Comma-separated list without dots: `mkv, mp4`. |
| `size` | `gt`, `lt` | A number with a unit: `200 MB`, `1.5 GB`, `750 MiB`. `KB` to `TB` are powers of 1000, `KiB` to `TiB` powers of 1024. |

A deny rule on a path also covers everything inside a directory it matches.
Deny path rules that stand above every allow rule prune. The scanner does not
descend into what they match, ignores filesystem events below it, and leaves
it out of a download's size and stability checks. Every other denied file is
seen, counted as skipped, and not queued.
