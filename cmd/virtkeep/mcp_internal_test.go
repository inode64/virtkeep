package main

import (
	"encoding/json/v2"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const snapshotList = `[
{"id":"s1","time":"2026-01-01T00:00:00Z","hostname":"h","tags":["virtkeep","vm=u1","name=web","run=r1","files=0"]},
{"id":"s2","time":"2026-01-02T00:00:00Z","hostname":"h","tags":["virtkeep","vm=u1","name=web","run=r2","files=0"]},
{"id":"s3","time":"2026-01-03T00:00:00Z","hostname":"h","tags":["virtkeep","vm=u2","name=db","run=r3","files=0"]}]`

// assistant connects a client to a server whose repository is a program that prints a fixed list.
func assistant(t *testing.T, script string) *mcp.ClientSession {
	t.Helper()

	program := filepath.Join(t.TempDir(), "restic")

	//nolint:gosec // It has to be executable.
	err := os.WriteFile(program, []byte("#!/bin/sh\n"+script), 0o700)
	if err != nil {
		t.Fatal(err)
	}

	values := newSettings("mcp", io.Discard)

	err = values.parse([]string{configOption, configure(t, "{}"), resticOption, program})
	if err != nil {
		t.Fatal(err)
	}

	near, far := mcp.NewInMemoryTransports()

	server, err := values.mcpServer().Connect(t.Context(), far, nil)
	if err != nil {
		t.Fatal(err)
	}

	var client mcp.Implementation

	client.Name, client.Version = "test", "1"

	session, err := mcp.NewClient(&client, nil).Connect(t.Context(), near, nil)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		err := session.Close()
		if err != nil {
			t.Error(err)
		}

		err = server.Wait()
		if err != nil {
			t.Error(err)
		}
	})

	return session
}

func ask(t *testing.T, session *mcp.ClientSession, tool string, arguments any) (string, bool) {
	t.Helper()

	var call mcp.CallToolParams

	call.Name, call.Arguments = tool, arguments

	answer, err := session.CallTool(t.Context(), &call)
	if err != nil {
		t.Fatal(err)
	}

	if len(answer.Content) != 1 {
		t.Fatalf("%s answered %+v", tool, answer)
	}

	text, isText := answer.Content[0].(*mcp.TextContent)
	if !isText {
		t.Fatalf("%s did not answer with text", tool)
	}

	return text.Text, answer.IsError
}

func TestAssistantQueries(t *testing.T) {
	t.Parallel()

	session := assistant(t, "cat <<'END'\n"+snapshotList+"\nEND\n")

	tools, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	names := make([]string, 0, len(tools.Tools))

	for _, tool := range tools.Tools {
		names = append(names, tool.Name)

		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("%s is not announced as read-only", tool.Name)
		}
	}

	if !slices.Equal(names, []string{toolStatus, toolMachines, toolSnapshots}) {
		t.Errorf("tools = %q", names)
	}

	var answer struct {
		Snapshots []struct {
			Snapshot string `json:"snapshot"`
		} `json:"snapshots"`
		Total int `json:"total"`
	}

	text, _ := ask(t, session, toolSnapshots, map[string]any{"machines": []string{webName}, "limit": 1})

	err = json.Unmarshal([]byte(text), &answer)
	if err != nil || answer.Total != 2 || len(answer.Snapshots) != 1 || answer.Snapshots[0].Snapshot != "s2" {
		t.Errorf("the newest snapshot of web is %s: %v", text, err)
	}

	text, _ = ask(t, session, toolStatus, nil)
	if !strings.Contains(text, `"machine":"db"`) || !strings.Contains(text, `"machine":"web"`) {
		t.Errorf("the status is %s", text)
	}
}

func TestAssistantSeesErrors(t *testing.T) {
	t.Parallel()

	text, failed := ask(t, assistant(t, "echo wrong password >&2; exit 12"), toolStatus, nil)
	if !failed || !strings.Contains(text, "wrong password") {
		t.Errorf("answer = %s, error = %v", text, failed)
	}
}

func TestAssistantReceivesEmptyLists(t *testing.T) {
	t.Parallel()

	text, failed := ask(t, assistant(t, "echo '[]'"), toolSnapshots, nil)
	if failed || text != `{"snapshots":[],"total":0}` {
		t.Errorf("answer = %s, error = %v", text, failed)
	}
}
