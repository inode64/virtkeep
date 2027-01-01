# Changelog

All notable changes to virtkeep are documented in this file. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/).

## [Unreleased]

## [1.0.0] - 2027-01-01

This first release covers the full recovery cycle for QEMU/KVM machines on a libvirt host. You can take a live
backup, keep an independent copy in a second repository and test a restore without starting a second VM.

### Added

- `virtkeep backup` backs up running QEMU/KVM machines of libvirt in a Restic repository, local or remote. After the
  first backup it reads only changed regions on eligible qcow2 disks. Each snapshot can be restored independently.
- `virtkeep mount` and `browse` show the files of any backup in a directory, read-only, and `restore` writes disks or
  whole machines, with their definition, UEFI NVRAM and TPM state.
- `virtkeep consolidate` deletes the backups that the retention does not keep, `replicate` copies them to other
  repositories, and `verify` checks them and can try a restore.
- `virtkeep status` finds the late backups, and Healthchecks, email, Slack, Telegram or a webhook receive the failures.
- `virtkeep mcp` answers the queries of an AI assistant. It changes nothing unless it is started with `-allow-write`.
- A package for Debian, and an archive for other distributions, on x86-64. The systemd timers are not enabled.
- Rotating drives keep independent incremental histories. Each drive has its own Restic repository and checkpoints.
- `virtkeep doctor` checks the configuration, machine selection, working directory and access to the repositories.
- `virtkeep inspect` reports the consistency of a backup, the disks it contains and anything left out of the capture.
- Added automatic local VM discovery via `discover` (`state`, `include`/`exclude` globs and libvirt tags from
  `<title>`, `<description>` or `<metadata>`), while preserving per-VM overrides in `machines`.
- Added local pre/post-backup hooks (`hooks.pre` and `hooks.post` under `backup` or per machine), invoked directly
  without a shell, with `RESTIC_*` variables stripped and `post` guaranteed to run after `pre` succeeds.
- Added `virtkeep restore -meta-only` (and MCP `meta_only: true`) to restore only the domain XML, manifest,
  UEFI NVRAM and TPM state without downloading or writing disk images.
- Added `-secondary` to `virtkeep replicate` (and `secondary` to MCP `replicate`) to replicate to a single
  configured secondary repository.
- Added `-parallel` to `virtkeep replicate` and `virtkeep verify` (and `-all-secondaries` to `verify`, plus
  matching MCP options) to process multiple secondary repositories concurrently with deterministic output.
- Added standalone `virtkeep prune` command (with `-secondary`, `healthchecks.prune` and MCP `prune` action)
  to reclaim repository space separately after `consolidate -prune=false`.
- Added space estimation to `backup -dry-run` (disk capacity, whole-read bytes and working directory free space
  vs. `scratch_reserve`) and added `restore -dry-run` (and MCP `dry_run: true`) to estimate virtual, data and
  peak restore sizes against destination free space without writing files.

### Fixed

- `doctor`, the backup log and `inspect` identify a directory shared through a virtiofs socket by its mount tag
  when the host path is unavailable. The shared directory requires a separate backup.
- A null `machines` value or list entry now stops the command before repository access. To select all machines
  for maintenance, omit the key or use `machines: []`.
- `-socket`, `-tpm-directory` and `-directory` now require absolute paths even when overriding a configuration file.
- HTTP notification failures now use local descriptions to keep private URLs out of error messages.
- A null retention count or salvage window now stops the command before repository access. Omit the rule or
  set an explicit zero to disable it.
- `virtkeep mount` now reports why it failed even when the output of Restic is not valid UTF-8.
- `virtkeep verify` now fails for a backup with a wrong number of files or another identity, as `restore` does.
- A REST repository address without a host is now rejected before Restic runs, because Restic would show its password.
- A backup and a restore now warn about the boot files and the TPM secret that only the original host has.
- `powered_off: start` no longer starts a machine with `nvme` disks, or one that another run is backing up.
- An empty directory, `-name` or `-read` is now a usage error instead of the current directory or the default.
- `mounts` and `unmount` still work when another session is stopped, and warn about it.
- The free space of the working directory is now right on file systems whose block and fragment sizes differ.
- `restore` to qcow2 now fails at once when `qemu-img` is missing.
- An assistant now receives the reason of a failed backup, and a failed mount leaves no empty directory.
- A backup whose machine name is not valid text no longer prevents JSON output. It is listed by its UUID.
- `verify -all` now fails when it is interrupted between two backups, instead of reporting success for the rest.
- An empty `libvirt.socket`, `libvirt.tpm_directory` or `backup.directory` in the file now means the default path, and an
  error in the options. The TPM of a restored machine could end in the current directory.
- A `local:` repository without a path is now an error. Restic would use the current directory.
- An assistant that restores a machine now receives the warnings about the parts that the backup does not have, such as
  the boot files, and about a TPM that `virsh define` does not install.
- `mount` and `browse` with `-allow-incomplete` now give an I/O error for a region that is not a regular file. In a
  repository that somebody changed, a link could show other data of the backup instead.
- `restore -define` now says where the restored files are when it cannot connect to libvirt, and warns that a later
  `virsh define` does not install the TPM when the machine could not be defined.
- `backup` now backs up the machines in the order of the configuration or of the command line, and the time of each one
  (`elapsed`) starts with its turn. The order was random.
- A backup that takes more than a minute now says how much it has read and how long is left. At the end, the log shows the
  bytes that changed, the ones that were read and the ones that were stored.
- `verify` and `consolidate` now warn that they wait when another program is using the repository, such as a backup or a
  mount. They could seem to do nothing for up to half an hour.
- MCP now rejects empty selectors, backup policies, time limits, restore names and verification samples.
  Previously an empty `snapshot` could make `verify` check the default selection. Omit unused options.
  Explicit `parallel` and `parallel_full` values must be positive.
- A null `secondaries` value now stops the command before repository access. Commenting out every
  destination could allow consolidation to delete pending backups. With no secondaries, omit the key
  or use `secondaries: {}`.
- A null `restic` section or a blank `restic.repository` now stops the command before Restic starts.
  Previously, maintenance could act on a different repository inherited from the environment.
  To use `RESTIC_REPOSITORY` or `RESTIC_REPOSITORY_FILE`, omit the `repository` key.
- MCP `restore` now rejects an empty or null `disks` list, which previously restored the whole machine.
  Omit `disks` to restore the whole machine. Both the CLI and MCP now reject an empty image format.
- MCP rejects `null` in `secondary` and `machines`. Previously, a confirmed consolidation could delete
  snapshots in the primary repository or apply retention to all machines. Omit unused selectors.
- `status` and MCP `get_status` now reject two configured names for the same local UUID. Previously,
  one backup could make both entries look current. After a rename, keep only the current name in `machines`.
- Conflicting snapshot tags no longer let their order decide whether a backup can be deleted or used
  as an incremental parent. Use `virtkeep snapshots -json -only-errors` to find points with conflicting
  file counts or ambiguous VM or run IDs.
- Incremental parent selection now always verifies that the snapshot manifest matches the VM UUID,
  run ID and checkpoint name, even without repository rotation.
- Null policy or limit keys under `backup` and `machines` are now rejected when loading the YAML
  configuration, instead of silently clearing defaults or overrides.
- Empty values in `-disk`, `-mount`, MCP `disks` and `file_systems`, as well as `"file_systems": null`,
  are now rejected before opening the repository.
- Email notifier validation now rejects SMTP ports outside 1–65535.
