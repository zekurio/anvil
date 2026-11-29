# Web UI access and security

The web UI can replace and delete media files, so who can reach it matters.

By default the daemon listens on `127.0.0.1:8484` and asks for no sign-in.
Anyone with a shell on the machine can use it. To listen on another address,
set a password:

```toml
[web]
listen = "0.0.0.0:8484"
password_file = "/run/secrets/anvil-web"
```

There is one shared password and no user accounts. `password_file` is
preferred over a literal `password`, and its trailing newline is ignored. The
daemon refuses to start with a password file it cannot read or that is empty.
It never falls back to an open UI. The password is read and the address bound
before the store is opened, so a start that fails on either leaves the
database unmigrated. It also refuses to start on an address
other machines can reach without a password, unless you set
`allow_unauthenticated = true`. With that set, everyone who can reach the port
controls Anvil, and the daemon logs a warning at every start.

A sign-in sets a session cookie that is `HttpOnly` and `SameSite=Strict` and
lasts 30 days. Sessions live in memory, so a restart signs everyone out.
Changing the password does too. From the fifth failed sign-in in a row from
one address, each failure makes that address wait 2 seconds. Attempts made
during the wait are refused without looking at the password and do not
lengthen it.

The API refuses requests a browser marks as coming from another site, and
every request that changes something must send
`Content-Type: application/json`. A daemon without a password also checks the
`Host` header. It only answers when addressed by a loopback name, by its
listen host, or by the IP address the connection arrived on, which stops DNS
rebinding. So `http://nas.local:8484` does not work without a password. Use
the IP address, or set one.

Anvil does not speak TLS. Put a reverse proxy in front for HTTPS:

- Pass the browser's `Host` header through, or set `X-Forwarded-Host` to it.
  Otherwise Anvil sees every change as coming from another origin and refuses
  it.
- Set `X-Forwarded-Proto: https` so the session cookie is marked `Secure`.
- `X-Forwarded-For` is not read. The sign-in throttle counts the proxy as one
  client.
- If the proxy does the authentication and Anvil has no password, the proxy
  must send a loopback `Host` such as `127.0.0.1:8484` together with
  `X-Forwarded-Host`.
- To serve Anvil under a path beside other sites on one host, such as
  `https://admin.example.com/anvil/`, set `web.base_path = "/anvil"` and pass
  the path on unchanged: do not strip the prefix. The daemon then answers only
  under that path, redirects `/anvil` to `/anvil/`, and scopes the session
  cookie to it. In Caddy, that is `handle /anvil*` with a plain
  `reverse_proxy`, not `handle_path`.

Without `daemon.media_roots`, someone who is signed in can point a library at
any directory the service user can write, and Anvil will then replace files
there. The folder picker then lists directories and media file names anywhere
the service user can read. Set `media_roots` to confine both:

```toml
[daemon]
media_roots = ["/srv/media", "/srv/downloads"]
```

Library folders and move destinations must then resolve, symlinks included,
to a path inside one of the roots, and the folder picker shows nothing outside them. The
NixOS module fills `media_roots` from `mediaPaths`.

Arr API keys are entered in the UI and stored in the database. The API never
returns a key, and it cannot point a connection at a key file. The daemon
calls whatever base URL an Arr connection names. It follows no redirects and
reads at most 4 MiB of a response. Treat the password like write access to
your media.

The daemon sets the database and its `-wal` and `-shm` files to mode `0600`
on every start, and creates a missing store directory with mode `0700`. A
directory that already exists keeps its mode. The control socket must sit
outside the store's directory, and the daemon refuses a config that puts it
there. `anvilctl backup` writes its
snapshot with mode `0600` too.

The control socket is the other way in. The daemon creates it with mode
`0660`, and whoever may open it can run every `anvilctl` command.
