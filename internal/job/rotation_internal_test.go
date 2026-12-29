package job

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"uuid"
)

func TestRotationKeepsOtherCheckpoints(t *testing.T) {
	t.Parallel()

	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	checkpoint := rotationPrefix + first + "-" + uuid.New().String()
	other := rotationPrefix + second + "-" + uuid.New().String()
	invalid := rotationPrefix + first + "-invalid"
	all := []string{older, other, checkpoint, invalid}
	domain := testDomain(testDisk)
	backup, machine := testBackup(slices.Clone(all), testRepository(t))
	backup.RepositoryID = first

	prior, err := backup.reconcile(t.Context(), domain)
	if !errors.Is(err, errNoParent) || !prior.shared || !slices.Equal(prior.checkpoints, []string{checkpoint}) ||
		!slices.Equal(machine.checkpoints, all) {
		t.Fatalf("unverified replacement: history %+v, checkpoints %v, error %v", prior, machine.checkpoints, err)
	}

	machine.mergeErr = errFake

	backup.confirm(t.Context(), domain, prior)

	if !slices.Equal(machine.checkpoints, all) {
		t.Fatal("failed merge discarded metadata")
	}

	machine.mergeErr = nil

	backup.confirm(t.Context(), domain, prior)

	if !slices.Equal(machine.checkpoints, []string{older, other, invalid}) {
		t.Fatalf("confirmation left %v", machine.checkpoints)
	}

	backup.RepositoryID = ""

	prior, err = backup.reconcile(t.Context(), domain)
	if !errors.Is(err, errNoParent) || !prior.shared || !slices.Equal(prior.checkpoints, []string{older}) {
		t.Fatalf("legacy backup claimed a rotating checkpoint: %+v, %v", prior, err)
	}

	backup.confirm(t.Context(), domain, prior)

	if !slices.Equal(machine.checkpoints, []string{other, invalid}) {
		t.Fatalf("legacy confirmation left %v", machine.checkpoints)
	}
}
