# Anvil

Anvil is a self-hosted Linux daemon that re-encodes media libraries with
FFmpeg. You add folders as libraries, draw a flow that says what happens to
each file, and Anvil works through the queue. The flow it ships with encodes
video to AV1 at a quality target. HEVC and H.264 are available too, and a flow
can copy the video and only clean up audio, subtitles, and metadata. The flow
also says where the result goes: it replaces the source in place, or it moves
to another folder, such as the one your importer watches, and deletes or keeps
the source. Both go through a journaled publish, so a crash never leaves a
half-written file under a real name.

Anvil is a smaller alternative to Tdarr and FileFlows, and it is small on
purpose. It is one daemon binary plus `ffmpeg` and `ffprobe`. Flows are built
from a fixed set of built-in nodes. There are no plugins, no script nodes, and
no worker nodes on other machines.

Linux is a hard requirement. Anvil watches the filesystem with inotify, holds a
`flock` so a second daemon can't open the same store, takes operator commands
over a Unix socket, and cancels work by killing whole process groups.

There are two binaries. `anvild` is the service. It runs the queue and serves
the web UI, where you manage libraries, flows, and Arr connections. `anvilctl`
is the terminal client, the way `systemctl` is for systemd. It never opens the
database or runs a media tool. It asks the running daemon instead, because a
second writer on a live store is how half-published files happen.

Anvil is early and changes often. Expect sharp edges.

## Quick start

You need `ffmpeg` and `ffprobe` on `PATH`, built with your video encoder and
with the `libvmaf` or `xpsnr` filter. The default flow uses `libsvtav1` and
`libvmaf`. Building takes Go 1.26.4 or newer, Node.js 22.12 or newer, and
pnpm 11 or newer.

```sh
git clone https://github.com/zekurio/anvil
cd anvil
make all
```

`make all` builds the web UI and then `bin/anvild` and `bin/anvilctl`. Give the
daemon a working directory and a config that points into it:

```sh
mkdir -p ~/anvil/tmp
cat > ~/anvil/anvil.toml <<EOF
[daemon]
temp_dir = "$HOME/anvil/tmp"
control_socket = "$HOME/anvil/anvild.sock"

[web]
listen = "127.0.0.1:8484"
EOF

bin/anvild check-config --config ~/anvil/anvil.toml
bin/anvild --config ~/anvil/anvil.toml
```

The store, which holds your libraries and flows, goes to
`~/.local/state/anvil/anvil.db` (`$XDG_STATE_HOME` if set).

With Nix you can skip the build. The packaged daemon carries the web UI and
Jellyfin's ffmpeg:

```sh
nix run github:zekurio/anvil#anvild -- --config ~/anvil/anvil.toml
```

Open <http://127.0.0.1:8484>. Then:

1. Choose Add library in the sidebar. Give it a name, a folder, and the
   `Default AV1` flow. Leave "Start processing right away" off. The library
   is created paused, and its first scan queues the files without touching
   them.
2. Open Flows. `Default AV1` searches for an AV1 encode at VMAF 95, crops
   black bars, keeps every audio and subtitle track, and strips track titles.
   To change it, use Duplicate, edit the copy, and assign the copy to the
   library.
3. In the flow editor, choose Test on a file and pick a file from the
   library. Anvil probes it and shows the path it takes through the flow, each
   decision, the plan, and the ffmpeg command. Nothing is encoded or written.
4. On the library page, choose Resume. The Queue page shows each
   running job with its step, percent, fps, speed, and time left.

`anvilctl` talks to the same daemon:

```sh
export ANVIL_CONTROL_SOCKET=~/anvil/anvild.sock
bin/anvilctl status
bin/anvilctl libraries
bin/anvilctl jobs
```

## Documentation

Flow nodes, encoder ranges, and CLI flags are documented in the product itself:

- Run `anvilctl help` (and `anvilctl help COMMAND`) for the CLI reference.
- Run `anvild check-config --show` for effective process settings, or see
  [`examples/anvil.toml`](examples/anvil.toml) and
  [`examples/anvil-reference.toml`](examples/anvil-reference.toml).
- Use the flow editor and **Test on a file** to inspect node options, defaults,
  encoder limits, and the generated `ffmpeg` command.
- See [`nix/modules/anvil.nix`](nix/modules/anvil.nix) for the full NixOS module
  option reference.

Operational guides in `docs/`:

- [Deployment and security](docs/deployment.md): NixOS module, building without
  Nix, `anvil.toml` and `SIGHUP` reloads, passwords, reverse proxies,
  `media_roots`, file modes, and backups.
- [Operational behavior](docs/operations.md): journaled publish and conflict
  recovery, already-processed detection, sidecar subtitles and Bazarr, `orig`
  fallback, HDR/Dolby Vision, and scanner exclusions.

## Contributing

Found a bug or have an idea?
[Open an issue](https://github.com/zekurio/anvil/issues/new).
[`Makefile`](Makefile) lists the build and check targets (`nix develop` or
`direnv allow` provides the toolchain), [`web/README.md`](web/README.md) covers
the frontend, and [`AGENTS.md`](AGENTS.md) covers architecture and code
conventions.

## License

[MIT](LICENSE)
