package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/inode64/virtkeep/internal/config"
)

func TestVerifyReportsEveryProblem(t *testing.T) {
	t.Parallel()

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

func TestVerifyAllContinuesAfterDamage(t *testing.T) {
	t.Parallel()

	code, _, output := maintenance(t, config.Verify, "machines: [{name: web}]", "-all")
	if code != exitFailure || !strings.Contains(output, "inspect the snapshot s2") ||
		!strings.Contains(output, "inspect the snapshot s1") || strings.Contains(output, "inspect the snapshot s3") {
		t.Errorf("code %d, expected both complete snapshots and no incomplete one:\n%s", code, output)
	}
}

func TestVerifyRejectsInvalidSelectors(t *testing.T) {
	t.Parallel()

	for _, extra := range []string{"-all", webName, "-snapshot=1234"} {
		err := verifyCommand(t.Context(), []string{configOption, configure(t, keepOne), "-snapshot", "12345678", extra},
			t.Output(), t.Output())
		if !errors.Is(err, errUsage) {
			t.Errorf("with %s: %v, want a usage error", extra, err)
		}
	}
}
