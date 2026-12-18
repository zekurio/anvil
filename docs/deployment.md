# Deployment and security

## NixOS

The NixOS module is the supported way to deploy. Add Anvil to your flake inputs:

```nix
inputs.anvil.url = "github:zekurio/anvil";
```

Import and configure the module:

```nix
{
  imports = [ inputs.anvil.nixosModules.anvil ];

  services.anvil = {
    enable = true;
    package = inputs.anvil.packages.${pkgs.stdenv.hostPlatform.system}.anvild;
    group = "anvil";
    createGroup = true;

    controlClient = {
      install = true;
      package = inputs.anvil.packages.${pkgs.stdenv.hostPlatform.system}.anvilctl;
    };

    web = {
      listenAddress = "0.0.0.0";
      passwordFile = "/run/secrets/anvil-web";
      openFirewall = true;
    };

    mediaPaths = [
      "/srv/media"
      "/srv/downloads"
    ];

    settings.daemon.worker_count = 2;
  };

  users.users.alice.extraGroups = [ "anvil" ];
}
```

The module renders `/etc/anvil/anvil.toml`, keeps the store in
`/var/lib/anvil/anvil.db` and scratch in `/var/lib/anvil/tmp` (both `0700`),
puts the control socket in `/run/anvil` (`0660` inside a `0750` directory owned
by `services.anvil.group`), adds `render` and `video` to `SupplementaryGroups`,
and adds Jellyfin's `ffmpeg` to the service `PATH`. Membership in
`services.anvil.group` is what grants `anvilctl` access; installing `anvilctl`
grants nothing.

`services.anvil.mediaPaths` lists the directories the daemon may write. The unit
runs with `ProtectSystem=strict`, and the module cannot see folders you add in
the web UI, so list every library root and move destination (or a parent of
them). The module also renders the list as `daemon.media_roots` unless
`settings.daemon.media_roots` overrides it, confining the web UI and its folder
picker to those paths. Prefix a path with `-` to let it be missing when the
service starts. The service user (controlled by `services.anvil.user`, systemd's
default when unset) also needs ordinary filesystem write permission.

`services.anvil.web` exposes `enable`, `listenAddress`, `port`, `basePath`,
`passwordFile`, `allowUnauthenticated`, and `openFirewall` (defaults:
`127.0.0.1`, `8484`). The service user must be able to read `passwordFile`; keep
it out of `/tmp`, `/var/tmp` (hidden by `PrivateTmp=true`), and the Nix store.
A non-loopback address without a password (unless `allowUnauthenticated = true`)
and ports `1`–`1023` (the unit runs without `CAP_NET_BIND_SERVICE`) fail at
evaluation time. Use a reverse proxy to serve on port 80 or 443.

`services.anvil.renderDevice` sets `daemon.render_device` for VAAPI/QSV.
`services.anvil.settings` accepts the same snake_case keys as
[`examples/anvil-reference.toml`](../examples/anvil-reference.toml); keys under
`settings.web` override `services.anvil.web` one by one. See
[`nix/modules/anvil.nix`](../nix/modules/anvil.nix) for the full option list
(including `runtimePackages`, `controlClient.setEnvironment`, and
`service.extraReadWritePaths`).

## Without Nix

Build with `make all` (requires Go 1.26.4+, Node.js 22.12+, and pnpm 11+) and
install `bin/anvild` and `bin/anvilctl` together. They speak a private,
versioned protocol, and a mismatched client exits with status `3`. `make build`
needs only Go; without a built `web/dist` it serves the API and `anvilctl`
without the web UI.

The daemon needs `ffmpeg` and `ffprobe` on `PATH` with the video encoders your
flows use, the `libvmaf` or `xpsnr` filter, and `libopus` if you encode Opus
audio.

## Configuration and reloads

`anvil.toml` holds `[daemon]` and `[web]` only. Libraries, flows, and Arr
connections live in SQLite and are edited in the web UI.

The `[daemon]` keys from `worker_count` through `log_level` can be edited on the
Settings page (stored in SQLite). Setting a key in `anvil.toml` — or overriding
`--shutdown-policy` / `--shutdown-timeout` on `anvild` — pins it read-only in
the UI. `media_roots`, `render_device`, the paths, and all of `[web]` are
file-only so a signed-in browser can never widen its own confinement.

Without `store_path`, the database goes to `/var/lib/anvil/anvil.db` as root, or
`$XDG_STATE_HOME/anvil/anvil.db` (`~/.local/state/anvil/anvil.db` when unset or
relative). Set `store_path` explicitly when running without a home directory.
`temp_dir` defaults to `anvil` under the system temporary directory, and
`control_socket` defaults to `anvild.sock` inside `temp_dir`. Putting the store
under the temporary directory or inside `temp_dir` logs a warning.

Check a config locally before starting or reloading:

```sh
anvild check-config --config /etc/anvil/anvil.toml --show
anvild preflight --config /etc/anvil/anvil.toml --library movies --limit 20
```

`--show` prints effective values with secrets redacted. `preflight` (also
supports `--json`) opens the store read-only to preview what a scan would queue,
and in text mode probes host encoders with `ffmpeg`.

UI daemon changes apply immediately, except `staging_cleanup_age`'s startup
sweep. Sending `SIGHUP` re-reads `anvil.toml`, merges stored UI overrides back
in, re-reads `web.password_file`, and re-probes encoders if `render_device`
changed. Changing `store_path`, `temp_dir`, `control_socket`, `web.enabled`,
`web.listen`, or `web.base_path` requires a restart; a reload that changes one
of them or names an unreadable/empty password file is rejected as a whole and
leaves the running config untouched.

## Web UI access, reverse proxies, and security

The web UI can replace and delete media files. By default `anvild` listens on
`127.0.0.1:8484` with no sign-in. Listening on any non-loopback address requires
a password unless `allow_unauthenticated = true` (which logs a warning on every
start).

There is one shared password and no user accounts. Set either
`web.password_file` (recommended; trailing CR/LF stripped) or literal
`web.password` — setting both is a validation error. An unreadable or empty
password file fails startup and reload; the daemon never falls back to an open
UI. The password is read and the TCP address is bound before SQLite is opened,
so a failed start leaves the database unmigrated.

Sign-in sets an `HttpOnly`, `SameSite=Strict` session cookie lasting 30 days.
Sessions are in memory, so a restart or password change signs everyone out. From
the fifth consecutive failed login from one client (per IPv4 address or IPv6
`/64` prefix; `X-Forwarded-For` is ignored), each failure imposes a 2-second
wait; attempts during the wait are refused without checking the password or
extending the wait.

The API rejects cross-site browser requests and requires
`Content-Type: application/json` on mutating requests. Without a password,
`anvild` also enforces a `Host` check (loopback name, listen host, or arriving
interface IP) against DNS rebinding, so hostnames like `http://nas.local:8484`
require either an IP address or a password.

Anvil does not speak TLS. Behind a reverse proxy:

- Forward the browser's `Host` header, or set `X-Forwarded-Host` to it, so
  origin checks succeed.
- Set `X-Forwarded-Proto: https` so the session cookie is marked `Secure` and
  HTTPS origin checks match.
- If the proxy handles authentication and Anvil has no password, send a
  loopback `Host` (such as `127.0.0.1:8484`) alongside `X-Forwarded-Host`.
- To serve under a subpath (such as `https://admin.example.com/anvil/`), set
  `web.base_path = "/anvil"` and pass the path through unchanged — do not strip
  the prefix. In Caddy, use `handle /anvil*` with a plain `reverse_proxy`, not
  `handle_path`.

Without `daemon.media_roots`, a signed-in browser can browse and point libraries
or move destinations at any path the service user can access. Setting
`media_roots` confines both (symlinks resolved).

Arr API keys are stored in SQLite and never returned by the API; changing an Arr
connection's `base_url` to another origin or outside its current path prefix
clears the stored key. Arr requests follow no redirects and cap responses at
4 MiB for `/api/v3/parse` and 64 MiB for `/api/v3/movie` and `/api/v3/series`.

On every start, the store and its `-wal`, `-shm`, and `.lock` files are set to
`0600` and a missing store directory is created `0700` (an existing directory
keeps its mode). `control_socket` is created `0660` and must lie outside the
store's directory.

## Backups and CLI

The SQLite database holds your libraries, flows, Arr connections, UI daemon
settings, and job history. Back it up online while `anvild` runs:

```sh
anvilctl backup /srv/backups/anvil-$(date +%F).db
```

The snapshot is written with mode `0600`. Run `anvilctl help` or
`anvilctl help COMMAND` for the complete CLI reference.
