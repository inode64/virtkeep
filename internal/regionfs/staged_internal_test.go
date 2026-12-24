package regionfs

import (
	"errors"
	"io"
	"strings"
	"syscall"
	"testing"
)

func TestStagedReads(t *testing.T) {
	t.Parallel()

	entry := new(node)
	entry.tree = new(Tree)
	entry.tree.read = make(map[string]struct{})
	entry.file.Staged = io.NewSectionReader(strings.NewReader("abcNEXT"), 0, 3)
	handle := stagedHandle{node: entry}

	buffer := make([]byte, 8)

	result, status := handle.Read(t.Context(), buffer, 1)
	if status != 0 || result == nil || result.Size() != 2 || string(buffer[:2]) != "bc" || entry.tree.Read() != 1 {
		t.Fatalf("read across boundary: %v, %q", status, buffer)
	}

	entry.file.Staged = io.NewSectionReader(strings.NewReader("ab"), 0, 3)

	_, status = handle.Read(t.Context(), buffer, 0)
	if status != syscall.EIO || !errors.Is(entry.tree.Err(), io.EOF) {
		t.Fatalf("truncated stage: %v, %v", status, entry.tree.Err())
	}
}

// TestStagedEmptyFile checks that a file without content also counts as read. If not, its backup would be rejected.
func TestStagedEmptyFile(t *testing.T) {
	t.Parallel()

	entry := new(node)
	entry.tree = new(Tree)
	entry.tree.read = make(map[string]struct{})
	entry.file.Staged = io.NewSectionReader(strings.NewReader("NEXT"), 0, 0)
	handle := stagedHandle{node: entry}

	result, status := handle.Read(t.Context(), make([]byte, 8), 0)
	if status != 0 || result == nil || result.Size() != 0 || entry.tree.Read() != 1 {
		t.Fatalf("empty stage: %v, %d files read", status, entry.tree.Read())
	}
}
