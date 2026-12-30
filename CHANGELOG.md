# Changelog

All notable changes to virtkeep are documented in this file. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/).

## [Unreleased]

This will be the first published version. Until now virtkeep was built from its source. It is not ready for production.

- `virtkeep backup` backs up running QEMU/KVM machines of libvirt in a Restic repository, local or remote. After the
  first backup it reads only the blocks that changed, and every backup is complete.
- `virtkeep mount` and `browse` show the files of any backup in a directory, read-only, and `restore` writes disks or
  whole machines, with their definition, UEFI NVRAM and TPM state.
- `virtkeep consolidate` deletes the backups that the retention does not keep, `replicate` copies them to other
  repositories, and `verify` checks them and can try a restore.
- `virtkeep status` finds the late backups, and Healthchecks, email, Slack, Telegram or a webhook receive the failures.
- `virtkeep mcp` answers the queries of an AI assistant. It changes nothing unless it is started with `-allow-write`.
- A package for Debian, and an archive for other distributions, on x86-64. The systemd timers are not enabled.
- A null `machines` value or list entry now stops the command before repository access. To select all machines
  for maintenance, omit the key or use `machines: []`.
- `-socket`, `-tpm-directory` and `-directory` now require absolute paths even when overriding a configuration file.
- HTTP notification failures now use local descriptions to keep private URLs out of error messages.
- A null retention count or salvage window now stops the command before repository access. Omit the rule or
  set an explicit zero to disable it.
- `virtkeep mount` now reports why it failed even when the output of Restic is not valid UTF-8.
