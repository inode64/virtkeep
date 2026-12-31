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
		[]string{config.Replicate, configOption, file, resticOption, program, "-secondary", usbSecondary},
		&stdout,
		&stderr,
	)
	if code != 0 || !strings.Contains(stdout.String(), usbSecondary) || strings.Contains(stdout.String(), "gone") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}

	for _, arg := range []string{"", "missing"} {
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
