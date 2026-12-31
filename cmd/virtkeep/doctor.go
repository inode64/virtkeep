package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/inode64/virtkeep/internal/config"
	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/job"
	"github.com/inode64/virtkeep/internal/restic"
	"github.com/inode64/virtkeep/internal/workdir"
)

type check struct {
	run  func(ctx context.Context) (string, error)
	name string
}

func doctorCommand(ctx context.Context, arguments []string, stdout, stderr io.Writer) error {
	values := newSettings(doctorName, stderr)
	values.addLibvirt()
	warn := values.flags.Bool("notify", false, "send a test message through every notifier")

	err := values.parseExactly(0, arguments)
	if err != nil {
		return err
	}

	checks := []check{
		{name: "config", run: func(context.Context) (string, error) {
			return cmp.Or(values.file, "no file, using the default values and the environment"), nil
		}},
		{name: "libvirt", run: values.checkLibvirt},
		{name: "restic", run: values.checkRestic},
		{name: "repository", run: values.checkPrimary},
		{name: "scratch", run: func(context.Context) (string, error) {
			return values.checkScratch(values.Backup.Directory)
		}},
		{name: "fuse", run: checkFUSE},
		{name: "qemu-img", run: checkConverter},
	}
	for _, name := range values.SecondaryNames() {
		checks = append(checks, check{name: "secondary " + name, run: func(ctx context.Context) (string, error) {
			secondary, _ := values.Secondary(name)

			return checkRepository(ctx, openRepository(secondary))
		}})
	}

	for _, machine := range values.doctorMachines(ctx) {
		checks = append(checks, check{name: "machine " + machine.Name, run: func(ctx context.Context) (string, error) {
			return values.checkMachine(ctx, machine)
		}})
	}

	if *warn {
		checks = append(checks, check{name: "notifiers", run: values.checkNotifiers})
	}

	var failures []error

	for _, item := range checks {
		detail, checkErr := item.run(ctx)
		state := "ok"

		if checkErr != nil {
			state, detail = "FAIL", checkErr.Error()
			failures = append(failures, fmt.Errorf("%s: %w", item.name, checkErr))
		}

		failures = append(failures, write(stdout, "%-4s %s: %s\n", state, item.name, detail))
	}

	return errors.Join(failures...)
}

func (s *settings) checkLibvirt(ctx context.Context) (string, error) {
	client, err := s.connect()
	if err != nil {
		return "", err
	}

	library, emulator, err := client.Versions(ctx)
	if err == nil && len(s.Machines) != 0 && s.Discover == nil {
		_, err = s.inventory(ctx, client, s.flags.Output())
	}

	err = errors.Join(err, client.Close())
	if err != nil {
		return "", fmt.Errorf("get the versions: %w", err)
	}

	return fmt.Sprintf("libvirt %s, QEMU %s", library, emulator), nil
}

func (s *settings) checkRestic(ctx context.Context) (string, error) {
	version, err := s.repository().Version(ctx)
	if err != nil {
		return "", fmt.Errorf("run the command: %w", err)
	}

	return version, nil
}

func (s *settings) checkPrimary(ctx context.Context) (string, error) {
	err := s.pin(ctx)
	if err != nil {
		return "", err
	}
	defer s.release()

	detail, err := checkRepository(ctx, s.repository())
	if id := s.repositoryID(); id != "" {
		detail += " (repository " + id + ")"
	}

	return detail, err
}

func checkRepository(ctx context.Context, repository *restic.Repository) (string, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, repositoryLimit, errNoAnswer)
	defer cancel()

	// It takes the lock when it can, because that also proves that the repository can be written.
	err := repository.Check(ctx)
	if restic.Locked(err) {
		return "it exists and the password is right, but it is locked: " + oneLine(err), nil
	}

	if err != nil {
		return "", fmt.Errorf("open it: %w", errors.Join(context.Cause(ctx), err))
	}

	return "it exists and the password is right", nil
}

// inspectMachine also inspects a powered-off machine without starting it.
func (s *settings) inspectMachine(
	ctx context.Context, client *hypervisor.Client, machine config.Machine,
) (hypervisor.Domain, bool, error) {
	domain, err := client.Domain(ctx, machine.Name, machine.Disks)

	off := errors.Is(err, hypervisor.ErrInactive) && s.poweredOff(machine) == job.PoweredOffStart
	if off {
		domain, err = client.Startable(ctx, machine.Name, machine.Disks)
	}

	return domain, off, err
}

// checkMachine proves that the machine can be backed up as it is configured.
func (s *settings) checkMachine(ctx context.Context, machine config.Machine) (string, error) {
	client, err := s.connect()
	if err != nil {
		return "", err
	}

	domain, off, err := s.inspectMachine(ctx, client, machine)

	err = errors.Join(err, client.Close())
	if err != nil {
		return "", fmt.Errorf("inspect it: %w", err)
	}

	if !off {
		err = s.checkAccess(ctx, domain)
		if err != nil {
			return "", err
		}
	}

	parts := append([]string{"disks " + strings.Join(domain.Disks, ", ")}, domain.Omitted...)
	report := strings.Join(parts, "; without ")

	if len(domain.Whole) != 0 {
		report += "; every backup reads whole " + strings.Join(domain.Whole, ", ")
	}

	if off {
		report += "; it is off, and it will be started in pause during the backup"
	}

	err = machine.Hooks.Effective(s.Backup.Hooks).Check()
	if err != nil {
		return "", err
	}

	scratch, err := s.checkScratch(filepath.Join(s.Backup.Directory, domain.UUID.String(), workdir.Scratch))
	if err != nil {
		return "", err
	}

	return report + "; scratch " + scratch, nil
}

func (s *settings) checkAccess(ctx context.Context, domain hypervisor.Domain) error {
	var access error

	if owner := domain.Owner; owner != nil {
		access = workdir.CheckTraversal(s.Backup.Directory, owner.UID, owner.GID)
	}

	return errors.Join(access, s.checkAppArmor(ctx, domain), job.CheckState(ctx, domain))
}

func (s *settings) checkScratch(directory string) (string, error) {
	mount, free, err := workdir.Inspect(directory)
	if err != nil {
		return "", err
	}

	report := fmt.Sprintf(
		"%s on %s, %s free, %s reserved",
		directory,
		mount,
		config.Size(free),
		s.Backup.ScratchReserve,
	)
	if free < uint64(s.Backup.ScratchReserve) {
		return "", fmt.Errorf("%w: %s", job.ErrSpace, report)
	}

	return report, nil
}

func (s *settings) checkNotifiers(ctx context.Context) (string, error) {
	err := s.warn(ctx, eventTest, "test message", "The notifiers work.")
	if err != nil {
		return "", err
	}

	return fmt.Sprintf("%d messages sent", len(s.Notifiers)), nil
}

// checkConverter looks for what only a restore needs, so that nobody misses it on that day.
func checkConverter(ctx context.Context) (string, error) {
	output, err := exec.CommandContext(ctx, "qemu-img", "--version").Output()
	if err != nil {
		return "", fmt.Errorf("run the program that writes the qcow2 images of a restore: %w", err)
	}

	version, _, _ := strings.Cut(string(output), "\n")

	return version, nil
}

func checkFUSE(context.Context) (string, error) {
	const device = "/dev/fuse"

	program, err := exec.LookPath("fusermount3")
	if err != nil {
		return "", fmt.Errorf("find the program that mounts the files: %w", err)
	}

	file, err := os.OpenFile(device, os.O_RDWR, 0)
	if err != nil {
		return "", fmt.Errorf("open the device: %w", err)
	}

	err = file.Close()
	if err != nil {
		return "", fmt.Errorf("close the device: %w", err)
	}

	return device + ", " + program, nil
}
