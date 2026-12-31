package job

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"uuid"

	"golang.org/x/sys/unix"

	"github.com/inode64/virtkeep/internal/hypervisor"
)

// DefaultHookTimeout is used when a hook does not declare its own timeout.
const DefaultHookTimeout = 5 * time.Minute

const (
	hookPre      = "pre"
	hookPost     = "post"
	maxHookError = 4 << 10
)

var (
	errHook      = errors.New("invalid hook configuration")
	errPreHook   = errors.New("pre-backup hook failed")
	errPostHook  = errors.New("post-backup hook failed")
	errHookCheck = errors.New("hook command is not executable")
)

// Hook describes a local executable invoked directly (without a shell) before or after a backup.
type Hook struct {
	Command []string      `yaml:"command"`
	Timeout time.Duration `yaml:"timeout"`
}

// Hooks configures optional local executables around a machine backup.
type Hooks struct {
	Pre  *Hook `yaml:"pre"`
	Post *Hook `yaml:"post"`
}

// Effective merges machine-specific hooks over the general backup defaults.
func (h Hooks) Effective(fallback Hooks) Hooks {
	return Hooks{
		Pre:  cmp.Or(h.Pre, fallback.Pre),
		Post: cmp.Or(h.Post, fallback.Post),
	}
}

// Summary lists the configured hooks for dry-run reporting.
func (h Hooks) Summary() string {
	var names []string
	if h.Pre != nil {
		names = append(names, hookPre)
	}

	if h.Post != nil {
		names = append(names, hookPost)
	}

	return strings.Join(names, ",")
}

// Validate checks that every configured hook uses an absolute executable path and a non-negative timeout.
func (h Hooks) Validate() error {
	return errors.Join(h.Pre.validate(hookPre), h.Post.validate(hookPost))
}

func (h *Hook) validate(name string) error {
	if h == nil {
		return nil
	}

	if len(h.Command) == 0 || h.Command[0] == "" {
		return fmt.Errorf("%w: %s hook requires a command", errHook, name)
	}

	if !filepath.IsAbs(h.Command[0]) {
		return fmt.Errorf("%w: %s hook executable must be an absolute path", errHook, name)
	}

	if h.Timeout < 0 {
		return fmt.Errorf("%w: %s hook timeout is negative", errHook, name)
	}

	return nil
}

// Check verifies that every configured hook executable exists and is runnable, without executing it.
func (h Hooks) Check() error {
	return errors.Join(h.Pre.check(hookPre), h.Post.check(hookPost))
}

func (h *Hook) check(name string) error {
	if h == nil {
		return nil
	}

	info, err := os.Stat(h.Command[0])
	if err != nil {
		return fmt.Errorf("%w: %s hook %s: %w", errHookCheck, name, h.Command[0], err)
	}

	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %s hook %s is not a regular file", errHookCheck, name, h.Command[0])
	}

	err = unix.Faccessat(unix.AT_FDCWD, h.Command[0], unix.X_OK, unix.AT_EACCESS)
	if err != nil {
		return fmt.Errorf("%w: %s hook %s: %w", errHookCheck, name, h.Command[0], err)
	}

	return nil
}

func (b *Backup) runPreHook(ctx context.Context, domain hypervisor.Domain, run uuid.UUID) error {
	if b.Hooks.Pre == nil {
		return nil
	}

	b.Logger.InfoContext(ctx, "running pre-backup hook", "command", b.Hooks.Pre.Command[0])

	env := hookEnvironment(hookPre, domain, run, nil, nil)

	err := b.Hooks.Pre.run(ctx, env)
	if err != nil {
		return fmt.Errorf("%w: %w", errPreHook, err)
	}

	return nil
}

func (b *Backup) runPostHook(
	ctx context.Context, domain hypervisor.Domain, run uuid.UUID, result Result, cause error,
) error {
	if b.Hooks.Post == nil {
		return nil
	}

	b.Logger.InfoContext(ctx, "running post-backup hook", "command", b.Hooks.Post.Command[0])

	env := hookEnvironment(hookPost, domain, run, &result, cause)

	err := b.Hooks.Post.run(ctx, env)
	if err != nil {
		return fmt.Errorf("%w: %w", errPostHook, err)
	}

	return nil
}

func (h *Hook) run(ctx context.Context, extra []string) error {
	timeout := cmp.Or(h.Timeout, DefaultHookTimeout)

	limited, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Never expose repository credentials to local hooks.
	base := slices.DeleteFunc(slices.Clone(os.Environ()), func(entry string) bool {
		return strings.HasPrefix(entry, "RESTIC_")
	})

	//nolint:gosec // The administrator configures the absolute executable path; no shell is invoked.
	command := exec.CommandContext(limited, h.Command[0], h.Command[1:]...)
	command.Env = slices.Concat(base, extra)

	output, err := command.CombinedOutput()
	if err != nil {
		diagnostic := bytes.TrimSpace(output)
		if len(diagnostic) > maxHookError {
			diagnostic = diagnostic[len(diagnostic)-maxHookError:]
		}

		if len(diagnostic) != 0 {
			return fmt.Errorf("%s: %w: %s", h.Command[0], err, diagnostic)
		}

		return fmt.Errorf("%s: %w", h.Command[0], err)
	}

	return nil
}

func hookEnvironment(
	phase string, domain hypervisor.Domain, run uuid.UUID, result *Result, cause error,
) []string {
	env := []string{
		"VIRTKEEP_HOOK=" + phase,
		"VIRTKEEP_MACHINE=" + domain.Name,
		"VIRTKEEP_UUID=" + domain.UUID.String(),
		"VIRTKEEP_RUN=" + run.String(),
	}
	if phase != hookPost {
		return env
	}

	outcome := "ok"
	if cause != nil {
		outcome = "failed"
	}

	env = append(env, "VIRTKEEP_RESULT="+outcome)
	if result != nil {
		env = append(env,
			"VIRTKEEP_SNAPSHOT="+result.SnapshotID,
			"VIRTKEEP_FULL="+strconv.FormatBool(result.Full),
		)
	}

	return env
}
