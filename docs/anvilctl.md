# Operating with anvilctl

```
anvilctl status                                  daemon state, workers, queue counts
anvilctl version                                 client, daemon, and protocol versions
anvilctl libraries                               libraries with flow, state, and job counts
anvilctl flows                                   flows and where they are assigned
anvilctl jobs [SELECTORS]                        list jobs
anvilctl show JOB                                show one job
anvilctl cancel [JOB...] [SELECTORS]             cancel jobs
anvilctl retry [JOB...] [--failed [--library N]] requeue failed jobs
anvilctl prune [--library N] [--state S,...] [--apply]
anvilctl recover
anvilctl scan [LIBRARY]
anvilctl stats [LIBRARY]
anvilctl requeue --library NAME PATH
anvilctl staging cleanup [--older-than D] [--dry-run] [--legacy-parts]
anvilctl backup DESTINATION
anvilctl help [COMMAND]
```

`libraries` and `flows` only list. Creating and editing them happens in the
web UI. The Check column of `flows` reports validation issues, and a flow with
errors fails every job that runs it.

Name a job by its numeric id or its slug. `--json`, or `-j`, works globally and
per command. Exit status is `0` on success, `1` when the command failed, `2`
for a usage error, `3` when the daemon is unreachable or speaks a different
protocol version, and `4` when something was not found. `--socket` or
`ANVIL_CONTROL_SOCKET` overrides the default `/run/anvil/anvild.sock`.

Human output is styled with Lip Gloss. You get color on a terminal and plain
text when the output is redirected or `NO_COLOR=1` is set. Job listings group
by library, with a count and one entry per job. Each entry shows the job's
numeric id, state, update time, input filename, and last error if it has one.
Long filenames and errors wrap to the terminal width. `show JOB` prints full
paths and slugs, how the flow resolved, and the attempt history. `--json` is
the format for scripts. JSON fields and exit codes don't change with the human
presentation. Listings print times in the client's local timezone, while JSON
keeps the daemon's timestamps.

```sh
anvilctl jobs --state pending,failed --json
anvilctl jobs --absolute-path '/mnt/media/converted/Release/Episode.mkv'
anvilctl cancel --library usenet-tv --state pending,running
anvilctl retry --failed --library movies
anvilctl prune --library movies --state complete,failed,canceled --apply
anvilctl staging cleanup --older-than 24h --dry-run
anvilctl backup /srv/backups/anvil-$(date +%F).db
```

`cancel` needs a selector that narrows the set. It refuses a job whose publish
is already journaled, because only the daemon can finish that destination
safely. Job pruning and staging cleanup skip anything active or holding an
unresolved publish journal too, and list it under `protected_jobs`.

Anvil only cleans up legacy output artifacts when you ask.
`anvilctl staging cleanup --older-than 24h --legacy-parts --dry-run` lists old
unscoped `.mkv.anvil-part` files in the libraries' output folders. Run it
again without `--dry-run` to delete the eligible ones. It keeps current job
parts and anything a publish journal still holds.

The database is real state now. It holds your libraries, flows, and Arr
connections next to the job history. `anvilctl backup` writes a consistent
snapshot while the daemon runs. Schedule it.
