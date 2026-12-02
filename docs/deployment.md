# Deployment

## NixOS

The NixOS module is the supported way to deploy. Add Anvil to your flake
inputs:

```nix
inputs.anvil.url = "github:zekurio/anvil";
```

Then import and configure the module:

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
`/var/lib/anvil/anvil.db` and scratch in `/var/lib/anvil/tmp`, puts the
control socket in `/run/anvil`, and adds Jellyfin's ffmpeg to the service
`PATH`. `/var/lib/anvil` and its `tmp` are `0700`. The socket is `0660`
inside a `0750` directory owned by `services.anvil.group`. Membership in that group is what grants `anvilctl`
access. Installing `anvilctl` grants nothing.

`services.anvil.web` has `enable`, `listenAddress`, `port`, `basePath`,
`passwordFile`, `allowUnauthenticated`, and `openFirewall`. The defaults are `127.0.0.1` and
`8484`. The service user must be able to read the password file. Keep it out
of `/tmp`, `/var/tmp`, and the Nix store. A non-loopback address without a
password fails at evaluation time, the same way the daemon would refuse it.
So does a port below 1024, which the unit cannot bind because it runs without
`CAP_NET_BIND_SERVICE`. Use a reverse proxy to serve the UI on port 80 or 443.

`services.anvil.mediaPaths` lists the directories the daemon may write. The
unit runs with `ProtectSystem=strict`, and the module cannot see what you add
in the web UI. List every library folder and every folder a flow moves
results to, or a parent of them. The module also renders the list as
`daemon.media_roots`, so the web UI refuses a library folder or move
destination outside these paths and the folder picker shows nothing else. Setting `settings.daemon.media_roots`
yourself replaces that list. With it set to `[]` a library outside
`mediaPaths` can be added and scanned, but its jobs fail with a read-only
file system error as soon as Anvil writes the encode. Each path must exist
when the service starts unless you prefix it with `-`. The service user also
needs ordinary write permission.

`services.anvil.settings` takes the same snake_case keys as the reference
TOML. Keys under `settings.web` override the `web` options one by one.

## Without Nix

Build with `make all`, which needs Go, Node.js, and pnpm, and install
`bin/anvild` and `bin/anvilctl` together. They share a private, versioned
protocol, and a client that speaks another protocol version is refused with
exit status 3. `make build` alone needs no Node.js. That daemon serves the
API and `anvilctl` but no web UI.

The service needs `ffmpeg` and `ffprobe` on its `PATH`, built with the video
encoders your flows use and with the `libvmaf` or `xpsnr` filter. Opus audio
needs `libopus`. Run it as a user that can write the library folders:

```sh
anvild --config /etc/anvil/anvil.toml
```
