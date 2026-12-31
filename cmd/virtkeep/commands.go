package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/inode64/virtkeep/internal/catalog"
	"github.com/inode64/virtkeep/internal/config"
	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/job"
	"github.com/inode64/virtkeep/internal/recovery"
)

const restoreArguments = 2

// machinesError only names the machines, because the log has the reasons. An assistant does not see the log.
type machinesError struct {
	reasons error
	names   []string
}

func (e *machinesError) Error() string {
	return "these machines were not backed up: " + strings.Join(e.names, ", ")
}

func versionCommand(stdout io.Writer) error {
	return write(stdout, "virtkeep %s\n", buildVersion())
}

// version comes from "make build VERSION=...". Without it, Go knows the version of the module or the commit.
var version string

func buildVersion() string {
	if version != "" {
		return version
	}

	info, found := debug.ReadBuildInfo()
	if !found {
		return "unknown"
	}

	return info.Main.Version
}

func backupCommand(ctx context.Context, arguments []string, stdout, stderr io.Writer) error {
	values := newSettings(backupName, stderr)
	values.addLibvirt()
	values.addBackup()
	simulate := values.flags.Bool("dry-run", false, "show the expected backup and why, without starting it")

	err := values.parse(arguments)
	if err != nil {
		return err
	}

	machines, err := values.backupMachines(ctx)
	if err != nil {
		return err
	}

	err = values.pin(ctx)
	if err != nil {
		if *simulate {
			return err
		}

		return values.reportMissingMedium(ctx, machines, stderr, err)
	}
	defer values.release()

	if *simulate {
		return values.preview(ctx, machines, stdout)
	}

	stdout, stderr = newLockedWriter(stdout), newLockedWriter(stderr)

	// One machine that fails must not leave the others without a backup.
	failures := make([]error, len(machines))
	outputs := make([]error, len(machines))
	slots := job.NewSlots(values.Backup.Parallel, values.Backup.ParallelFull)

	inOrder(len(machines), func(index int, entered func()) {
		machine := machines[index]

		result, err := values.backUp(ctx, machine, slots, entered, stderr)
		if err != nil {
			failures[index] = err

			return
		}

		// Without anybody to read it, the backup is stored just the same.
		outputs[index] = write(stdout, "%s %s %s read=%d files=%d\n",
			machine.Name, result.SnapshotID, readKind(result.Full), result.Read, result.Files)
	})

	return errors.Join(values.summarize(ctx, machines, failures), errors.Join(outputs...))
}

// inOrder works on all the machines at the same time, but each one only begins when the one before has its turn.
// Otherwise they would take their turns in any order.
func inOrder(count int, work func(index int, entered func())) {
	var wait sync.WaitGroup

	for index := range count {
		turn := make(chan struct{})
		entered := sync.OnceFunc(func() { close(turn) })

		wait.Go(func() {
			defer entered()

			work(index, entered)
		})

		<-turn
	}

	wait.Wait()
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
		names   []string
		reasons []error
	)

	for index, err := range failures {
		if err != nil {
			name := machines[index].Name
			names = append(names, name)
			reasons = append(reasons, fmt.Errorf("%s: %w", name, err))
		}
	}

	if len(reasons) == 0 {
		return nil
	}

	return errors.Join(&machinesError{names: names, reasons: errors.Join(reasons...)}, s.warnFailures(ctx, reasons))
}

// backUp makes the backup of a machine and reports it to its check.
func (s *settings) backUp(
	ctx context.Context, machine config.Machine, slots *job.Slots, entered func(), stderr io.Writer,
) (job.Result, error) {
	reports := newReporter(machine.Healthchecks, stderr, slog.String("domain", machine.Name))

	result, err := s.runBackup(ctx, machine, slots, entered, reports)
	// If it failed before its turn, the next machine does not have to wait for the report.
	entered()

	return result, reports.finish(ctx, err)
}

// runBackup uses its own connection, so that a restart of libvirt only affects one machine.
func (s *settings) runBackup(
	ctx context.Context, machine config.Machine, slots *job.Slots, entered func(), reports *reporter,
) (job.Result, error) {
	started := time.Now()

	host, err := hostName()
	if err != nil {
		return job.Result{}, err
	}

	client, err := s.connect()
	if err != nil {
		return job.Result{}, err
	}

	backup := s.newBackup(client, host, machine, slots, reports.base)
	if backup.RepositoryID != "" {
		reports.logger.InfoContext(ctx, "selected rotating repository", "repository_id", backup.RepositoryID)
	}

	reports.logger.InfoContext(ctx, "starting the backup", "region_size", config.Size(backup.RegionSize),
		"staging", s.stagingDescription(machine, backup))

	result, err := backup.Run(ctx, job.Request{
		Machine: machine.Name, Disks: machine.Disks, Run: reports.run, Started: reports.start,
		Entered: func() {
			started = time.Now()

			entered()
		},
		Freeze: cmp.Or(machine.Freeze, s.Backup.Freeze), PoweredOff: s.poweredOff(machine), Compare: s.compare,
	})

	disconnect(ctx, client, reports.base)
	reports.logger.InfoContext(ctx, "the backup attempt ended", "elapsed", time.Since(started).Round(time.Millisecond))

	if err != nil {
		return job.Result{}, fmt.Errorf("back up the machine: %w", err)
	}

	return result, nil
}

// poweredOff returns the policy that backup applies to a machine, and that doctor and the previews have to foresee.
func (s *settings) poweredOff(machine config.Machine) job.PoweredOff {
	return cmp.Or(machine.PoweredOff, s.Backup.PoweredOff)
}

// Only the capture can tell if all the changes fit.
func (s *settings) stagingDescription(machine config.Machine, backup *job.Backup) string {
	mode := cmp.Or(machine.Staging, s.Backup.Staging)
	if mode != job.StagingAuto {
		return string(mode)
	}

	if backup.Staging == job.StagingNever {
		return "auto (local, direct)"
	}

	return fmt.Sprintf("auto (up to %s if space permits)", config.Size(backup.StagingLimit))
}

// disconnect only warns, because libvirt can restart at the last moment and that does not change what is already done.
func disconnect(ctx context.Context, client *hypervisor.Client, logger *slog.Logger) {
	err := client.Close()
	if err != nil {
		logger.WarnContext(ctx, "the connection was lost at the end", "error", err)
	}
}

func (s *settings) newBackup(
	client *hypervisor.Client, host string, machine config.Machine, slots *job.Slots, logger *slog.Logger,
) *job.Backup {
	repository := openShared(s.Restic)

	staging := cmp.Or(machine.Staging, s.Backup.Staging)
	if staging == job.StagingAuto && repository.Local() {
		// The repository does not hold the machine, and both copies would compete for the disks.
		staging = job.StagingNever
	}

	var retire []string
	if rotation := s.Restic.Rotation; rotation != nil {
		retire = rotation.Retire
	}

	return &job.Backup{
		Retire:         retire,
		RepositoryID:   s.repositoryID(),
		Hypervisor:     client,
		Repository:     repository,
		Logger:         logger,
		Directory:      s.Backup.Directory,
		Host:           host,
		RegionSize:     uint64(*cmp.Or(machine.RegionSize, &s.Backup.RegionSize)),
		ScratchReserve: uint64(s.Backup.ScratchReserve),
		Staging:        staging,
		StagingLimit:   uint64(s.Backup.StagingLimit),
		Timeout:        s.Backup.Timeout,
		CompareEvery:   s.Backup.CompareEvery,
		FreezeEvery:    *cmp.Or(machine.FreezeEvery, &s.Backup.FreezeEvery),
		Hooks:          machine.Hooks.Effective(s.Backup.Hooks),
		Slots:          slots,
	}
}

func (s *settings) connect() (*hypervisor.Client, error) {
	client, err := hypervisor.Connect(s.Libvirt.Socket, s.Libvirt.URI, s.Libvirt.TPMDirectory)
	if err != nil {
		return nil, fmt.Errorf("connect to libvirt: %w", err)
	}

	return client, nil
}

func restoreCommand(ctx context.Context, arguments []string, stdout, stderr io.Writer) error {
	values := newSettings(restoreCommandName, stderr)
	selection := values.addSelection()
	values.addSecondary()
	values.addLibvirt()
	format := values.addText("format",
		"`format` of the images, qcow2 or raw (default qcow2 for a machine and raw for its disks)")
	name := values.addText("name", "give the machine this `name`, and a new UUID and MAC addresses")
	define := values.flags.Bool("define", false, "define the restored machine in libvirt, without starting it")
	metaOnly := values.flags.Bool("meta-only", false,
		"restore only the metadata (domain XML, manifest, NVRAM and TPM), without disks")
	simulate := values.flags.Bool("dry-run", false,
		"estimate restored size and destination free space without writing files")
	disks := values.addList("disk",
		"restore only the disk with this `name`, to a new image; repeat it to write several disks to a new directory")

	err := values.parseExactly(restoreArguments, arguments)
	if err != nil {
		return err
	}

	err = validateRestoreOptions(*format, *name, *define, *metaOnly, *disks, selection.AllowIncomplete)
	if err != nil {
		return err
	}

	before, err := selection.cutoff()
	if err != nil {
		return err
	}

	defer values.release()

	point, err := values.recoveryPoint(ctx, before, selection)
	if err != nil {
		return err
	}

	destination := values.flags.Arg(1)
	if *simulate {
		return values.previewRestore(
			ctx, point, destination, *format, *disks, *metaOnly, selection.AllowIncomplete, stdout,
		)
	}

	return values.executeRestore(
		ctx, point, destination, *format, *name, *define, *metaOnly, selection.AllowIncomplete, *disks, stdout, stderr,
	)
}

func (s *settings) executeRestore(
	ctx context.Context,
	point catalog.Point,
	destination, format, name string,
	define, metaOnly, allowIncomplete bool,
	disks []string,
	stdout, stderr io.Writer,
) error {
	logger := slog.New(slog.NewTextHandler(stderr, nil))

	repository, _, err := s.prepareRecovery(ctx, logger, point, allowIncomplete, disks)
	if err != nil {
		return err
	}

	if len(disks) != 0 {
		err = restoreDisks(ctx, repository, recovery.DisksRequest{
			Snapshot: point.Snapshot, Disks: disks, Directory: destination, Format: cmp.Or(format, recovery.FormatRaw),
		})
	} else {
		err = s.restoreMachine(ctx, repository, recovery.MachineRequest{
			Snapshot: point.Snapshot, Directory: destination, Format: cmp.Or(format, recovery.FormatQCOW2), Name: name,
		}, define, metaOnly, logger)
	}

	if err != nil {
		return fmt.Errorf("restore %s: %w", point.Snapshot, err)
	}

	return write(stdout, "%s\n", destination)
}

func validateRestoreOptions(format, name string, define, metaOnly bool, disks []string, allowIncomplete bool) error {
	switch {
	case format != "" && format != recovery.FormatRaw && format != recovery.FormatQCOW2:
		return fmt.Errorf("%w: the format must be qcow2 or raw", errUsage)
	case allowIncomplete && len(disks) == 0:
		return fmt.Errorf("%w: -allow-incomplete requires -disk and cannot restore a whole machine", errUsage)
	case metaOnly && len(disks) != 0:
		return fmt.Errorf("%w: -meta-only cannot be combined with -disk", errUsage)
	case metaOnly && define:
		return fmt.Errorf("%w: -meta-only cannot be combined with -define", errUsage)
	case len(disks) != 0 && (name != "" || define):
		return fmt.Errorf("%w: -name and -define are for a whole machine", errUsage)
	default:
		return nil
	}
}

// restoreDisks writes a single disk to the destination itself, and several to a directory.
func restoreDisks(ctx context.Context, repository recovery.Repository, request recovery.DisksRequest) error {
	var err error

	if len(request.Disks) == 1 {
		err = recovery.Disk(ctx, repository, recovery.DiskRequest{
			Snapshot: request.Snapshot, Disk: request.Disks[0], Destination: request.Directory, Format: request.Format,
		})
	} else {
		err = recovery.Disks(ctx, repository, request)
	}

	if err != nil {
		return fmt.Errorf("write the disks: %w", err)
	}

	return nil
}

func (s *settings) restoreMachine(
	ctx context.Context,
	repository recovery.Repository,
	request recovery.MachineRequest,
	define, metaOnly bool,
	logger *slog.Logger,
) error {
	var (
		restored recovery.Restored
		err      error
	)

	if metaOnly {
		restored, err = recovery.Metadata(ctx, repository, request)
	} else {
		restored, err = recovery.Machine(ctx, repository, request)
	}

	if err != nil {
		return fmt.Errorf("write the machine: %w", err)
	}

	const (
		incomplete = "the restored machine does not have a part of the original"
		unattached = "virsh define alone will not install the restored TPM state. " +
			"Install it before starting the VM or restore with -define"
	)

	for _, part := range restored.Missing {
		logger.WarnContext(ctx, incomplete, "part", part)
		s.tellAssistant(incomplete + ": " + part)
	}

	if define {
		err = s.define(ctx, restored, logger)
	}

	if restored.ImplicitTPM && (!define || err != nil) {
		logger.WarnContext(ctx, unattached, "directory", restored.TPM)
		s.tellAssistant(unattached + ": " + restored.TPM)
	}

	if err != nil {
		// What took long is done, and the definition can be used by hand.
		return fmt.Errorf("the files are in %s, but the machine is not defined: %w", request.Directory, err)
	}

	return nil
}

func (s *settings) define(ctx context.Context, restored recovery.Restored, logger *slog.Logger) error {
	client, err := s.connect()
	if err != nil {
		return err
	}

	err = client.Define(ctx, restored.Definition, restored.TPM)

	disconnect(ctx, client, logger)

	return err
}

func write(output io.Writer, format string, values ...any) error {
	_, err := fmt.Fprintf(output, format, values...)
	if err != nil {
		return fmt.Errorf("write the result: %w", err)
	}

	return nil
}
