# Publishing

Anvil writes each encode on the destination filesystem as
`<name>.mkv.job-<id>.anvil-part`. After the validate step it links the file
into place under its final name. Publishing never copies across filesystems,
and the destination never appears half-written. Replace file puts the part
file next to its destination. Move file puts it under
`<destination>/.anvil-work` and creates the package directory only at publish
time. An importer that sweeps a package directory after taking one episode
can't delete a sibling job's unpublished artifact that way. When a crashed
attempt leaves a part file behind, Anvil removes it once the job retries or is
canceled. Media scanners and Arrs ignore the suffix in the meantime.

Every publish is recorded in a journal before the filesystem changes. The
stages are `prepared`, `published`, `source_cleaned`, and `committed`, or
`conflict` when the destination already exists. After a crash, the job's next
attempt finishes the journaled publish from where it stopped before it looks
at anything else. Replace file keeps the source beside it as
`<file>.anvil.bak` until the publish is committed.

The subtitle files a job embedded are part of that record. The journal lists
each one with the hash of what was embedded, and only the files validation
found as tracks in the result. They are deleted after the source is dealt
with, each only while it still has that content. A file that changed, is
gone, or cannot be deleted is left, and the attempt says so. None of that
fails the job.

Validation is observational for quality findings: it records things such as
duration drift or changed color tags on the job without failing it. A missing,
empty, or unreadable output file is still a hard failure so a broken artifact
never gets published. The CRF search is what decides whether an encode is good
enough.

`temp_dir` only holds scratch that never gets published, which means search
samples and process logs.
