package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/inode64/virtkeep/internal/browse"
)

var (
	errDestination = errors.New("choose one name directly under the recovery root, without symbolic links")
	errEmptyDisks  = errors.New("disks must contain at least one name or be omitted for a whole machine")
	errReference   = errors.New("choose a snapshot ID or a machine with at or latest")
	errRoot        = errors.New("the recovery root must be a directory owned by this user, writable only by its owner")
)

// Only omission selects the whole machine. After decoding into []string, null would look omitted.
type diskList []string

func (disks *diskList) UnmarshalJSON(data []byte) error {
	var names []string

	err := json.Unmarshal(data, &names)
	if err != nil {
		return fmt.Errorf("decode disks: %w", err)
	}

	if len(names) == 0 {
		return errEmptyDisks
	}

	if slices.Contains(names, "") {
		return errEmptyOption
	}

	*disks = names

	return nil
}

type restoreInput struct {
	repositoryInput
	selection

	Snapshot    flagText `json:"snapshot,omitempty"  jsonschema:"snapshot ID instead of machine and at or latest"`
	Machine     flagText `json:"machine,omitempty"   jsonschema:"machine name or UUID, requires at or latest"`
	Destination string   `json:"destination"         jsonschema:"new file or directory under the recovery root"`
	Format      flagText `json:"format,omitempty"    jsonschema:"raw or qcow2"`
	Name        flagText `json:"name,omitempty"      jsonschema:"new name of the recovered machine"`
	Disks       diskList `json:"disks,omitempty"     jsonschema:"one or more disk names; omit for the entire machine"`
	Define      bool     `json:"define,omitempty"    jsonschema:"register the VM in libvirt without starting it"`
	MetaOnly    bool     `json:"meta_only,omitempty" jsonschema:"restore only XML, manifest, NVRAM and TPM without disks"`
	DryRun      bool     `json:"dry_run,omitempty"   jsonschema:"estimate restored size and free space without writing"`
}

type mountInput struct {
	repositoryInput
	selection

	Machine     string     `json:"machine"                jsonschema:"machine, UUID or snapshot ID"`
	Directory   string     `json:"directory"              jsonschema:"mount directory under the recovery root"`
	Limit       flagText   `json:"limit,omitempty"        jsonschema:"mount duration such as 30m (default 8h)"`
	FileSystems []flagText `json:"file_systems,omitempty" jsonschema:"guest devices such as /dev/sda1 or /dev/sda2:/boot"`
	Raw         bool       `json:"raw,omitempty"          jsonschema:"show raw disks instead of files"`
}

type unmountInput struct {
	Directory string `json:"directory" jsonschema:"mount directory under the recovery root"`
}

func (input restoreInput) reference() (string, error) {
	if input.Snapshot != "" && input.Machine == "" && !input.explicit() {
		return string(input.Snapshot), nil
	}

	if !input.AllowIncomplete && input.Snapshot == "" && input.Machine != "" && input.Latest != (input.At != "") {
		return string(input.Machine), nil
	}

	return "", errReference
}

func (input restoreInput) restoreOptions() []string {
	options := input.appendOptions(input.options())
	if input.Format != "" {
		options = append(options, "-format="+string(input.Format))
	}

	if input.Name != "" {
		options = append(options, "-name="+string(input.Name))
	}

	if input.Define {
		options = append(options, "-define")
	}

	if input.MetaOnly {
		options = append(options, "-meta-only")
	}

	if input.DryRun {
		options = append(options, dryRunOption)
	}

	for _, disk := range input.Disks {
		options = append(options, "-disk="+disk)
	}

	return options
}

func (s *settings) addRecovery(server *mcp.Server, root string) {
	addAction(server, restoreCommandName, "Restore a snapshot to a new destination. Optionally define the VM.", false,
		func(ctx context.Context, input restoreInput) (any, error) {
			reference, err := input.reference()
			if err != nil {
				return nil, err
			}

			destination, err := recoveryPath(root, input.Destination)
			if err != nil {
				return nil, err
			}

			return s.callCLI(ctx, restoreCommandName, input.restoreOptions(), reference, destination)
		})

	addAction(server, mountName, "Mount a backup read-only in the background. Use unmount to release its lock.", false,
		func(ctx context.Context, input mountInput) (any, error) {
			return s.mountBackup(ctx, root, mountName, input)
		})

	addAction(server, browseName, "Browse until this call is cancelled, the limit expires or unmount closes it.", false,
		func(ctx context.Context, input mountInput) (any, error) {
			return s.mountBackup(ctx, root, browseName, input)
		})

	addAction(server, unmountName, "Close one virtkeep session in the recovery directory.", true,
		func(ctx context.Context, input unmountInput) (any, error) {
			directory, err := recoveryPath(root, input.Directory)
			if err != nil {
				return nil, err
			}

			err = browse.Unmount(ctx, directory)

			return map[string]string{"unmounted": directory}, err
		})
}

func (s *settings) mountBackup(ctx context.Context, root, command string, input mountInput) (any, error) {
	_, err := input.cutoff()
	if err != nil {
		return nil, err
	}

	if input.AllowIncomplete && !snapshotID(input.Machine) {
		return nil, fmt.Errorf("%w: allow_incomplete requires a snapshot ID", errReference)
	}

	directory, err := recoveryPath(root, input.Directory)
	if err != nil {
		return nil, err
	}

	options := input.appendOptions(input.options())
	if input.Raw {
		options = append(options, "-raw")
	}

	if input.Limit != "" {
		options = append(options, "-limit="+string(input.Limit))
	}

	for _, device := range input.FileSystems {
		options = append(options, "-mount="+string(device))
	}

	err = os.Mkdir(directory, 0o700)
	created := err == nil

	if err != nil && !errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("create the mount point: %w", err)
	}

	result, err := s.callCLI(ctx, command, options, input.Machine, directory)
	if err != nil && created {
		// Otherwise nothing could be restored later with this name.
		err = errors.Join(err, os.Remove(directory))
	}

	return result, err
}

// The client can name one child of a trusted directory. In particular it cannot use a
// previously mounted guest directory as the parent of a destination on the host.
func recoveryPath(root, name string) (string, error) {
	base := filepath.Base(name)

	target := filepath.Join(root, base)
	if base == "." || base == ".." || base == "/" || strings.ContainsAny(name, "\x00\n\r") ||
		(name != base && name != target) {
		return "", errDestination
	}

	info, err := os.Lstat(root)
	if err != nil {
		return "", fmt.Errorf("check the recovery root: %w", err)
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || int(stat.Uid) != os.Geteuid() || info.Mode().Perm()&0o022 != 0 {
		return "", errRoot
	}

	entry, err := os.Lstat(target)
	if errors.Is(err, os.ErrNotExist) {
		return target, nil
	}

	if err != nil {
		return "", fmt.Errorf("inspect the destination: %w", err)
	}

	if entry.Mode()&os.ModeSymlink != 0 {
		return "", errDestination
	}

	return target, nil
}
