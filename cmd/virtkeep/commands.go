package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime/debug"
	"strings"
	"uuid"

	"github.com/inode64/virtkeep/internal/config"
	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/job"
	"github.com/inode64/virtkeep/internal/recovery"
)

const restoreArguments = 2

var (
	errTimeout  = errors.New("the backup took longer than the configured limit")
	errMachines = errors.New("these machines were not backed up")
)

func versionCommand(stdout io.Writer) error {
	version := "unknown"
	if info, found := debug.ReadBuildInfo(); found {
		version = info.Main.Version
	}

	return write(stdout, "virtkeep %s\n", version)
}

func backupCommand(ctx context.Context, arguments []string, stdout, stderr io.Writer) error {
	values := newSettings("backup", stderr)
	values.addLibvirt()
	values.addBackup()

	err := values.parse(arguments)
	if err != nil {
		return err
	}

	machines := values.Machines
	if values.flags.NArg() != 0 {
		machines = nil
		for _, name := range values.flags.Args() {
			machines = append(machines, values.Machine(name))
		}
	}

	if len(machines) == 0 {
		return fmt.Errorf("%w: name a machine, or list them in the configuration file", errUsage)
	}

	logger := slog.New(slog.NewTextHandler(stderr, nil))

	var failed []string

	// One machine that fails must not leave the others without a backup.
	for _, machine := range machines {
		run := uuid.New()

		result, runErr := backupMachine(ctx, values, machine, run, logger)
		if runErr != nil {
			logger.ErrorContext(ctx, "the backup failed", "domain", machine.Name, "run", run, "error", runErr)
			failed = append(failed, machine.Name)

			continue
		}

		kind := "incremental"
		if result.Full {
			kind = "full"
		}

		err = errors.Join(err, write(stdout, "%s %s %s read=%d files=%d\n",
			machine.Name, result.SnapshotID, kind, result.Read, result.Files))
	}

	if len(failed) != 0 {
		err = errors.Join(err, fmt.Errorf("%w: %s", errMachines, strings.Join(failed, ", ")))
	}

	return err
}

// backupMachine uses its own connection, so that a restart of libvirt only affects one machine.
func backupMachine(
	ctx context.Context, values *settings, machine config.Machine, run uuid.UUID, logger *slog.Logger,
) (job.Result, error) {
	host, err := os.Hostname()
	if err != nil {
		return job.Result{}, fmt.Errorf("get the host name: %w", err)
	}

	client, err := values.connect()
	if err != nil {
		return job.Result{}, err
	}

	backup := job.Backup{
		Hypervisor:     client,
		Repository:     values.repository(),
		Logger:         logger,
		Directory:      values.Backup.Directory,
		Host:           host,
		RegionSize:     uint64(values.Backup.RegionSize),
		ScratchReserve: uint64(values.Backup.ScratchReserve),
	}

	// Restic insists for a long time when a remote repository disappears.
	ctx, cancel := context.WithTimeoutCause(ctx, values.Backup.Timeout, errTimeout)
	defer cancel()

	result, err := backup.Run(ctx, job.Request{Machine: machine.Name, Exclude: machine.Exclude, Run: run})

	err = errors.Join(err, client.Close())
	if err != nil {
		return job.Result{}, fmt.Errorf("back up the machine: %w", err)
	}

	return result, nil
}

func (s *settings) connect() (*hypervisor.Client, error) {
	client, err := hypervisor.Connect(s.Libvirt.Socket, s.Libvirt.URI, s.Libvirt.TPMDirectory)
	if err != nil {
		return nil, fmt.Errorf("connect to libvirt: %w", err)
	}

	return client, nil
}

func restoreCommand(ctx context.Context, arguments []string, stdout, stderr io.Writer) error {
	values := newSettings("restore", stderr)
	disk := values.flags.String("disk", "", "restore only the disk with this `name`, to a new raw image")

	err := values.parse(arguments)
	if err != nil {
		return err
	}

	err = values.needArguments(restoreArguments)
	if err != nil {
		return err
	}

	snapshot, destination := values.flags.Arg(0), values.flags.Arg(1)

	if *disk == "" {
		err = recovery.Machine(ctx, values.repository(), snapshot, destination)
	} else {
		err = recovery.Disk(ctx, values.repository(), snapshot, *disk, destination)
	}

	if err != nil {
		return fmt.Errorf("restore %s: %w", snapshot, err)
	}

	return write(stdout, "%s\n", destination)
}

func write(output io.Writer, format string, values ...any) error {
	_, err := fmt.Fprintf(output, format, values...)
	if err != nil {
		return fmt.Errorf("write the result: %w", err)
	}

	return nil
}
