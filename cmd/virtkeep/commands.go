package main

import (
	"cmp"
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
	"github.com/inode64/virtkeep/internal/healthchecks"
	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/job"
	"github.com/inode64/virtkeep/internal/post"
	"github.com/inode64/virtkeep/internal/recovery"
)

const restoreArguments = 2

var (
	errTimeout  = errors.New("the backup took longer than the configured limit")
	errMachines = errors.New("these machines were not backed up")
)

func versionCommand(stdout io.Writer) error {
	return write(stdout, "virtkeep %s\n", buildVersion())
}

func buildVersion() string {
	info, found := debug.ReadBuildInfo()
	if !found {
		return "unknown"
	}

	return info.Main.Version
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

	var (
		names  []string
		failed []failure
	)

	// One machine that fails must not leave the others without a backup.
	for _, machine := range machines {
		result, runErr := values.backUp(ctx, machine, stderr)
		if runErr != nil {
			names = append(names, machine.Name)
			failed = append(failed, failure{machine: machine.Name, err: runErr})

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
		err = errors.Join(err, fmt.Errorf("%w: %s", errMachines, strings.Join(names, ", ")),
			values.warnFailures(ctx, failed))
	}

	return err
}

// backUp copies a machine and reports it to its check. A check that does not hear about a good backup will raise an
// alarm, so that is a failure too.
func (s *settings) backUp(ctx context.Context, machine config.Machine, stderr io.Writer) (job.Result, error) {
	check := healthchecks.New(machine.Healthchecks, post.Sender{Transport: nil})
	run := uuid.New()
	base := slog.New(slog.NewTextHandler(io.MultiWriter(stderr, check), nil))
	logger := base.With("domain", machine.Name, "run", run)

	err := check.Start(ctx)
	if err != nil {
		logger.WarnContext(ctx, "Healthchecks does not know that the backup has started", "error", err)
	}

	result, err := s.runBackup(ctx, machine, run, base)

	// The report is needed most when the program is being stopped.
	ctx = context.WithoutCancel(ctx)

	var reportErr error

	switch {
	case err == nil:
		reportErr = check.Succeed(ctx)
	case errors.Is(err, job.ErrBusy):
		// The backup that is running will send its own report.
		logger.WarnContext(ctx, "the backup was skipped", "error", err)

		reportErr = check.Skip(ctx)
	default:
		logger.ErrorContext(ctx, "the backup failed", "error", err)

		reportErr = check.Fail(ctx)
	}

	if reportErr != nil {
		logger.ErrorContext(ctx, "Healthchecks does not know the result", "error", reportErr)
	}

	return result, errors.Join(err, reportErr)
}

// runBackup uses its own connection, so that a restart of libvirt only affects one machine.
func (s *settings) runBackup(
	ctx context.Context, machine config.Machine, run uuid.UUID, logger *slog.Logger,
) (job.Result, error) {
	host, err := os.Hostname()
	if err != nil {
		return job.Result{}, fmt.Errorf("get the host name: %w", err)
	}

	client, err := s.connect()
	if err != nil {
		return job.Result{}, err
	}

	backup := job.Backup{
		Hypervisor:     client,
		Repository:     s.repository(),
		Logger:         logger,
		Directory:      s.Backup.Directory,
		Host:           host,
		RegionSize:     uint64(s.Backup.RegionSize),
		ScratchReserve: uint64(s.Backup.ScratchReserve),
		Staging:        s.Backup.Staging,
		StagingLimit:   uint64(s.Backup.StagingLimit),
	}

	// Restic insists for a long time when a remote repository disappears.
	ctx, cancel := context.WithTimeoutCause(ctx, s.Backup.Timeout, errTimeout)
	defer cancel()

	result, err := backup.Run(ctx, job.Request{
		Machine: machine.Name, Exclude: machine.Exclude, Run: run, Freeze: cmp.Or(machine.Freeze, s.Backup.Freeze),
	})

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
	values.addLibvirt()
	disk := values.flags.String("disk", "", "restore only the disk with this `name`, to a new image")
	format := values.flags.String("format", "",
		"`format` of the images, qcow2 or raw (default qcow2 for a machine and raw for a disk)")
	name := values.flags.String("name", "", "give the machine this `name`, and a new UUID and MAC addresses")
	define := values.flags.Bool("define", false, "define the restored machine in libvirt, without starting it")

	err := values.parse(arguments)
	if err != nil {
		return err
	}

	err = values.needArguments(restoreArguments)
	if err != nil {
		return err
	}

	snapshot, destination := values.flags.Arg(0), values.flags.Arg(1)

	switch {
	case *format != "" && *format != recovery.FormatRaw && *format != recovery.FormatQCOW2:
		return fmt.Errorf("%w: the format must be qcow2 or raw", errUsage)
	case *disk != "" && (*name != "" || *define):
		return fmt.Errorf("%w: -name and -define are for a whole machine", errUsage)
	case *disk != "":
		err = recovery.Disk(ctx, values.repository(), recovery.DiskRequest{
			Snapshot: snapshot, Disk: *disk, Destination: destination, Format: cmp.Or(*format, recovery.FormatRaw),
		})
	default:
		err = values.restoreMachine(ctx, recovery.MachineRequest{
			Snapshot: snapshot, Directory: destination, Format: cmp.Or(*format, recovery.FormatQCOW2), Name: *name,
		}, *define, stderr)
	}

	if err != nil {
		return fmt.Errorf("restore %s: %w", snapshot, err)
	}

	return write(stdout, "%s\n", destination)
}

func (s *settings) restoreMachine(
	ctx context.Context, request recovery.MachineRequest, define bool, stderr io.Writer,
) error {
	restored, err := recovery.Machine(ctx, s.repository(), request)
	if err != nil {
		return fmt.Errorf("write the machine: %w", err)
	}

	logger := slog.New(slog.NewTextHandler(stderr, nil))
	for _, part := range restored.Missing {
		logger.WarnContext(ctx, "the restored machine does not have a part of the original", "part", part)
	}

	if !define {
		return nil
	}

	client, err := s.connect()
	if err != nil {
		return err
	}

	err = errors.Join(client.Define(ctx, restored.Definition, restored.TPM), client.Close())
	if err != nil {
		// What took long is done, and the definition can be used by hand.
		return fmt.Errorf("the files are in %s, but the machine is not defined: %w", request.Directory, err)
	}

	return nil
}

func write(output io.Writer, format string, values ...any) error {
	_, err := fmt.Fprintf(output, format, values...)
	if err != nil {
		return fmt.Errorf("write the result: %w", err)
	}

	return nil
}
