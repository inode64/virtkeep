package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/workdir"
)

// profileDirectory is where libvirt writes the AppArmor profile of each machine.
const profileDirectory = "/etc/apparmor.d/libvirt"

var errAppArmor = errors.New("AppArmor does not let QEMU create the socket of the backup")

var (
	// writeRule finds the path of a rule that allows writing, with the permissions after it or before it.
	writeRule = regexp.MustCompile(`^(?:(?:allow|audit|file|owner)\s+)*(?:[aciklmpruxCPU]*w[a-zA-Z]*\s+)?` +
		`(?:"([^"]+)"|([/@]\S*))(?:\s+[a-zA-Z]*w[a-zA-Z]*)?\s*,`)
	everyFile = regexp.MustCompile(`^(?:(?:allow|audit|owner)\s+)*file\s*,`)
	variable  = regexp.MustCompile(`@\{\w+\}`)
)

// checkAppArmor looks for the rule without which every backup of a confined machine fails. It reads the files and not
// the profile that the kernel uses, because libvirt loads them again when a backup begins.
func (s *settings) checkAppArmor(ctx context.Context, domain hypervisor.Domain) error {
	if domain.AppArmor == "" {
		return nil
	}

	// AppArmor sees the path without symbolic links. The directory may not exist before the first backup.
	directory, err := filepath.EvalSymlinks(s.Backup.Directory)
	if err != nil {
		directory = s.Backup.Directory
	}

	//nolint:gosec // The name of the profile comes from libvirt, and there is no shell.
	profile, err := exec.CommandContext(ctx, "apparmor_parser", "--preprocess",
		filepath.Join(profileDirectory, filepath.Base(domain.AppArmor))).Output()
	if err != nil {
		return fmt.Errorf("read the AppArmor profile of the machine: %w", err)
	}

	socket := filepath.Join(directory, domain.UUID.String(), workdir.Socket)
	if !allowsWriting(string(profile), socket) {
		return fmt.Errorf("%w: no rule allows writing %s", errAppArmor, socket)
	}

	return nil
}

// allowsWriting tells whether a profile, with its includes in it, has a rule that allows writing in a path. A variable
// is taken as any text, because a wrong alarm is worse than a missing one.
func allowsWriting(profile, path string) bool {
	depth := 0

	for line := range strings.Lines(profile) {
		line = strings.TrimSpace(line)

		switch {
		case strings.HasPrefix(line, "#"):
		case strings.HasSuffix(line, "{"):
			// This mode only writes in the log what the profile does not allow.
			if depth == 0 && strings.Contains(line, "complain") {
				return true
			}

			depth++
		case line == "}":
			depth--
		case depth != 1:
			// The rules of another profile inside of this one are for another program.
		case everyFile.MatchString(line):
			return true
		default:
			// Only one of the two groups has the path: with quotes or without them.
			rule := writeRule.FindStringSubmatch(line)
			if len(rule) > 1 && matchesGlob(strings.Join(rule[1:], ""), path) {
				return true
			}
		}
	}

	return false
}

func matchesGlob(glob, path string) bool {
	expression := strings.NewReplacer(
		`\*\*`, `.*`, `\*`, `[^/]*`, `\?`, `[^/]`, `\{`, `(?:`, `\}`, `)`, `,`, `|`, `\[`, `[`, `\]`, `]`, `\^`, `^`,
	).Replace(regexp.QuoteMeta(variable.ReplaceAllString(glob, "**")))

	matched, err := regexp.MatchString("^(?:"+expression+")$", path)

	return err == nil && matched
}
