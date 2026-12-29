# Security policy

A backup holds all the data of a machine, and virtkeep runs as root on the host of all of them, so reports about it are
welcome and come first.

## Reporting a vulnerability

Report it in private with [Report a vulnerability](https://github.com/inode64/virtkeep/security/advisories/new), in the
Security tab of the repository, and not in a public issue. Include the version (`virtkeep version`), the versions of
libvirt, QEMU and Restic that `virtkeep doctor` shows, the part of the configuration that matters without its
credentials, and the steps to reproduce it. A backup, a log and the XML of a machine can hold data and names of others:
take them out before you send anything.

You will get an answer there, and the credit in the advisory if you want it.

## Supported versions

Fixes go into the latest release, and into the `main` branch until there is one. There are no maintenance branches.

## What protects the backups

- Restic encrypts the whole repository: the disks, the definition of each machine, its UEFI NVRAM and its TPM state.
  Whoever has the repository and its password can read every machine in it, so use one repository for each host. Nobody
  can read it if the password is lost.
- The password comes from `password_file` or `password_command`, and never travels in the arguments of a program. Make
  that file readable by root only, as the quick start does: virtkeep does not check its permissions.
- virtkeep refuses its configuration if other users can read it or its group can write it, because the file can hold
  credentials and chooses commands that run as root.
- During a backup, `/var/lib/virtkeep` has parts of the disks without encryption, in directories that only root and the
  user and group of QEMU can enter. If libvirt runs every machine as the same user, as it does by default, that does not
  keep them apart from each other. A restored machine is not encrypted either, and only its owner can read its files.
- The files of a backup are opened read-only. `guestmount` reads them inside a small virtual machine, because the file
  system of a guest can be made to attack the kernel of the host.
- Root on the host can delete its backups. A repository that only accepts new data, which another machine maintains,
  prevents it: see [`RESTIC_DESIGN.md`](RESTIC_DESIGN.md#7-solo-añadir), in Spanish.
- The MCP server opens no port and only answers queries, unless it is started with `-allow-write`.

## What counts

- A user without privileges who can read a backup, the password or the data of a running one, or make virtkeep run a
  command.
- A guest that makes virtkeep, through its disks or its QEMU agent, run a command, write outside of the chosen
  directory or mix its data with those of another machine.
- An altered repository that makes a restore write outside of its destination.
- A password, a key or an address with credentials that ends up in a log, an error, a notification or an MCP answer.
