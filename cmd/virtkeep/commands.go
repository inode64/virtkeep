package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime/debug"
	"time"

	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/job"
	"github.com/inode64/virtkeep/internal/recovery"
	"github.com/inode64/virtkeep/internal/region"
	"github.com/inode64/virtkeep/internal/restic"
)

const (
	backupArguments  = 1
	restoreArguments = 2

	defaultTimeout        = 24 * time.Hour
	defaultReserve uint64 = 1 << 30
)

var errTimeout = errors.New("the backup took longer than the configured limit")

func versionCommand(stdout io.Writer) error {
	version := "unknown"
	if info, found := debug.ReadBuildInfo(); found {
		version = info.Main.Version
	}

	return write(stdout, "virtkeep %s\n", version)
}

func backupCommand(ctx context.Context, arguments []string, stdout, stderr io.Writer) error {
	var common options

	flags := flag.NewFlagSet("backup", flag.ContinueOnError)
	common.register(flags)

	regionSize := flags.Uint64("region-size", region.DefaultSize, "bytes of each stored region")
	timeout := flags.Duration("timeout", defaultTimeout, "abandon the backup after this time")
	reserve := flags.Uint64("scratch-reserve", defaultReserve,
		"abandon the backup when the working directory has less free bytes than this")

	err := parse(flags, arguments, stderr, backupArguments)
	if err != nil {
		return err
	}

	if *regionSize == 0 || *timeout <= 0 {
		return fmt.Errorf("%w: region-size and timeout must be positive", errUsage)
	}

	host, err := os.Hostname()
	if err != nil {
		return fmt.Errorf("get the host name: %w", err)
	}

	client, err := hypervisor.Connect(common.socket, common.uri, common.tpm)
	if err != nil {
		return fmt.Errorf("backup: %w", err)
	}

	backup := job.Backup{
		Hypervisor: client,
		Repository: restic.New(common.restic, os.Environ()),
		Logger:     slog.New(slog.NewTextHandler(stderr, nil)),
		Directory:  common.directory,
		Host:       host,
		RegionSize: *regionSize, ScratchReserve: *reserve,
	}

	// Restic insists for a long time when a remote repository disappears.
	ctx, cancel := context.WithTimeoutCause(ctx, *timeout, errTimeout)
	defer cancel()

	result, err := backup.Run(ctx, flags.Arg(0))

	err = errors.Join(err, client.Close())
	if err != nil {
		return fmt.Errorf("backup of %s: %w", flags.Arg(0), err)
	}

	kind := "incremental"
	if result.Full {
		kind = "full"
	}

	return write(stdout, "%s %s read=%d files=%d\n", result.SnapshotID, kind, result.Read, result.Files)
}

func restoreCommand(ctx context.Context, arguments []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("restore", flag.ContinueOnError)
	command := flags.String("restic", "restic", "restic command")
	disk := flags.String("disk", "", "restore only this disk, to a new raw image")

	err := parse(flags, arguments, stderr, restoreArguments)
	if err != nil {
		return err
	}

	snapshot, destination := flags.Arg(0), flags.Arg(1)
	repository := restic.New(*command, os.Environ())

	if *disk == "" {
		err = recovery.Machine(ctx, repository, snapshot, destination)
	} else {
		err = recovery.Disk(ctx, repository, snapshot, *disk, destination)
	}

	if err != nil {
		return fmt.Errorf("restore %s: %w", snapshot, err)
	}

	return write(stdout, "%s\n", destination)
}

func doctorCommand(ctx context.Context, arguments []string, stdout, stderr io.Writer) error {
	var common options

	flags := flag.NewFlagSet("doctor", flag.ContinueOnError)
	common.register(flags)

	err := parse(flags, arguments, stderr, 0)
	if err != nil {
		return err
	}

	checks := []struct {
		check func() (string, error)
		name  string
	}{
		{name: "libvirt", check: func() (string, error) { return checkLibvirt(ctx, common) }},
		{name: "restic", check: func() (string, error) {
			version, resticErr := restic.New(common.restic, os.Environ()).Version(ctx)
			if resticErr != nil {
				return "", fmt.Errorf("run restic: %w", resticErr)
			}

			return version, nil
		}},
		{name: "fuse", check: checkFUSE},
	}

	var failures []error

	for _, item := range checks {
		detail, checkErr := item.check()
		state := "ok"

		if checkErr != nil {
			state, detail = "FAIL", checkErr.Error()
			failures = append(failures, fmt.Errorf("%s: %w", item.name, checkErr))
		}

		failures = append(failures, write(stdout, "%-8s %-4s %s\n", item.name, state, detail))
	}

	return errors.Join(failures...)
}

func checkLibvirt(ctx context.Context, common options) (string, error) {
	client, err := hypervisor.Connect(common.socket, common.uri, common.tpm)
	if err != nil {
		return "", fmt.Errorf("connect: %w", err)
	}

	library, emulator, err := client.Versions(ctx)

	err = errors.Join(err, client.Close())
	if err != nil {
		return "", fmt.Errorf("get the versions: %w", err)
	}

	return fmt.Sprintf("libvirt %s, QEMU %s", library, emulator), nil
}

func checkFUSE() (string, error) {
	const device = "/dev/fuse"

	file, err := os.OpenFile(device, os.O_RDWR, 0)
	if err != nil {
		return "", fmt.Errorf("open the device: %w", err)
	}

	err = file.Close()
	if err != nil {
		return "", fmt.Errorf("close the device: %w", err)
	}

	return device, nil
}

func write(output io.Writer, format string, values ...any) error {
	_, err := fmt.Fprintf(output, format, values...)
	if err != nil {
		return fmt.Errorf("write the result: %w", err)
	}

	return nil
}
