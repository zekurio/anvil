# Anvil documentation

The [README](../README.md) introduces Anvil and has the quick start. These
guides go into the details.

Concepts:

- [Libraries](libraries.md): folders, scanning, download intake, and rules.
- [Flows](flows.md): how a flow is evaluated, and the node reference.
- [Queue and jobs](jobs.md): the pipeline, job states, retries, and the
  thread budget.

What Anvil does to a file:

- [Video](video.md): CRF search, fixed CRF, encoder arguments, crop, HDR, and
  Dolby Vision.
- [Audio and subtitles](audio-subtitles.md): track selection, audio codecs,
  and the `orig` language.
- [Publishing](publishing.md): part files, the publish journal, and
  validation.

Running it:

- [Configuration](configuration.md): `anvil.toml`, the Settings page,
  `check-config`, `preflight`, and reloads.
- [Web UI access and security](security.md): passwords, sessions, reverse
  proxies, `media_roots`, and file modes.
- [Deployment](deployment.md): the NixOS module, and running without Nix.
- [Operating with anvilctl](anvilctl.md): commands, selectors, exit codes,
  cleanup, and backups.
- [Upgrading from a TOML-configured Anvil](upgrading.md)

Working on Anvil:

- [Development](development.md): the dev shell, `make` targets, tests, and
  the flake outputs.
