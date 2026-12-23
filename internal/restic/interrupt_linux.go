package restic

import (
	"fmt"
	"os/exec"
	"syscall"
)

// interrupt lets restic remove its repository lock; killing it would leave the lock behind.
func interrupt(command *exec.Cmd) error {
	err := command.Process.Signal(syscall.SIGINT)
	if err != nil {
		return fmt.Errorf("interrupt restic: %w", err)
	}

	return nil
}
