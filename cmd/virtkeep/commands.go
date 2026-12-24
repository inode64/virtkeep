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
	"sync"
	"uuid"

	"github.com/inode64/virtkeep/internal/config"
	"github.com/inode64/virtkeep/internal/healthchecks"
	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/job"
	"github.com/inode64/virtkeep/internal/post"
	"github.com/inode64/virtkeep/internal/recovery"
)

const restoreArguments = 2

var errMachines = errors.New("these machines were not backed up")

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

	stdout, stderr = newLockedWriter(stdout), newLockedWriter(stderr)

	// One machine that fails must not leave the others without a backup.
	failures := make([]error, len(machines))
	slots := job.NewSlots(values.Backup.Parallel, values.Backup.ParallelFull)

	var wait sync.WaitGroup

	for index, machine := range machines {
		wait.Go(func() { failures[index] = values.backUp(ctx, machine, slots, stdout, stderr) })
	}

	wait.Wait()

	return values.summarize(ctx, machines, failures)
}

// lockedWriter is shared by the backups that run at the same time.
type lockedWriter struct {
	io.Writer

	mutex sync.Mutex
}

func newLockedWriter(output io.Writer) *lockedWriter {
	return &lockedWriter{Writer: output, mutex: sync.Mutex{}}
}

func (w *lockedWriter) Write(data []byte) (int, error) {
	w.mutex.Lock()
	defer w.mutex.Unlock()

	return w.Writer.Write(data) //nolint:wrapcheck // It only adds the lock.
}

func (s *settings) summarize(ctx context.Context, machines []config.Machine, failures []error) error {
	var (
		names  []string
		failed []failure
	)

	for index, err := range failures {
		if err != nil {
			names = append(names, machines[index].Name)
			failed = append(failed, failure{machine: machines[index].Name, err: err})
		}
	}

	if len(failed) == 0 {
		return nil
	}

	return errors.Join(fmt.Errorf("%w: %s", errMachines, strings.Join(names, ", ")), s.warnFailures(ctx, failed))
}

// backUp makes the backup of a machine and reports it to its check.
func (s *settings) backUp(
	ctx context.Context, machine config.Machine, slots *job.Slots, stdout, stderr io.Writer,
) error {
	check := healthchecks.New(machine.Healthchecks, post.Sender{Transport: nil})
	run := uuid.New()
	base := slog.New(slog.NewTextHandler(io.MultiWriter(stderr, check), nil))
	logger := base.With("domain", machine.Name, "run", run)

	result, err := s.runBackup(ctx, slots, base, job.Request{
		Machine: machine.Name, Exclude: machine.Exclude, Run: run, Freeze: cmp.Or(machine.Freeze, s.Backup.Freeze),
		Started: func(ctx context.Context) {
			startErr := check.Start(ctx)
			if startErr != nil {
				logger.WarnContext(ctx, "Healthchecks does not know that the backup has started", "error", startErr)
			}
		},
	})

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

	if err != nil {
		return errors.Join(err, reportErr)
	}

	kind := "incremental"
	if result.Full {
		kind = "full"
	}

	return errors.Join(reportErr, write(stdout, "%s %s %s read=%d files=%d\n",
		machine.Name, result.SnapshotID, kind, result.Read, result.Files))
}

// runBackup uses its own connection, so that a restart of libvirt only affects one machine.
func (s *settings) runBackup(
	ctx context.Context, slots *job.Slots, logger *slog.Logger, request job.Request,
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
		Timeout:        s.Backup.Timeout,
		Slots:          slots,
	}

	result, err := backup.Run(ctx, request)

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
