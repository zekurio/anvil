# Libraries

A library is a folder Anvil scans, with one flow assigned to it. Its name is 1
to 64 characters of `a-z`, `0-9`, `-`, and `_`. The name cannot change later.

Where a result goes is the flow's choice, not the library's: its output node
replaces the source or moves the result to another folder (see
[Flows](flows.md)). A library of films or series usually has a flow that
replaces. A download folder has one that moves each result to the folder your
importer watches.

Anvil queues a file once. When a later scan finds the file changed, or a new
file at a path the library already handled, it records the file as processed
and leaves it alone, since a replace in place is itself such a change. Turn on
Reprocess for a folder a downloader writes into, where a new download can
arrive under an earlier one's name, and Anvil queues those files again. A
library that reprocesses skips every file that carries Anvil's processed tag,
so it never loops on its own output.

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
