# Queue and jobs

Every queued file is a job. A job runs as one or more attempts, and an attempt
runs a fixed pipeline: `probe`, `flow`, `subtitle-cleanup`, `crop-detect`,
`audio-cleanup`, `stage`, `crf-search`, `encode`, `validate`, `publish`,
`cleanup`.

Job states are `pending`, `leased`, `running`, `validating`, `replacing`,
`complete`, `failed`, `retrying`, `skipped`, and `canceled`. The web UI groups
them as Queued, Running, Done, Failed, and Skipped. A failed attempt is retried
until the job has used `daemon.max_attempts` attempts, three by default. After
that the job stays failed until you retry it.

In Queue, **All** shows live progress above a table of the remaining jobs.
The page count and **Select all** apply to that table. Choose **Running** to
select active jobs. Searching or picking a library puts matching jobs in one
table, including running jobs when the status filter allows them.

**Queue actions** applies to every library, even when a filter is active.
Selecting rows replaces those actions with controls for the selection.
Selections persist across pages. A queued job may start after you select it,
and canceling a running job discards its progress.

A retry does not start from nothing. Anvil checkpoints the probe, the audio
track selection, the crop, and a finished CRF search, and reuses them when the
input file and what the flow does to it are unchanged. Moving nodes around or
relabeling them does not count as a change.

While a job encodes, its percent, speed, and time left follow the count of
video frames written wherever that is ahead of FFmpeg's output timestamp. The
timestamp alone stalls when a sparse subtitle track ends early in the file.

The job view shows how the flow resolved, which tracks were kept and why,
what happened to each subtitle file beside the video, the quality result, and
every attempt with the commands it ran. `anvilctl show
JOB` prints the same record, with the publish journal.

`daemon.worker_count` is the number of jobs that run at once.
`daemon.total_threads` is the encoder thread budget they share.
`daemon.max_threads_per_job = 0` splits the budget across worker slots, so jobs
that arrive later can still start. A positive value sets a fixed per-job cap.
A running job keeps its allocation until it ends. The scheduler wakes when
work arrives or a worker finishes, and its timer is only a fallback.
