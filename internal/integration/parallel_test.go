//go:build integration

package integration_test

import (
	"strings"
	"testing"
)

// TestParallelBackups backs up two machines at the same time in the same repository, first as full ones that wait for
// each other and then as incrementals. A machine that is named twice has only one.
func TestParallelBackups(t *testing.T) {
	t.Parallel()

	binary := program()
	machine := newLab(t)
	machine.write("vda", 0, 9*regionSize, 1)

	other, _ := machine.defineOff()
	machine.command("virsh", "start", other)

	path := machine.listMachines(machine.name, other)

	for _, kind := range []string{"full", "incremental"} {
		output := machine.command(binary, "backup", "-config", path, "-parallel", "2")

		for _, name := range []string{machine.name, other} {
			if lines := strings.Split(output, "\n"); len(lines) != 3 || !strings.Contains(output, name+" ") ||
				strings.Count(output, " "+kind+" ") != 2 {
				t.Errorf("the %s backups printed:\n%s", kind, output)
			}
		}
	}

	for _, names := range [][]string{{machine.name, other}, {other, machine.name}} {
		output := machine.command(binary, "backup", "-config", path, names[0], names[1])
		if strings.Index(output, names[0]) > strings.Index(output, names[1]) {
			t.Errorf("the backups did not follow the order of %v:\n%s", names, output)
		}
	}

	output := machine.command(binary, "backup", "-config", path, "-parallel", "2", machine.name, machine.name)
	if strings.Count(output, "\n") != 1 {
		t.Errorf("a repeated name printed:\n%s", output)
	}

	snapshots, err := machine.repository.Snapshots(t.Context(), "virtkeep")
	check(t, err)

	for _, snapshot := range snapshots {
		if !snapshot.Complete() {
			t.Errorf("incomplete snapshot: %+v", snapshot)
		}
	}
}
