package main

import (
	"strings"
	"testing"

	"github.com/inode64/virtkeep/internal/config"
)

func TestVerifyReportsEveryProblem(t *testing.T) {
	t.Parallel()

	const list = "snapshots --json --tag virtkeep\n"

	// The fake program has no content, so every snapshot seems to be empty.
	code, calls, output := maintenance(t, config.Verify, "machines: [{name: web}, {name: new}]", "-read", "5%")
	if code != exitFailure || !strings.HasPrefix(calls, "unlock\ncheck --read-data-subset 5%\n"+list) {
		t.Errorf("code = %d, calls:\n%s", code, calls)
	}

	for _, message := range []string{
		"web: inspect the snapshot s2", `the repository has no backups of these machines: ["new"]`,
	} {
		if !strings.Contains(output, message) {
			t.Errorf("there is no %q in the output:\n%s", message, output)
		}
	}

	if strings.Contains(output, "db: ") {
		t.Errorf("it checked a machine that is not configured:\n%s", output)
	}
}
