# Upgrading from a TOML-configured Anvil

Older versions read libraries, profiles, and Arr connections from
`anvil.toml`. This version keeps them in the store.

Back up the database with the old binaries first. The new daemon migrates the
store on its first start, and older binaries cannot open it afterwards. A
store from before schema version 5 is refused. Upgrade `anvild` and `anvilctl`
together.

On that first start the daemon imports the `[libraries]`, `[profiles]`, and
`[arrs]` tables once:

- Every profile a library uses becomes a flow that resolves to the same
  settings. The built-in default profile, left unmodified, maps onto
  `Default AV1`. Per-codec `video.overrides` become Check video codec
  branches. Profiles no library uses are not imported.
- `ignore_regex` and `exclude` become deny rules at the top of the library's
  rule list. `include` becomes allow rules below them with a deny fallback.
- Libraries keep their names, so their job history stays attached. They are
  not paused, because they were already running. There are three
  exceptions. A library whose imported flow does not validate is imported
  paused, and so is one whose folders overlap another library's or
  `temp_dir`. Fix the flow or the folders, then resume it. A library of kind
  `download` is imported paused with Reprocess on and keeps its
  `stable_for`, `package_mode`, and `ignorable_globs`. Its flow replaces in
  place, so change the flow's output to Move file with the old `handoff_path`
  as its destination before you resume it. The handoff settings and a media
  library's `replacement_mode` are not imported. Relative paths are resolved
  to absolute ones.
- Arr connections keep their `api_key` or `api_key_file`. A connection that
  reads its key from a file keeps doing so until you enter a key in the UI.
- `validation.duration_tolerance_seconds` has no node, so flows use the
  default. Crop settings are dropped on paths that copy the video.

The import runs once, also when there was nothing to import. After it the
daemon ignores those tables and says so in its log at every start and reload.
`check-config` still validates them, so a table that used `ab_av1_args` or
`target_vmaf` has to be fixed or removed before the daemon starts.

Afterwards:

1. Run `anvilctl libraries` and `anvilctl flows`. A flow whose Check column is
   not `ok` fails its jobs until you fix it in the editor. The daemon log names
   the problem.
2. Open each library's Rules tab and each imported flow, and run Test on a
   file against a file you know.
3. Remove the three tables from `anvil.toml`, or from
   `services.anvil.settings`.
4. On NixOS, list your library folders and move destinations in
   `services.anvil.mediaPaths`. The module still grants write access to the
   paths of legacy `settings.libraries` entries, but not to anything you add
   in the web UI. Those legacy paths are not part of `media_roots`, so an
   imported library outside `mediaPaths` keeps working and can be edited
   where it is, but cannot be moved to another folder outside the roots.
