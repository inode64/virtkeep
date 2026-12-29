package config

import (
	"fmt"
	"path/filepath"
	"slices"

	"github.com/inode64/virtkeep/internal/restic"
)

// Rotation authorizes independent primary repositories mounted one at a time.
type Rotation struct {
	Medium restic.Medium `yaml:"-"`
	Mount  string        `yaml:"mount"`
	IDs    []string      `yaml:"ids"`
	Retire []string      `yaml:"retire"`
}

func (r Restic) validateRotation() error {
	if r.Rotation == nil {
		return nil
	}

	mount := r.Rotation.Mount
	path, local := restic.LocalPath(r.Repository)

	relative, err := filepath.Rel(mount, path)
	if !local || !filepath.IsAbs(mount) || mount == "/" || filepath.Clean(mount) != mount ||
		filepath.Clean(path) != path || err != nil || !filepath.IsLocal(relative) {
		return fmt.Errorf(
			"%w: rotation needs an absolute mount point other than / and a local repository on it",
			errInvalid,
		)
	}

	if len(r.Rotation.IDs) == 0 {
		return fmt.Errorf("%w: rotation needs at least one authorized repository ID", errInvalid)
	}

	seen := make(map[string]bool)
	for _, id := range slices.Concat(r.Rotation.IDs, r.Rotation.Retire) {
		if !restic.ValidID(id) || seen[id] {
			return fmt.Errorf("%w: rotation requires distinct full lowercase repository IDs", errInvalid)
		}

		seen[id] = true
	}

	return nil
}
