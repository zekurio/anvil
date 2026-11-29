# Configuration

`anvil.toml` holds the process settings and nothing else. `[daemon]` has the
paths, the media roots, worker and thread counts, intervals, shutdown
behavior, and log level.
`[web]` has `enabled`, `listen`, `base_path`, `password_file`, `password`,
and `allow_unauthenticated`. Libraries, flows, and Arr connections live in the
SQLite store and are edited in the web UI.

The `[daemon]` keys from `worker_count` through `log_level` can also be
changed on the Settings page, which saves them in the store. A key written in
`anvil.toml` pins it: the page shows it read-only, and only the file changes
it. Leave a key out of the file to manage it in the UI, and clear it there to
go back to its default. `--shutdown-policy` and `--shutdown-timeout` pin their
keys the same way. `media_roots`, the paths, and all of `[web]` are file-only:
a signed-in browser can never widen its own confinement.

[`examples/anvil.toml`](../examples/anvil.toml) is a minimal starting point.
[`examples/anvil-reference.toml`](../examples/anvil-reference.toml) documents
every setting and its default. Without `store_path` the store goes to
`/var/lib/anvil/anvil.db` when the daemon runs as root, and otherwise to
`anvil/anvil.db` under `$XDG_STATE_HOME` or `~/.local/state`. A daemon with no
home directory needs `store_path` set. `temp_dir` and the control socket
default to `anvil` under the system temporary directory. The daemon warns
about a `store_path` under the temporary directory or inside `temp_dir`.

Check a config before you start anything:

```sh
anvild check-config --config /etc/anvil/anvil.toml
anvild check-config --config /etc/anvil/anvil.toml --show
anvild preflight --config /etc/anvil/anvil.toml --library movies --limit 20
```

`--show` prints the effective config with defaults filled in and secrets
redacted. `preflight` lists what a scan of the stored libraries would queue
and where each result would be published. It opens the store read-only, so
the daemon must have started once. Both commands are local and read-only.
Anything that touches live state is in `anvilctl` or the web UI.

Changes made in the web UI apply at once, except `staging_cleanup_age`, whose
sweep runs when the daemon starts. `SIGHUP` re-reads `anvil.toml`, merges the
values saved in the UI back in, and applies most daemon settings in place, and
it re-reads the password file.
Changing `store_path`, `temp_dir`, `control_socket`, `web.enabled`,
`web.listen`, or `web.base_path` needs a restart. A reload that changes one of them, or that
names a password file the daemon cannot read, is rejected as a whole and the
old settings stay in force.
