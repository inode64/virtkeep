package job

import (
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
func (b *Backup) candidates(all []string) []string {
	prefix := b.checkpointPrefix()
	selected := make([]string, 0, len(all))

	for _, name := range all {
		run, found := strings.CutPrefix(name, prefix)
		if !found {
			continue
		}

		if b.RepositoryID == "" {
			if !strings.HasPrefix(name, rotationPrefix) {
				selected = append(selected, name)
			}

			continue
		}

		id, err := uuid.Parse(run)
		if err == nil && id.String() == run {
			selected = append(selected, name)
		}
	}

	return selected
}
