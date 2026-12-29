package job

import (
	"slices"
	"strings"
	"uuid"

	"github.com/inode64/virtkeep/internal/hypervisor"
)

const rotationPrefix = hypervisor.CheckpointPrefix + "rot-"

func (b *Backup) checkpointPrefix() string {
	if b.RepositoryID == "" {
		return hypervisor.CheckpointPrefix
	}

	return rotationPrefix + b.RepositoryID + "-"
}

// A missing snapshot in the mounted repository says nothing about a disconnected one.
// Reserve the entire rotation prefix even when reverting to a configuration without rotation.
func (b *Backup) candidates(all []string) ([]string, []string) {
	selected := make([]string, 0, len(all))

	var retired []string

	for _, name := range all {
		suffix, rotating := strings.CutPrefix(name, rotationPrefix)
		if !rotating {
			if b.RepositoryID == "" && strings.HasPrefix(name, hypervisor.CheckpointPrefix) {
				selected = append(selected, name)
			}

			continue
		}

		owner, run, found := strings.Cut(suffix, "-")

		identifier, err := uuid.Parse(run)
		if !found || owner == "" || err != nil || identifier.String() != run {
			continue
		}

		switch {
		case owner == b.RepositoryID:
			selected = append(selected, name)
		case b.RepositoryID != "" && slices.Contains(b.Retire, owner):
			retired = append(retired, name)
		}
	}

	return selected, retired
}
