# Development

Deployment needs Linux because the scanner depends on inotify. Everyday work
runs on macOS as well: building, linting, `gopls`, the web UI, and running
`anvilctl`. With [Nix](https://nixos.org/) and [direnv](https://direnv.net/),
the dev shell brings Go, `golangci-lint`, `gopls`, Node.js, ffmpeg, and
SQLite:

```sh
direnv allow
make all
```

Without direnv, `nix develop` enters the same shell. Without
Nix, install Go 1.26.4 or newer, Node.js 22.12 or newer, `ffmpeg`, and
`ffprobe`, and use the same `make` targets. `make lint` runs `golangci-lint`
inside `nix develop`.

For VAAPI tests in the dev shell, use a Mesa driver built against the shell's
glibc. Set `LIBVA_DRIVERS_PATH` to the directory containing the pinned
nixpkgs Mesa driver, for example `<mesa>/lib/dri`.

```sh
make all        # web UI, then bin/anvild and bin/anvilctl
make build      # the two binaries, without Node.js and without the UI
make web        # the web UI into web/dist
make web-check  # typecheck and build the web UI
make fmt        # go fmt ./...
make lint       # golangci-lint run ./...
make clean      # remove bin and the built UI
go test ./...
```

`ANVIL_MEDIA_TEST=1 go test ./pkg/ffmpeg ./pkg/search` also runs the tests
that encode synthetic media with real FFmpeg.

Two targets serve the UI with hot reload on <http://localhost:5173>:

```sh
make web-mock   # against an in-memory fake API, no daemon needed
make web-dev    # against a running daemon
```

`web-dev` proxies `/api` to `http://127.0.0.1:8484`. Set `ANVIL_API` to point
at another daemon. The proxy sends the browser's host on as
`X-Forwarded-Host`, so sign-in and changes work through it. Use `web-mock` to
work on the UI without a daemon.
[`web/README.md`](../web/README.md) covers the frontend layout and conventions.

The flake exposes `packages.default` with both binaries, `packages.anvild`
wrapped with its media tools, `packages.anvilctl` standalone and deliberately
unwrapped, `packages.web` with the built UI, `apps.*`, and
`nixosModules.anvil`. Bump `vendorHash` in `flake.nix` when Go dependencies
change. JavaScript dependencies need no hash, because the build reads
`web/package-lock.json`.

Before opening a pull request, run `make fmt`, `make lint`, and
`go test ./...`, plus `make web-check` when you touched `web/`.
[`AGENTS.md`](../AGENTS.md) covers branch, commit, and code conventions.
