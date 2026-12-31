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
	"syscall"

	"github.com/inode64/virtkeep/internal/config"
)

const (
	exitFailure = 1
	exitUsage   = 2

	browseName         = "browse"
	mountsName         = "mounts"
	unmountName        = "unmount"
	restoreCommandName = "restore"
	backupName         = "backup"
	doctorName         = "doctor"
	listName           = "list"
	inspectName        = "inspect"
	mcpName            = "mcp"
	snapshotsName      = "snapshots"
	statusName         = "status"

	usage = `Usage: virtkeep COMMAND [OPTIONS]

Commands:
  backup [MACHINE...]              make a full or an incremental backup of each machine
  consolidate [MACHINE...]         delete the backups that the retention does not keep, and free their space
  prune                            free unused space in the repository after deferred deletions
  verify [MACHINE...]              check the repository and selected backups (the last of each machine by default)
  replicate [MACHINE...]           copy to the secondary repositories the backups that they do not have
  browse MACHINE DIRECTORY         show the files of the last backup of a machine, or of another one, until Ctrl+C
  mount MACHINE DIRECTORY          mount a backup in the background with the same options as browse
  mounts                           list the active backup mounts of this user
  unmount DIRECTORY                close a backup mount and release its repository lock
  restore SNAPSHOT|MACHINE DESTINATION  restore by snapshot ID, or use -latest or -at with a machine
  list                             show the machines of this host and which disks can be backed up
  repositories                     list the primary and secondary repositories without their addresses
  inspect SNAPSHOT                 show the consistency, disks and omissions of a backup
  snapshots [MACHINE...]           show the backups in the repository
  status                           show the last backup of each machine, and fail if one is late
  doctor                           check the configuration, the programs and the machines
  mcp                              serve MCP over stdio (read-only unless -allow-write is set)
  completion bash                  print the script that completes the commands in bash
  version                          show the version

Without names, backup copies the machines of the configuration file. What that file
does not say about the repository comes from the environment variables of restic,
such as RESTIC_REPOSITORY and RESTIC_PASSWORD_FILE.
Run "virtkeep COMMAND -h" to see the options of a command.
`
)

var errUsage = errors.New("invalid arguments")

func main() {
	endings := []os.Signal{os.Interrupt, syscall.SIGTERM}
	// The end of the terminal, unless nohup protects the program from it.
	if !signal.Ignored(syscall.SIGHUP) {
		endings = append(endings, syscall.SIGHUP)
	}

	// If nobody reads the log any more, the program still has to end its work and to clean up.
	signal.Ignore(syscall.SIGPIPE)

	ctx, stop := signal.NotifyContext(context.Background(), endings...)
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
	case "version":
		return versionCommand(stdout)
	case "help", "-h", "--help":
		return printUsage(stdout, nil)
	case completeName:
		return completeCommand(ctx, rest, stdout)
	}

	command, found := map[string]func(context.Context, []string, io.Writer, io.Writer) error{
		backupName:         backupCommand,
		browseName:         browseCommand,
		mountName:          mountCommand,
		mountWorker:        serveMount,
		mountsName:         mountsCommand,
		unmountName:        unmountCommand,
		completionName:     completionCommand,
		doctorName:         doctorCommand,
		listName:           listCommand,
		repositoriesName:   repositoriesCommand,
		inspectName:        inspectCommand,
		mcpName:            mcpCommand,
		restoreCommandName: restoreCommand,
		snapshotsName:      snapshotsCommand,
		statusName:         statusCommand,
		config.Consolidate: consolidateCommand,
		config.Prune:       pruneCommand,
		config.Replicate:   replicateCommand,
		config.Verify:      verifyCommand,
	}[name]
	if !found {
		return printUsage(stderr, fmt.Errorf("%w: unknown command %q", errUsage, name))
	}

	return command(ctx, rest, stdout, stderr)
}

func printUsage(output io.Writer, cause error) error {
	_, err := io.WriteString(output, usage)
	if err != nil {
		return errors.Join(cause, fmt.Errorf("show the usage: %w", err))
	}

	return cause
}
