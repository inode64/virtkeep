package main

import (
	"encoding/json/v2"
	"io"
	"strings"
	"testing"
)

// TestMountFailureIsReported fails with the output of a program cut in the middle of a character, which JSON does not
// accept. The terminal and the assistant only know what the worker reports.
func TestMountFailureIsReported(t *testing.T) {
	t.Parallel()

	program := fakeProgram(t, "echo '"+"ñ"[1:]+"o space' >&2; exit 1")

	var output strings.Builder

	code := run(t.Context(), []string{
		mountWorker, configOption, configure(t, "{}"), resticOption, program, "12345678", t.TempDir(),
	}, &output, io.Discard)

	var result mountResult

	err := json.Unmarshal([]byte(output.String()), &result)
	if code != exitFailure || err != nil || !strings.HasSuffix(result.Failure, "\uFFFDo space") {
		t.Errorf("exit code %d, reported %q: %v", code, output.String(), err)
	}
}
