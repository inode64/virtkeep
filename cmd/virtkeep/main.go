// Command virtkeep backs up QEMU/KVM virtual machines to Restic.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
)

const (
	exitFailure = 1
	exitUsage   = 2

	usage = `Usage: virtkeep COMMAND [OPTIONS]

Commands:
  backup DOMAIN                    make a full or an incremental backup
  restore SNAPSHOT DESTINATION     write a machine to a new directory, or one disk to a new image
  doctor                           check libvirt, FUSE and restic
  version                          show the version

Restic takes the repository and the password from its own environment variables,
such as RESTIC_REPOSITORY and RESTIC_PASSWORD_FILE.
Run "virtkeep COMMAND -h" to see the options of a command.
`
)

var errUsage = errors.New("invalid arguments")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)

	stop()
	os.Exit(code)
}

func run(ctx context.Context, arguments []string, stdout, stderr io.Writer) int {
	err := dispatch(ctx, arguments, stdout, stderr)

	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, errUsage):
		report(stderr, err)

		return exitUsage
	default:
		report(stderr, err)

		return exitFailure
	}
}

func report(stderr io.Writer, err error) {
	log.New(stderr, "virtkeep: ", 0).Print(err)
}

func dispatch(ctx context.Context, arguments []string, stdout, stderr io.Writer) error {
	if len(arguments) == 0 {
		return printUsage(stderr, errUsage)
	}

	name, rest := arguments[0], arguments[1:]

	switch name {
	case "backup":
		return backupCommand(ctx, rest, stdout, stderr)
	case "restore":
		return restoreCommand(ctx, rest, stdout, stderr)
	case "doctor":
		return doctorCommand(ctx, rest, stdout, stderr)
	case "version":
		return versionCommand(stdout)
	case "help", "-h", "--help":
		return printUsage(stdout, nil)
	default:
		return printUsage(stderr, fmt.Errorf("%w: unknown command %q", errUsage, name))
	}
}

func printUsage(output io.Writer, cause error) error {
	_, err := io.WriteString(output, usage)
	if err != nil {
		return errors.Join(cause, fmt.Errorf("show the usage: %w", err))
	}

	return cause
}

// options are shared by the commands that need libvirt or restic.
type options struct {
	socket    string
	uri       string
	directory string
	tpm       string
	restic    string
}

func (o *options) register(flags *flag.FlagSet) {
	runtime, uri, state, tpm := "/run", "qemu:///system", "/var/lib/virtkeep", "/var/lib/libvirt/swtpm"
	if os.Geteuid() != 0 {
		runtime, uri = os.Getenv("XDG_RUNTIME_DIR"), "qemu:///session"
		state = filepath.Join(runtime, "virtkeep")
		tpm = filepath.Join(configuration(), "libvirt", "qemu", "swtpm")
	}

	socket := filepath.Join(runtime, "libvirt", "virtqemud-sock")
	flags.StringVar(&o.socket, "socket", socket, "socket of the libvirt daemon")
	flags.StringVar(&o.uri, "connect", uri, "libvirt connection URI")
	flags.StringVar(&o.directory, "directory", state, "working directory, with room for the scratch files")
	flags.StringVar(&o.tpm, "tpm-directory", tpm, "where libvirt keeps the state of the emulated TPMs")
	flags.StringVar(&o.restic, "restic", "restic", "restic command")
}

// configuration returns the same directory that the libvirt session daemon uses.
func configuration() string {
	directory, err := os.UserConfigDir()
	if err != nil {
		return ""
	}

	return directory
}

func parse(flags *flag.FlagSet, arguments []string, stderr io.Writer, positional int) error {
	flags.SetOutput(stderr)

	err := flags.Parse(arguments)
	if errors.Is(err, flag.ErrHelp) {
		return flag.ErrHelp
	}

	if err != nil {
		return fmt.Errorf("%w: %w", errUsage, err)
	}

	if flags.NArg() != positional {
		return fmt.Errorf("%w: %s needs %d arguments", errUsage, flags.Name(), positional)
	}

	return nil
}
