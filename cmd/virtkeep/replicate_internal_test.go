package main

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/inode64/virtkeep/internal/config"
)

func TestReplicateSingleSecondary(t *testing.T) {
	t.Parallel()

	const script = `case "$RESTIC_REPOSITORY" in
/private/main) echo '` + snapshotList + `' ;;
/private/usb)
  case "$*" in
  *snapshots*) echo '[]' ;;
  *copy*) ;;
  *) exit 1 ;;
  esac ;;
/private/gone) echo "unavailable" >&2; exit 1 ;;
*) exit 1 ;;
esac`

	configuration := `libvirt: {socket: /nonexistent}
restic: {repository: /private/main}
secondaries:
  gone: {repository: /private/gone}
  usb: {repository: /private/usb}
`
	file := configure(t, configuration)
	program := fakeProgram(t, script)

	var stdout, stderr bytes.Buffer

	code := run(
		t.Context(),
		[]string{config.Replicate, configOption, file, resticOption, program, secondaryOption, usbSecondary},
		&stdout,
		&stderr,
	)
	if code != 0 || !strings.Contains(stdout.String(), usbSecondary) || strings.Contains(stdout.String(), "gone") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}

	for _, arg := range []string{"", missingName} {
		code = run(
			t.Context(),
			[]string{config.Replicate, configOption, file, resticOption, program, "-secondary=" + arg},
			io.Discard,
			io.Discard,
		)
		if code != exitUsage {
			t.Errorf("-secondary=%q: code = %d, want %d", arg, code, exitUsage)
		}
	}

	session := connectAssistant(t, configuration, script, true)

	text, failed := ask(t, session, config.Replicate, map[string]any{secondaryKey: usbSecondary})
	if failed || !strings.Contains(text, usbSecondary) {
		t.Errorf("MCP replicate secondary=usb: failed=%v text=%s", failed, text)
	}

	text, failed = ask(t, session, config.Replicate, map[string]any{secondaryKey: nil})
	if !failed || !strings.Contains(text, secondaryKey) {
		t.Errorf("MCP replicate secondary=null: failed=%v text=%s", failed, text)
	}
}

func TestReplicateParallelSecondaries(t *testing.T) {
	t.Parallel()

	const script = `case "$RESTIC_REPOSITORY" in
/private/main) echo '` + snapshotList + `' ;;
/private/alpha|/private/beta)
  case "$*" in
  *snapshots*) echo '[]' ;;
  *copy*) ;;
  *) exit 1 ;;
  esac ;;
*) exit 1 ;;
esac`

	file := configure(t, `libvirt: {socket: /nonexistent}
restic: {repository: /private/main}
secondaries:
  beta: {repository: /private/beta}
  alpha: {repository: /private/alpha}
`)
	program := fakeProgram(t, script)

	var stdout, stderr bytes.Buffer

	code := run(
		t.Context(),
		[]string{config.Replicate, configOption, file, resticOption, program, parallelOption, "2"},
		&stdout,
		&stderr,
	)
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, stderr.String())
	}

	alpha := strings.Index(stdout.String(), "alpha")
	beta := strings.Index(stdout.String(), "beta")

	if alpha < 0 || beta < 0 || alpha > beta {
		t.Errorf("expected deterministic secondary order alpha before beta:\n%s", stdout.String())
	}

	code = run(
		t.Context(),
		[]string{config.Replicate, configOption, file, resticOption, program, parallelOption, "0"},
		io.Discard,
		io.Discard,
	)
	if code != exitUsage {
		t.Errorf("-parallel 0: code = %d, want %d", code, exitUsage)
	}
}
