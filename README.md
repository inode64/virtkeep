# virtkeep

**Back up only what changed in a virtual machine, and get one file back without restoring the whole disk.**

[English](README.md) | [Español](README.es.md)

virtkeep backs up running QEMU/KVM machines on a libvirt host. After the first full backup, it reads only the regions
that changed on [eligible qcow2 disks](#limits). Each [Restic](https://restic.net) snapshot is complete. You can
restore any one of them or open it as a directory and copy a file from it. virtkeep is a single binary that runs
Restic, with no server or database to set up.

**Four running VMs, 660 GiB of virtual disks.** The first backup took 50 min 47 s. The next one took 40 s after
16–52 minutes of changes per VM. See [use cases](#use-cases) and [performance](#performance).

![A terminal session: the first backup of the machine web reads 334 files in 11 seconds, the second one reads 6 in 2.7
seconds, and a file deleted in the machine is copied back from the backup, mounted as a directory](assets/demo.svg)

In this session on Debian 13, `web` has 1.1 GB of data. Its first backup reads everything. Then one line is added to a
file, and the second backup reads only 6 of the 334 files, of 4 MiB at most, into which virtkeep divides the machine.
When that file is deleted by mistake, the last backup is mounted as a directory and gives it back, while `web` keeps
running. The times were measured with the repository on the same disk and `web` emulated without KVM, inside a virtual
machine with two processors. The session hides the log, which goes to the standard error.

## Quick start

On a Debian 13 libvirt host, [install virtkeep](#installation) and its [dependencies](#dependencies) first.
For a new local repository, replace `web` with a running machine from `virsh list`.

```sh
sudo install -d -m 700 /etc/virtkeep
sudo sh -c 'umask 077; set -C; openssl rand -base64 32 > /etc/virtkeep/password'
sudo sh -c 'umask 077; set -C; cat > /etc/virtkeep/virtkeep.yaml' <<'END'
restic:
  repository: /srv/virtkeep
  password_file: /etc/virtkeep/password
libvirt:
  socket: /run/libvirt/libvirt-sock
machines:
  - name: web
END
sudo restic init --repo /srv/virtkeep --password-file /etc/virtkeep/password
sudo virtkeep doctor
sudo virtkeep backup
```

Keep a copy of `/etc/virtkeep/password` somewhere else: without it nobody can read the backups. Run
`sudo virtkeep backup` again and it will only read what changed, if the disk is a qcow2 image: the others are
[read whole every time](#limits). To take a file out of the last backup:

```sh
sudo apt install guestmount
sudo mkdir -p /mnt/web
sudo virtkeep mount web /mnt/web
sudo cp /mnt/web/etc/hostname /tmp/
sudo virtkeep unmount /mnt/web
```

`guestmount` brings about a hundred packages. Without it, `mount -raw` shows the disks as image files.

`sudo systemctl enable --now virtkeep-backup.timer` makes a backup every day. A repository on the same host is lost with
it, so read [Configuration](#configuration) to send the backups to another one, and to choose how long they are kept.

The [changelog](CHANGELOG.md) tells what each version changes, and [SECURITY.md](SECURITY.md) what protects the backups
and how to report a vulnerability in private.

## Use cases

- **Back up several machines overnight.** With `web` and `database` configured, run `virtkeep backup -dry-run` to see
  which machines need a full backup and why. Run `virtkeep backup`, then check `virtkeep status` for late backups.
- **Recover a file deleted today.** With `guestmount` installed and an empty directory at `/mnt/web`, run
  `virtkeep browse -at yesterday web /mnt/web`. Copy the file from another terminal, then press Ctrl+C in the first.
- **Keep a second copy off site.** Back up locally first. Once you have initialized and configured a secondary
  repository named `offsite`, run `virtkeep replicate -secondary offsite` and `virtkeep verify -secondary offsite`.
  You can retry the transfer without taking another backup of the VM.
- **Rehearse a recovery.** Run `virtkeep verify -restore web` with room for the disks in `backup.directory`.
  It restores the latest complete backup in a temporary directory and removes the test files without booting the copy.
  Run `virtkeep inspect ID` with the snapshot ID to see what needs separate recovery, such as an external kernel.

## Performance

These two runs used the same four VMs, eleven qcow2 disks and a local repository. The incremental read **99.2% less
data** and took **98.7% less time**. Each VM still had two independently restorable snapshots.

| Backup | Elapsed time | Data read | Added to the repository |
| --- | ---: | ---: | ---: |
| First full | 50 min 47 s | 652.59 GiB | 246.72 GiB |
| Next incremental | 40 s | 5.12 GiB | 446.28 MiB |

The incremental covered 1.34 GiB of changes. Scattered writes can make virtkeep read a whole 4 MiB region for a
single changed block. For a nightly estimate, measure a full day of writes on your own machines.

In a separate NFS test, increasing the target Restic pack size from 16 to 64 MiB raised average write throughput
from 124.5 to 145 MB/s (**16.5%**). See the [NFS settings](docs/PERFORMANCE.md#ajuste-de-escritura-en-nfs) (in Spanish).

## What it does

- **Backs up continuously** with no need for scheduled full backups on disks that support change tracking.
- **Consolidates without touching the machine**: every incremental backup makes a complete Restic snapshot, so the
  backups in between can be deleted at any time.
- **Saves space**: Restic deduplicates and compresses across backups, disks and machines.
- **Lets you browse the files** of any backup, without restoring it or starting the machine.
- It also keeps the definition of the machine (XML), the UEFI NVRAM and the state of the emulated TPM.
- It runs on the hypervisor itself and stores in a local or remote repository.
- It restores disks or whole machines.

## How it works

1. libvirt starts the backup and, if some disk can have incremental backups, creates its checkpoint at the same instant.
2. virtkeep reads over NBD which blocks have changed.
3. It shows each disk to Restic as a tree of files of a fixed size (*regions*). Only the regions that changed have
   contents that can be read. The others are reused from the previous snapshot.
4. If Restic ends well and the result is verified, the new checkpoint replaces the previous one of that series. The
   [rotating USB drives](#rotating-usb-drives) have an independent series for each repository.

virtkeep has no database: everything that it needs to know is in libvirt and in the repository.

## It runs locally, and stores locally or remotely

virtkeep is installed on each hypervisor and talks to libvirt and QEMU through Unix sockets. It does not manage remote
hypervisors. The repository can be on a local disk or on any remote destination of Restic: REST server, S3, SFTP and so
on.

## Installation

For [virtkeep 1.0.0](CHANGELOG.md), you can [build from source](#build-from-source) or use the Linux x86-64
packages from [Releases](https://github.com/inode64/virtkeep/releases). Download `SHA256SUMS` from the same
release as your package and run `sha256sum --check --ignore-missing SHA256SUMS` in the download directory.
Check that your file is listed as `OK` before installing it.

- On Debian 13, run `sudo apt install ./virtkeep_amd64.deb`.
- On other distributions, extract `virtkeep-linux-amd64.tar.gz` and install the `virtkeep` binary in `/usr/local/bin`.
  The archive also contains systemd units, an AppArmor rule and example configurations.
- On Gentoo, install it from the [inode64 overlay](#gentoo).

Run `virtkeep version` to check the installed binary. The 1.0.0 packages print `virtkeep v1.0.0`.

Restic has to be 0.17.1 or later, libvirt 7.6.0 or later, and QEMU 6.1 or later. Debian 12 and Ubuntu 24.04 have an
older Restic, and the package does not install there.

If AppArmor confines the machines, as on Debian and Ubuntu, QEMU needs permission to make its socket in the working
directory. The Debian package installs the [rule](packaging/apparmor/virtkeep). If you change `backup.directory`,
change it in the rule too. For running machines with a dynamic AppArmor profile, `doctor` checks the profile files
for permission to write the socket. Without that permission the backup fails with `Failed to bind socket` and the
machine keeps running.

To install the rule by hand, run this from the source tree. In the extracted release archive, use
`apparmor/virtkeep` as the source file.

```sh
sudo install -D -m 644 packaging/apparmor/virtkeep /etc/apparmor.d/abstractions/libvirt-qemu.d/virtkeep
```

### Gentoo

The [inode64 overlay](https://github.com/inode64/inode64-overlay), which is in the official list of repositories, has
a live ebuild that builds the `main` branch. As root:

```sh
emerge --ask --noreplace app-eselect/eselect-repository dev-vcs/git
eselect repository enable inode64-overlay
emaint sync -r inode64-overlay
echo 'app-backup/virtkeep **' >> /etc/portage/package.accept_keywords/virtkeep
emerge --ask app-backup/virtkeep
```

It installs the systemd timers, which it does not enable, and the example configurations in
`/usr/share/doc/virtkeep-*/examples`. On a host with AppArmor, set `USE=apparmor` to install the rule for QEMU.
The hypervisor also needs `app-emulation/libvirt` with `USE=qemu`.

To update it, run `emerge --ask --oneshot app-backup/virtkeep`.

### Build from source

Install the Go version listed in [`go.mod`](go.mod) and the [runtime dependencies](#dependencies).
Run these commands from the source directory.

```sh
make build
sudo make install             # in /usr/local; with PREFIX=/usr, in /usr
```

Go reads the version from Git in a checkout. When building from the 1.0.0 source archive, use
`make build VERSION=v1.0.0` so the binary reports the same version as the packages.

For a new local repository, continue with the [quick start](#quick-start). To use the full configuration example,
prepare the Restic password file and set `RESTIC_REPOSITORY` and `RESTIC_PASSWORD_FILE` before running `restic init`.

```sh
restic init                   # only for a new repository
sudo install -d -m 700 /etc/virtkeep
sudo install -m 600 examples/virtkeep.yaml /etc/virtkeep/virtkeep.yaml   # only the first time
sudoedit /etc/virtkeep/virtkeep.yaml
sudo virtkeep doctor
```

The source tree and the release archive keep `virtkeep.yaml` and `virtkeep.cron` in `examples/`.
After `make install`, look in `/usr/local/share/doc/virtkeep/` by default. The Debian package and
`make install PREFIX=/usr` put both files in `/usr/share/doc/virtkeep/`.

In the YAML, set the same [repository](#repository) and password file, the machines and the retention.
Remove unused example sections, including their keys. For example, remove the entire `secondaries` section
if you have no replicas. `doctor` tries to open each secondary repository and checks the write permissions,
the local mount and the space reserve of the working directory and of the scratch of each machine.
If directories are missing, it looks at the first one that exists and does not create the others. It checks
the permissions and mounts of the process that runs it. QEMU can use another user and another mount namespace.

The installation does not enable anything. With systemd, these timers back up the machines every day and check the
repository every week. `consolidate` runs only if `verify` ends well. Replication is scheduled apart.

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now virtkeep-backup.timer virtkeep-maintenance.timer
sudo systemctl edit virtkeep-backup.timer   # another schedule: an empty OnCalendar= and below it OnCalendar=hourly
```

Without systemd, install [`examples/virtkeep.cron`](examples/virtkeep.cron) as `/etc/cron.d/virtkeep` on systems
that support that directory. It schedules backups at 01:00 daily and maintenance at 06:00 on Sundays.
The systemd timers add a random delay of up to ten minutes and catch up on missed runs.
If the repository does not allow deleting from the hypervisor, schedule maintenance on another machine.

With the `bash-completion` package, the Tab key completes the commands, their options and the names of the machines and
of the secondary repositories. Only someone who can read the configuration gets those names. Without that package, or
with a program installed by hand, add `source <(virtkeep completion bash)` to `~/.bashrc`.

## Configuration

As root, virtkeep reads `/etc/virtkeep/virtkeep.yaml`. Without privileges it looks for `virtkeep/virtkeep.yaml` in
`$XDG_CONFIG_HOME` or, by default, in `$HOME/.config`. If both variables are missing, it uses the home directory that
the system records. To choose another file, use `-config` before the names of the machines. To use the default file,
leave the option out. Both `-config` and `-secondary` refuse an empty value.

Use absolute paths for `libvirt.socket`, `libvirt.tpm_directory` and `backup.directory`, including when overriding
them with `-socket`, `-tpm-directory` and `-directory`.

[`examples/virtkeep.yaml`](examples/virtkeep.yaml) explains every key. A backup only needs the repository, its password
and the machines.

```yaml
restic:
  repository: rest:https://backup.example.org/web01/
  password_file: /etc/virtkeep/password
machines:
  - name: web
    include: [vda]
  - name: database
    exclude: [vdb]
```

Use the names of the `DISK` column of `virtkeep list`. In the example, only `vda` of `web` is backed up, and every disk
of `database` except `vdb`. If you attach another disk, it will enter the backup of `database` and stay out of the one
of `web`. Without lists, every writable disk is backed up, and the backup fails if one of them is
[not supported](#limits).

Write one name per item, for example `include: [vda, vdb]`. If you combine both lists, `exclude` takes precedence. An
excluded disk may be absent. `include` needs at least one name. The backup fails if a required disk is missing after
applying both lists, if it cannot be backed up or if none is left. Check the selection with `virtkeep doctor`.
Changing the disks that are backed up forces a full backup. When the machine is restored, only the disks that were
backed up are attached.

### Region size and temporary copy

`region_size` and `staging` can be chosen in `backup` or for each machine in `machines`. The machine inherits what it
does not define. The options `-region-size` and `-staging` prevail for every machine of that run.

- `region_size` accepts from 64 KiB to 32 MiB (4 MiB by default). A smaller region reads less when the writes are
  scattered, but makes more files. Changing the size for a machine forces a full backup of that machine.
- `staging: auto` copies the changes to a temporary file in `backup.directory` to release QEMU sooner when the
  destination is remote and they fit in the free space and in `backup.staging_limit` (16 GiB by default). In the other
  cases it reads directly. `never` reads directly, and `always` demands space for the temporary copy even if it exceeds
  the limit of `auto`. Every mode respects the scratch reserve.

Changing only the staging lets the incremental backups go on. The temporary file disappears when the backup is closed.
For a local copy that survives a network outage, use a local repository and `virtkeep replicate`.
Give every declared policy or limit in `backup` and `machines` a value; a key followed only by comments is rejected,
so omit it to keep the default or inherited setting.

`virtkeep backup -dry-run` shows the region size and the staging policy of each machine. During the backup, the log says
if the temporary file was used (`staged`), the bytes written to it (`temporary_bytes`) and the time from the start of
the reading to the end of the capture (`since_read_start`). The guest freeze is timed separately.

To run local commands before and after each backup attempt (for example to quiesce an application), configure
`hooks.pre` and `hooks.post` under `backup` or per machine with `command: [/absolute/path, ...]` and an optional
`timeout` (default 5m). Commands run directly without a shell, receive `VIRTKEEP_*` metadata without `RESTIC_*`
variables, and `post` always runs after `pre` succeeds even if the backup fails. `doctor` checks the executables
without running them.

With no names, `virtkeep backup` follows the order in `machines`. Explicit names replace that list for one run.
For example, `virtkeep backup -dry-run database web database` previews `database` and then `web`, once each.
Each keeps its configured options. A machine outside the list uses the general settings and all writable disks.

Machines get their first slot (`parallel`) in that order. That is when `elapsed` starts.
A machine that needs a whole disk read may have to wait for a `parallel_full` slot. With concurrent backups,
those reads can start in a different order. The wait counts towards `elapsed` and is excluded from `timeout`.

A backup that takes minutes says every minute how many files it has read and estimates how long is left. At the end,
the log compares what changed in the machine (`changed_bytes`) with what had to be read (`read_bytes`) and what was
added to the repository (`stored_bytes`). If much more is read than changed, a smaller `region_size` can help.

```yaml
backup:
  region_size: 4MiB
  staging: auto
machines:
  - name: web
  - name: database
    region_size: 2MiB
    staging: never
```

### Rotating USB drives

To back up directly to the only USB drive that is connected, mount each drive in turn on the same directory. Each one
will have its own Restic repository. The first backup of the machine on A will be a full one, and so will the first one
on B. When A returns, virtkeep will read the changes since the last backup of A, including those made while B was
connected. Each drive can restore by itself the moments that were stored on it. The longer a drive is away, the more
changes there may be to read when it returns.

1. Check the mount before you initialize each repository. Use `restic init` only for a new one. Do not clone a
   repository to prepare the next drive. Each one needs its own ID.
2. On each drive, with the credentials of Restic configured, run the following command and write down only the value of
   `id`. Keep the credentials to restore outside of the hypervisor too.

   ```sh
   restic -r /mnt/usb/virtkeep --password-file /etc/virtkeep/password --no-lock cat config
   ```

3. Replace the two example values with those complete IDs, of 64 lowercase hexadecimal characters. This example uses
   the same password file for both repositories.

   ```yaml
   restic:
     repository: /mnt/usb/virtkeep
     password_file: /etc/virtkeep/password
     rotation:
       mount: /mnt/usb
       ids:
         - COMPLETE_ID_OF_A
         - COMPLETE_ID_OF_B
   backup:
     staging: never
   machines:
     - name: web
   retention: {daily: 14, weekly: 4}
   ```

4. Run `virtkeep doctor` and `virtkeep backup -dry-run` to check the ID and the forecast. Schedule `virtkeep backup` as
   usual. Check each drive with `virtkeep verify`, and try a restore from time to time with `virtkeep verify -restore`
   where there is space for it. `virtkeep consolidate -dry-run` shows the retention of the connected drive. Unmount the
   USB drive when the operations have ended, before you remove it.

The mount has to exist and contain the repository, without symbolic links or other mounts between them. The rotation
uses `openat2`, the mount root attribute of `statx` and `/proc/self/fd`. If the mount or the ID cannot be checked, the
backup fails before touching the machine. The example uses `staging: never` to read directly, without storing the
changes or another repository on the hypervisor. Reserve [temporary space for QEMU](BACKUP_DESIGN.md#4-scratch-y-staging)
(in Spanish) in `backup.directory`. It grows with what the machine writes while the capture lasts. A slow USB drive can
increase that use. Each USB drive needs room for a complete backup and the changes that its retention keeps. After a
crash of QEMU, each drive may need another full backup when it is connected again. Restic reuses the data that is
already in that repository.

When you remove a USB drive for good, delete its ID from `ids`. To release its checkpoints too, add that ID to `retire`
inside `rotation`, for example `retire: [COMPLETE_ID_OF_B]`. Look at `backup -dry-run`. After verifying a new backup of
each machine on an authorized drive, virtkeep tries to merge the retired checkpoints. Look at the log before you delete
`retire`. The existing backups on B are kept. If you authorize B again after retiring its checkpoints, its next backup
will be a full one.

**Compatibility.** Update every process that backs up those machines before you turn the rotation on. An earlier version
can remove the checkpoints of the other drives. The raw and LVM virtual disks still have to be read whole. If there is
room for a permanent primary repository and you want to replicate the points in between too, use
[secondary repositories](RESTIC_DESIGN.md#8-replicación) (in Spanish).

### Commands

Replace `1a2b3c4d` and `5e6f7890` with IDs of complete backups from `snapshots`.
The examples with `5e6f7890` require a backup containing both `vda` and `vdb`.

```sh
virtkeep doctor         # check the configuration, the repository and each machine
virtkeep backup -dry-run  # foresee full or incremental and explain why, for each machine
virtkeep backup         # back up every machine of the list
virtkeep backup web     # back up only that one
virtkeep list           # machines of the hypervisor and which disks can be backed up
virtkeep repositories   # names of the secondary repositories and protection of pending backups
virtkeep snapshots web  # backups in the repository
virtkeep snapshots -from 2026-01-01 -to 2026-01-31 web
virtkeep snapshots -from 1w -latest  # newest point of each machine in the last week
virtkeep inspect 1a2b3c4d  # consistency obtained, disks and omissions of a backup
virtkeep status         # check the age of each machine's last complete backup
virtkeep status -json -max-age 26h  # set the default age limit for this check
virtkeep consolidate    # delete the backups that the retention does not keep; accepts -dry-run
virtkeep prune          # free unused space in the repository (also accepts -secondary)
virtkeep replicate      # copy to the secondary repositories what they lack
virtkeep replicate -secondary usb  # copy only to that secondary repository
virtkeep replicate -parallel 2     # copy to up to two secondary repositories at once
virtkeep verify         # check repository structure and inspect the last complete backup of each machine
virtkeep verify -all-secondaries -parallel 2  # verify every secondary repository in parallel
virtkeep verify -read 5%  # also read a sample of the repository data
virtkeep verify -snapshot 1a2b3c4d -restore  # try a restore and delete the temporary files
virtkeep verify -all    # check every complete backup of the selected machines

mkdir -p /mnt/web                            # free directory for the mount
virtkeep browse web /mnt/web                 # files of the last backup, until Ctrl+C or 8 hours (-limit)
virtkeep browse -at 2026-01-31 web /mnt/web  # last backup up to the end of that day, in local time
virtkeep browse -raw 1a2b3c4d /mnt/web       # read-only images, for example /mnt/web/vda.raw

# To recover files from the same terminal
virtkeep mount -limit 1h web /mnt/web       # returns when the files can be read
virtkeep mounts -json                       # active sessions of browse and mount
virtkeep unmount /mnt/web                   # waits until the session and the repository are closed

virtkeep restore -latest web /srv/latest           # last complete backup of this machine
virtkeep restore -at "2026-01-31 18:30" web /srv/previous
virtkeep restore -at yesterday -disk vda web /srv/yesterday.raw
virtkeep restore 1a2b3c4d /srv/web                 # write the machine to a new directory; -define also defines it
virtkeep restore -dry-run 1a2b3c4d /srv/web        # estimate restored size and destination free space
virtkeep restore -meta-only 1a2b3c4d /srv/web-meta # write only XML, manifest, NVRAM and TPM, without disks
virtkeep restore -disk vda 1a2b3c4d /srv/vda.raw   # only one disk
virtkeep restore -disk vda -format qcow2 1a2b3c4d /srv/vda.qcow2
```

By default, `restore` writes qcow2 images for a whole machine and raw images when you select disks with `-disk`.
The filename extension has no effect. To override the default, use `-format raw` or `-format qcow2`.
An empty `-format`, `-disk` or `-mount` is an error.

For one disk, give a new filename. For several disks, repeat `-disk` and give a new directory.
Check the names with `inspect` first. The backup of `web` above contains only `vda`. The next example uses
a different backup with two disks and creates `vda.raw` and `vdb.raw` in `/srv/disks`.

```sh
virtkeep restore -disk vda -disk vdb 5e6f7890 /srv/disks
```

Each `browse` command keeps the terminal busy until the session ends. Use another terminal to copy files and press
Ctrl+C in the first one to unmount. With `-raw`, open the images in an isolated machine and read-only. See the
[mount options](RECOVERY_DESIGN.md#montaje-del-sistema-de-ficheros) (in Spanish).

`mount` accepts the same options as `browse`, including `-raw`, `-at`, `-secondary` and `-mount`. Use an empty and
private directory. To choose a partition you can run `virtkeep mount -mount /dev/sda4:/:ro,norecover web /mnt/web`, if
that is the NTFS partition. `mounts`, the MCP query `list_mounts` and `unmount` work with the same user, mount namespace
and temporary directory (`TMPDIR`) as the session. They do not need access to the configuration file. The process is
still subject to the time limit and to the logout policies of the system.

`backup -dry-run` queries libvirt and the repository without starting machines, altering checkpoints, writing backups
or sending notifications. You can combine it with `-compare` or name the machines. It reports total disk capacity,
whole-read bytes when applicable, and available space in `backup.directory`. The result is a forecast. Only when
the capture starts can it be confirmed that the bitmap is usable and known which blocks have changed.

By default a backup fails if the machine is off. With `powered_off: start`, virtkeep checks that it can open
the repository before starting the machine paused. If the name now refers to a different UUID, the backup stops
without starting or copying the replacement. See [powered-off machines](BACKUP_DESIGN.md#7-vm-apagadas) (in Spanish).

For `restore` you can give the ID that `snapshots` shows, or use `-latest` or `-at` with the name or UUID of the
machine. The destination must be new. For `mount` and `browse` the name is enough to choose the last complete backup.

In `snapshots`, `-from` and `-to` include both limits. For a date without a time, including `yesterday`,
`-from` uses the first instant of that local day and `-to` uses the last.
`-latest` shows the last point of each machine in the interval, even if it is incomplete.
That way a recent failure can be seen even if an earlier backup can still be restored. To see only the backups with the
result `ok`, use `-only-valid`. To see the failures and the unknown results, use `-only-errors`. They exclude each
other and are applied before `-latest`. For example, `virtkeep snapshots -only-valid -latest web` shows the last
complete point of that machine according to the catalog.

The `RESULT` column of `snapshots` and the `result` field of JSON and MCP describe each point of the repository. `ok`
means that the machine and the run are identified and the number of files matches the one announced. `failed` means that
files are missing, and `unknown` that the available data cannot confirm it. A failure that produced no snapshot
leaves no entry in the catalog.

To check the whole repository for problems, start without a machine name or `-latest`.

```sh
virtkeep snapshots -json -only-errors
```

Check `snapshot`, `result`, `uuid` and `run` in each row. Filtering by machine or using `-latest` skips
points without an unambiguous VM and run ID. Even `inspect -allow-incomplete` needs both IDs.
Conflicting `files` tags give `unknown`. Consolidation keeps that point and it cannot serve as an
incremental parent. Identical repetitions of a tag are harmless.

In `status`, `LATEST POINT` and `RESULT` (`latest_time` and `latest_result` in JSON) describe the newest recorded
point. `STATE`, age and snapshot ID refer to the last complete backup. For example, a recent complete backup
followed by a partial one can give `state=ok` and `latest_result=failed` together.

`status -json` still prints the list and exits with code 1 if any machine has no complete backup (`never`)
or its last complete backup exceeds the age limit or is more than one hour ahead of the clock (`late`).
The default limit is 26 hours. `-max-age` overrides `backup.max_age` for this invocation. A machine's own
positive `max_age` takes precedence over both.
If two configured names resolve to the same UUID, `status -json` exits with code 1 and leaves standard
output empty. Check standard error for both names and the UUID.

To recover, use `-latest` (the same as `-at latest`) or `-at` with a date or time, which is included. The last complete
backup up to that moment is chosen, even if it is from an earlier day. A date without a time includes the whole day.
For example, `-at yesterday` includes backups through the end of yesterday. If no complete backup meets the limit,
the operation fails.

`-at`, `-from` and `-to` use the server's local time unless you give an RFC 3339 timestamp with a UTC offset.
`12h` subtracts twelve elapsed hours. `2d` and `1w` go back two days or one week at the same local time.
If the clock skipped that time, virtkeep rejects the selection. When the clock goes back, use offsets to
distinguish the two occurrences. This example lists backups from the first occurrence of 02:30 in Madrid
through the second, one hour later.

```sh
virtkeep snapshots -from 2026-10-25T02:30:00+02:00 -to 2026-10-25T02:30:00+01:00 web
```

If newer points of the machine within the limit are discarded, their IDs, dates and results are shown next to the
chosen point. With an explicit ID the backup is never changed for another. Before mounting or restoring, the manifest,
the list of files and the sizes of the regions are checked. An error in this check stops the operation, even if the
catalog says `ok`.

**Rescue of an incomplete backup**. Replace `deadbeef` with the ID of the backup that you want to examine. It can be a
unique prefix of at least eight characters. Use an empty directory for the mount.

```sh
virtkeep snapshots -only-errors web
virtkeep inspect -allow-incomplete deadbeef
virtkeep mount -allow-incomplete -raw deadbeef /mnt/rescue
virtkeep unmount /mnt/rescue
virtkeep restore -allow-incomplete -disk vda deadbeef /srv/rescue.raw
```

The diagnosis says how many files were expected, how many were stored and which disks have regions that are missing or
have a wrong size. `RECOVERABLE=true` only confirms the structure of the disk. To read files you can leave `-raw` out or
use `browse`. The mount is read-only and can fail if the file system needs a damaged region. The lost regions return an
input/output error.

`-allow-incomplete` demands an ID, without `-at` or `-latest`. Only explicit disks with all their regions valid are
restored. If one of the chosen disks fails, the selection is refused. A whole machine cannot be restored or defined.
The rescue needs a readable manifest that matches the machine and the run of the backup.

To keep some time for the rescue before consolidating, set for example `retention: {last: 7, keep_incomplete: 24h}`.
The time counts from the date of each partial backup and needs some positive number of complete backups. By default, the
next consolidation can remove the partial ones. Look first at `virtkeep consolidate -dry-run`.

Give each retention rule a value, both in the general policy and on individual machines. To disable a rule,
omit it or set it to zero, for example `daily: 0` or `keep_incomplete: 0s`. A key followed only by a comment
can silently lose its value in YAML, so virtkeep rejects it before opening the repository.
On an individual machine, `retention: {}` keeps all its backups.

To use `consolidate`, set a retention policy. For `replicate`, configure the
[secondary repositories](RESTIC_DESIGN.md#8-replicación) (in Spanish).
Leave out `secondaries` or write `secondaries: {}` only if you have no replicas to protect.
An empty `secondaries:` line followed only by comments makes the configuration invalid.

On the primary, `consolidate` keeps backups pending replication to any protected secondary. It stops before
deleting anything if it cannot query one of them. For a rotating replica you can set `protect_pending: false`
on that secondary. The primary then skips it during consolidation and may delete backups before they reach
the drive. `replicate` still uses it.

If your secondary is named `usb`, check its protection and preview what the primary would delete
before and after replication. Both previews leave the backups in place.

```sh
virtkeep repositories -json      # read the configuration and check protect_pending for usb
virtkeep consolidate -dry-run    # preview deletions on the primary
virtkeep replicate               # send pending backups to all configured secondaries
virtkeep snapshots -secondary usb
virtkeep consolidate -dry-run    # review the primary again after replication
```

For the running machines, `doctor` tries to read the NVRAM and the TPM, and checks the way to `backup.directory` with
the UID and GID of QEMU. That check uses the mode bits. It does not evaluate ACLs or supplementary groups.

With `machines` configured, `doctor` and `status` warn on stderr if a local machine is missing, even one that is off.
Use `exclude_machines: [example-lab]` to silence that warning. The selection of backups stays the same.

To back up local machines automatically without listing each one, add a `discover` section (`discover: {}` selects
every running domain not in `exclude_machines`). You can filter by `state` (`running` or `all`), glob patterns in
`include`/`exclude`, and `tags`. Tags come from `virtkeep:<tag>` words in libvirt's `<title>` or `<description>` or
from `<tags><tag>...</tag></tags>` in `<metadata>` under `https://github.com/inode64/virtkeep`. Entries in `machines`
keep their own overrides and order; `virtkeep list -json` shows the detected `tags`.

**Compatibility**. Update the hosts that restore and verify too before making backups with
[manifest v2](docs/adr/0009-manifiesto-v2.md) (in Spanish). This version still reads the v1 backups.

`inspect` accepts an ID or a unique prefix of at least eight characters, and `-secondary`. It reads the manifest
and checks the machine UUID and run ID against the snapshot tags. A mismatch stops inspection even with
`-allow-incomplete`. That option also checks the file list and region sizes. The MCP query `inspect_snapshot`
returns the same detail. JSON sizes are in bytes.

`verify` checks the structure of the chosen repository. Even with `-snapshot`, `-read 5%` draws its sample
from the entire repository. To read all the data of one complete backup, use `verify -snapshot ID -restore`
with its ID or a unique prefix of at least eight characters. Omit machine names and `-all` when using
`-snapshot`. The trial restore uses `backup.directory` by default and deletes the temporary files without
booting the copy.

With no machine names or snapshot ID, `verify` lists machines without a backup from this host in
configuration order and still checks the others. A machine with only incomplete backups also fails
verification. With `-all`, a damaged backup does not stop the checks of older complete backups.

`list`, `repositories`, `snapshots`, `inspect`, `status` and `mounts` accept `-json`.

`doctor`, `backup` (including `-dry-run`), `list` and `restore -define` need local libvirt.
The same applies to their MCP equivalents, including `list_machines`, `preview_backup` and `test_notifications`.

The configured machines belong to this hypervisor. To maintain all machines in the repository from another host,
omit `machines` or write `machines: []`. This applies to `consolidate`, `replicate`, `verify` and `status` without
an explicit selection. Leaving just comments under `machines:` or a blank list item is an error.
Run `virtkeep consolidate -dry-run` to check which snapshots the policy would delete.

If you rename a machine, replace its old name in `machines`. Keep just one entry per VM.
These four commands use the UUID from libvirt to include earlier backups, even if the machine is off.
When libvirt cannot supply the UUID, virtkeep looks for the name in backups made by this host.
If that search finds several UUIDs, the command stops. If it finds none, `status` reports `never`.

For example, after renaming `site` to `web`, compare `host`, `machine` and `uuid` in the saved history.
This query works even if both names are still configured.

```sh
virtkeep snapshots -json site web
```

If both names belong to the same local UUID, keep the `web` entry with the intended backup and retention
settings. Run `virtkeep status -json` again. The earlier snapshots keep their original names.

For `consolidate`, `replicate` and `verify`, use the configured local name, the name in the latest point
or the VM UUID. Several arguments for one VM select its history once. If a name matches several VMs,
use the UUID to choose one. With a retention policy, preview deletions with
`virtkeep consolidate -dry-run` and the same machine arguments.

`snapshots` and the MCP query `list_snapshots` search the history of every UUID that has used the requested name.
MCP returns up to 50 points by default. The CLI has no such limit.
For `browse -at`, a name given after the date that you look for also works. If the name appears with several UUIDs,
choose one by UUID. Browsing needs the `vm` and `run` tags of the snapshot.

### Notifications

- Each machine can have a `healthchecks` address that receives the start, result and end of the backup log.
  The top-level `healthchecks` section holds separate addresses for `consolidate`, `prune`, `verify` and `replicate`.
- The channels in `notifiers` receive failures of backups and of those maintenance tasks by email, Slack,
  Telegram or webhook. Run `virtkeep status -notify` to report machines with late or missing backups, or a failure
  to check their age. Each run that finds a problem sends a new alert.

If another backup holds the machine's lock, `backup` skips that machine, lists it in the summary and exits
with status 1. If configured, Healthchecks receives the log at `/log` without changing the check's status.
The `backup_failed` notification only lists failures. A skipped backup alone sends no such notification.

`virtkeep doctor -notify` sends a test message to each channel in `notifiers`. It leaves the Healthchecks
checks untouched. Treat webhook and check URLs as passwords. When an HTTP service rejects a message,
virtkeep reports the status code with a standard description because the server's own text can contain the URL.

### AI assistants

`virtkeep mcp` serves read-only queries by default. You can connect it to Claude Code with this command.

```sh
claude mcp add virtkeep -- ssh root@hypervisor virtkeep mcp
```

Use `list_repositories` to learn the names of the secondary repositories without showing addresses or credentials. In
`list_snapshots`, `inspect_snapshot` and `get_status` you can pass `{"secondary":"usb"}` with the other arguments, as in
`virtkeep snapshots -secondary usb`. Omit `secondary` to use the primary. MCP rejects `null` for `secondary`,
`machines` and `file_systems`. Omitting `machines` or sending `[]` uses the tool's default selection.

In `list_snapshots`, `{"machines":["web"],"from":"1w","to":"yesterday","latest":true}` selects the last point
per UUID in that interval. Add `"only_valid":true` or `"only_errors":true` to filter by result before selecting
the last point. The response gives the number of matches in `total` and returns the newest 50 matches in
`snapshots`, oldest first. Set a positive `limit` to change the number returned.
To diagnose a partial backup, use `inspect_snapshot` with `{"snapshot":"deadbeef","allow_incomplete":true}`.

With `get_status`, pass `{"max_age":"26h"}` to set the default age limit. Check each entry in `machines` for
`state` and `latest_result`. A successful MCP query can return machines in the `late` or `never` state.
Two configured names for one local UUID cause a tool error.

`preview_backup` and `preview_consolidation` run the previews of `backup` and `consolidate` with `-dry-run`. They accept
a list of `machines`. The first one accepts the backup policies, for example
`{"machines":["web"],"staging":"never","region_size":"2MiB"}`. The second one accepts `secondary`. `doctor` checks the
environment without sending notifications. `get_version` and `get_completion` return the version and the Bash script.

Omit optional selectors to use the defaults. For example, leave out `from` to remove the lower time bound.
An empty string is an error. For `preview_backup` and `backup`, set `parallel` and `parallel_full` to positive
integers or omit them to keep the configured limits.

#### Operations that write

To allow actions to a trusted client, start the server with `virtkeep mcp -allow-write`. The client acts with the
permissions of the server. It can create and delete backups. Keep the configuration, the Restic program and the
connection to libvirt under the control of the administrator.

| MCP action | Equivalent command |
| --- | --- |
| `backup` | `backup` with the options of the preview |
| `replicate` | `replicate` to configured secondary repositories, with optional `secondary` and `parallel` |
| `verify` | `verify` (`machines`, `secondary`, `all_secondaries`, `parallel`, `snapshot`, `all`, `read`, `restore`) |
| `consolidate` | `consolidate`, with `prune` on by default |
| `prune` | `prune` to reclaim space after deferred deletions, with optional `secondary` |
| `mount` | `mount` in the background, answers when the mount is ready |
| `browse` | `browse` until the request is cancelled, it is unmounted or the limit is reached |
| `unmount` | `unmount` to close a session by its directory |
| `restore` | `restore` of the machine, metadata (`meta_only`) or disks, with `dry_run`, `format`, `name` and `define` |
| `notify_status` | `status -notify` |
| `test_notifications` | `doctor -notify` |

To test a restore, call `verify` with `{"snapshot":"1a2b3c4d","restore":true}` using an ID from
`list_snapshots`. Omit `machines` and `all`. To inspect every complete backup of one machine, use
`{"machines":["web"],"all":true}` instead.

To apply retention to `web`, choose one repository below. Review the snapshots listed by
`preview_consolidation` before calling `consolidate` with the same `machines` and `secondary`.
Each call selects its own repository. Omitting `secondary` in the confirmation targets the primary,
even after a preview on `usb`.

| Repository | Tool | Arguments |
| --- | --- | --- |
| Primary | `preview_consolidation` | `{"machines":["web"]}` |
| Primary | `consolidate` | `{"machines":["web"],"confirm":true,"prune":false}` |
| usb | `preview_consolidation` | `{"secondary":"usb","machines":["web"]}` |
| usb | `consolidate` | `{"secondary":"usb","machines":["web"],"confirm":true,"prune":false}` |

Confirmation recalculates retention and deletes the selected snapshots. Setting `prune` to `false` defers
reclaiming space. If your client finds no matching machines, stop before confirming. An empty list can
select every machine in the repository.

#### Recovery through MCP

Choose an existing directory of the user of the server, without write permission for the group or others. By default
it is `recovery` inside `backup.directory`, which you must create first with mode 700. To choose another one when the
server starts, use `-recovery-root`. For example, for a local server started as root you can prepare the destination
like this.

```sh
install -d -m 700 /srv/recovery
virtkeep mcp -allow-write -recovery-root /srv/recovery
```

| Tool | Example arguments |
| --- | --- |
| `mount` | `{"machine":"web","directory":"files","limit":"1h","file_systems":["/dev/sda2"]}` |
| `list_mounts` | `{}` |
| `unmount` | `{"directory":"files"}` |
| `restore` | `{"snapshot":"1a2b3c4d","disks":["vda"],"destination":"disk.raw"}` |
| `restore` | `{"snapshot":"5e6f7890","disks":["vda","vdb"],"format":"qcow2","destination":"disks"}` |
| `restore` | `{"machine":"web","latest":true,"destination":"latest"}` |
| `restore` | `{"machine":"web","at":"yesterday","destination":"yesterday"}` |
| `mount` | `{"machine":"deadbeef","directory":"files","allow_incomplete":true,"raw":true}` |
| `restore` | `{"snapshot":"deadbeef","destination":"rescue.raw","allow_incomplete":true,"disks":["vda"]}` |

The answers of the recovery include `selected`, `skipped` and `warnings` next to `output`. The warnings also say what
the restored machine does not have, or still takes from the original host. For the rescue, `allow_incomplete` applies
the same restrictions as on the command line.

In `restore`, choose `snapshot`, or `machine` with `at` or `latest: true`. Omit `disks` for the whole machine
or supply one or more non-empty disk names. `"disks": []`, `"disks": null` and empty names are errors. Omit `format`
for the same defaults as on the command line. An empty string is invalid. The two-disk example creates
`disks/vda.qcow2` and `disks/vdb.qcow2` under the recovery root.

For `mount` and `browse` you can leave both time selectors out. `at` accepts the same values as on the command line.
In `file_systems`, `null` and empty entries are errors; omit it to let `guestmount` inspect the guest.

`mount` and `browse` also accept the ID of the snapshot in `machine` without selectors, and `raw: true` to see the
images. The session of `mount` goes on when the request ends. Use `unmount` to release the repository. The query
`list_mounts` includes the local sessions of the user. MCP can only mount, unmount or restore directly under the chosen
directory. The names of the destinations must have a single component. The mounts are opened read-only and the restores
never overwrite files.

### Repository

Initialize a new repository once with `restic init`. The YAML file can hold credentials and choose commands
that run as root. Use mode `0600` or `0640`. Virtkeep rejects a file that allows group writes or grants
any permissions to others.

Set `restic.repository` to the primary destination. A local path must be absolute. This setting overrides
both `RESTIC_REPOSITORY` and `RESTIC_REPOSITORY_FILE`. To use one of those variables, omit `repository`
and set the variable in the environment of the process that runs virtkeep. If the section has no other
settings, omit it or write `restic: {}`. A bare `restic:`, a bare `repository:` or `repository: ''` stops
the command before Restic starts. Each secondary needs its own destination.

Before scheduling maintenance, run these checks as the same user and with the same environment as the job.
`repositories` reads the configuration without connecting or showing addresses. Compare the host and
snapshot IDs from `snapshots` with known backups. With a retention policy, the last command lists what
would be deleted.

```sh
config=/etc/virtkeep/virtkeep.yaml
virtkeep repositories -config "$config" -json
virtkeep snapshots -config "$config" -latest
virtkeep consolidate -config "$config" -dry-run
```

### Limits

- When you update from a version without [image fingerprints](docs/adr/0006-continuidad-de-imagenes.md) (in Spanish),
  the first backup will be a full one. If Linux does not identify the files of the whole chain, every backup of that
  machine will be a full one.

- Only qcow2 disks (`compat=1.1`) have incremental backups. The raw, LVM and old qcow2 ones are read whole in every
  backup, although only what is new is stored. `virtkeep list` says which ones they are.
- The backup of a machine fails if it has a `lun`, `vhostuser` or `shareable` disk, unless it is excluded: another
  program can write to it during the backup.
- What the machine keeps outside of its disks is not backed up, such as a SCSI device or a directory of the host. Every
  backup says so in the log and in its manifest.
- The UEFI NVRAM and the TPM are read just after the instant of the disks. If the firmware is writing its NVRAM, during
  boot, the backup can mix two states.

## Dependencies

| At run time | Use |
| --- | --- |
| libvirt and QEMU | Already present on the hypervisor |
| `apparmor_parser` | Required by `doctor` for running machines with dynamic AppArmor profiles |
| `restic` | Storage; it is run as an external process |
| `fusermount3` | Mount the tree that Restic reads; it is usually in the `fuse3` package |
| `qemu-img` | Restore to qcow2; it comes with QEMU |
| `fusermount` (optional) | Browse a backup: it is the one that `restic mount` uses, usually in the `fuse` package |
| `guestmount` (optional) | Browse the files of a backup in isolation |

The program is built with `CGO_ENABLED=0`. It does not need Python, `libvirt.so` or `libnbd.so`.

| Go library | Use |
| --- | --- |
| [`digitalocean/go-libvirt`](https://github.com/digitalocean/go-libvirt) | libvirt API, without CGO |
| [`digitalocean/go-nbd`](https://github.com/digitalocean/go-nbd) | NBD client with dirty bitmaps, without CGO |
| [`hanwen/go-fuse`](https://github.com/hanwen/go-fuse) | Tree of regions that Restic reads |
| [`yaml/go-yaml`](https://github.com/yaml/go-yaml) | Configuration file |
| [`wneessen/go-mail`](https://github.com/wneessen/go-mail) | Email notifications |
| [`beevik/etree`](https://github.com/beevik/etree) | Definition of the restored machine |
| [`modelcontextprotocol/go-sdk`](https://github.com/modelcontextprotocol/go-sdk) | MCP queries and actions |
| [`google/jsonschema-go`](https://github.com/google/jsonschema-go) | MCP input schemas |

## Why not virtnbdbackup

[virtnbdbackup](https://github.com/abbbi/virtnbdbackup) uses the same libvirt API and is a mature project. virtkeep
exists because it looks for something else:

- **A single program**, without a Python interpreter or its modules on the hypervisor.
- **Restic as the storage**: encryption, deduplication between machines, remote destinations and retention without a
  format of its own.
- **Independent recovery points.** Each incremental backup can be restored directly, even after earlier snapshots
  are deleted.

In the [local benchmark](docs/PERFORMANCE.md#comparación-con-virtnbdbackup) (in Spanish), virtkeep took longer
and used more CPU than virtnbdbackup on the same workload. Restic accounted for most of that CPU time.

## Documentation

These documents are in Spanish.

- [`SPEC.md`](SPEC.md): requirements and acceptance criteria.
- [`ARCHITECTURE.md`](ARCHITECTURE.md): components, flow and structure of the code.
- [`BACKUP_DESIGN.md`](BACKUP_DESIGN.md): continuous backups, checkpoints and failures.
- [`RESTIC_DESIGN.md`](RESTIC_DESIGN.md): model of regions, repositories and consolidation.
- [`RECOVERY_DESIGN.md`](RECOVERY_DESIGN.md): restoring and browsing files.
- [`docs/PERFORMANCE.md`](docs/PERFORMANCE.md): backup and recovery times, NFS tuning and the virtnbdbackup benchmark.
- [`docs/COMPATIBILITY.md`](docs/COMPATIBILITY.md): tested versions and what is left to test.
- [`ROADMAP.md`](ROADMAP.md): phases and exit criteria.

## Development

[`AGENTS.md`](AGENTS.md), in Spanish, has the rules for changing the code.

```sh
make tools   # install in bin/ the versions pinned in tools/versions.mk
make check   # static analysis, security, documents, build and tests
make fmt     # fix the format; "go fix -tags=integration ./..." applies what fix-check proposes

make tools-integration   # install rest-server in bin/
make test-integration    # real backups with a libvirt of its own; about three minutes and 3 GB of memory
make test-system         # the same ones as root, with QEMU as another user; AS_ROOT=... if sudo is not used
```

With `VIRTKEEP_GUEST_IMAGE=<qcow2 image>` they also test the restore and the start of a real guest, the freeze with a
test agent and, if `guestmount` is installed, the browsing of its files. The hypervisor needs `mkisofs`. Use an Alpine
Linux image with UEFI, cloud-init, Python 3 and the ext4 tools.

`make tools` needs Go, Python 3, Node.js and pnpm 12.
`make check` also checks the systemd units if it finds `systemd-analyze`. The
same checks run in GitHub Actions, together with CodeQL when the repository is public. The integration tests do not run
there: they need KVM, QEMU, libvirt, FUSE and Restic. `make test-system` does not touch the libvirt of the host: it uses
one of its own, with private files and devices. The tested versions are in
[`docs/COMPATIBILITY.md`](docs/COMPATIBILITY.md).

### Release packages

Run `make release VERSION=v1.0.0` at the matching commit with `dpkg-deb` installed. It creates the archive, the
Debian package and `SHA256SUMS` in a new `bin/release` directory. To keep an earlier build, choose another
output directory with `BUILD_DIR`. Publishing a GitHub release runs the checks and builds the packages from its tag.

## License

[Apache License 2.0](LICENSE).
