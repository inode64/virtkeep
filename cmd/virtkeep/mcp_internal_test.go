package main

import (
	"encoding/json/v2"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/inode64/virtkeep/internal/config"
)

const (
	machinesKey      = "machines"
	secondaryKey     = "secondary"
	destinationField = "destination"
	directoryField   = "directory"
	mountDirectory   = "mnt"
	limitField       = "limit"
	fromField        = "from"
)

const snapshotList = `[
{"id":"s1","time":"2026-01-01T00:00:00Z","hostname":"h","tags":["virtkeep","vm=u1","name=site","run=r1","files=2"],
 "summary":{"total_files_processed":2}},
{"id":"s2","time":"2026-01-02T00:00:00Z","hostname":"h","tags":["virtkeep","vm=u1","name=web","run=r2","files=2"],
 "summary":{"total_files_processed":2}},
{"id":"s3","time":"2026-01-03T00:00:00Z","hostname":"h","tags":["virtkeep","vm=u2","name=db","run=r3","files=2"],
 "summary":{"total_files_processed":2}}]`

// assistant connects a client to a server whose repository is a program that prints a fixed list.
func assistant(t *testing.T, script string) *mcp.ClientSession {
	t.Helper()

	return configuredAssistant(t, "{}", script)
}

func configuredAssistant(t *testing.T, configuration, script string) *mcp.ClientSession {
	t.Helper()

	return connectAssistant(t, configuration, script, false)
}

func connectAssistant(t *testing.T, configuration, script string, write bool) *mcp.ClientSession {
	t.Helper()

	values := newSettings(mcpName, io.Discard)

	err := values.parse([]string{configOption, configure(t, configuration), resticOption, fakeProgram(t, script)})
	if err != nil {
		t.Fatal(err)
	}

	near, far := mcp.NewInMemoryTransports()

	tools := values.mcpServer()

	if write {
		root := t.TempDir()

		// With some umasks, the group could write in it.
		err = os.Chmod(root, 0o700) //nolint:gosec // It is a directory.
		if err != nil {
			t.Fatal(err)
		}

		values.addActions(tools)
		values.addRecovery(tools, root)
	}

	server, err := tools.Connect(t.Context(), far, nil)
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

	if !slices.Equal(
		names,
		[]string{
			doctorName,
			toolCompletion,
			toolStatus,
			toolVersion,
			toolInspect,
			toolMachines,
			toolMounts,
			toolRepositories,
			toolSnapshots,
			toolPreviewBackup,
			toolPreviewConsolidation,
		},
	) {
		t.Errorf("tools = %q", names)
	}

	var answer struct {
		Snapshots []struct {
			Snapshot string `json:"snapshot"`
		} `json:"snapshots"`
		Total int `json:"total"`
	}

	text, _ := ask(t, session, toolSnapshots, map[string]any{machinesKey: []string{webName}, limitField: 1})

	err = json.Unmarshal([]byte(text), &answer)
	if err != nil || answer.Total != 2 || len(answer.Snapshots) != 1 || answer.Snapshots[0].Snapshot != "s2" {
		t.Errorf("the newest snapshot of web is %s: %v", text, err)
	}

	text, _ = ask(t, session, toolStatus, nil)
	if !strings.Contains(text, `"machine":"db"`) || !strings.Contains(text, `"machine":"web"`) ||
		!strings.Contains(text, `"latest_result":"ok"`) {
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

const repositoryConfiguration = `restic: {repository: /private/main}
secondaries:
  usb: {repository: /private/usb, protect_pending: false}
  archive: {repository: /private/archive}
`

func TestRepositoryQueries(t *testing.T) {
	t.Parallel()

	session := configuredAssistant(t, repositoryConfiguration, `case "$RESTIC_REPOSITORY" in
/private/usb) cat <<'END'
`+snapshotList+`
END
;;
/private/main) echo '[]' ;;
*) exit 12 ;;
esac`)

	text, failed := ask(t, session, toolRepositories, nil)

	const expected = `{"repositories":[{"role":"primary"},` +
		`{"protect_pending":true,"name":"archive","role":"secondary"},` +
		`{"protect_pending":false,"name":"usb","role":"secondary"}]}`

	if failed || text != expected {
		t.Errorf("repositories = %s", text)
	}

	for _, tool := range []string{toolStatus, toolSnapshots} {
		text, failed = ask(t, session, tool, map[string]string{secondaryKey: usbSecondary})
		if failed || !strings.Contains(text, webName) {
			t.Errorf("%s on usb = %s", tool, text)
		}

		text, failed = ask(t, session, tool, nil)
		if failed || strings.Contains(text, webName) {
			t.Errorf("%s on primary = %s", tool, text)
		}
	}

	for _, name := range []string{"", missingName} {
		text, failed = ask(t, session, toolInspect, map[string]string{secondaryKey: name, "snapshot": "12345678"})
		if !failed || !strings.Contains(text, "no secondary") {
			t.Errorf("inspect on %q = %s", name, text)
		}
	}
}

func TestRepositoriesCommand(t *testing.T) {
	t.Parallel()

	file := configure(t, repositoryConfiguration)
	testRuns(t, []runCase{
		{
			name:      "names",
			arguments: []string{repositoriesName, configOption, file},
			stdout:    "archive",
			stderr:    "",
			code:      0,
		},
		{
			name:      "json",
			arguments: []string{repositoriesName, configOption, file, jsonOption},
			stdout:    `"protect_pending": false`,
			stderr:    "",
			code:      0,
		},
	})
}

func TestAssistantPreviews(t *testing.T) {
	t.Parallel()

	const safe = `case " $* " in
*" snapshots "*) echo '` + snapshotList + `' ;;
*) echo "unexpected operation" >&2; exit 1 ;;
esac`

	session := configuredAssistant(t, "retention: {last: 1}", safe)

	for _, tool := range []string{toolCompletion, toolVersion} {
		text, failed := ask(t, session, tool, nil)
		if failed || text == "" || tool == toolCompletion && !strings.Contains(text, "virtkeep") {
			t.Errorf("%s = %s", tool, text)
		}
	}

	text, failed := ask(t, session, toolPreviewConsolidation, map[string]any{machinesKey: []string{webName}})
	if failed || !strings.Contains(text, "s1") || strings.Contains(text, "s2") {
		t.Errorf("preview = %s", text)
	}

	text, failed = ask(t, session, toolPreviewBackup, map[string]string{"staging": "unknown"})
	if !failed || !strings.Contains(text, "staging") {
		t.Errorf("preview accepted invalid staging: %s", text)
	}

	text, failed = ask(t, session, toolPreviewConsolidation, map[string]any{machinesKey: []string{"-dry-run=false"}})
	if !failed || !strings.Contains(text, "-dry-run=false") {
		t.Errorf("machine became a flag: %s", text)
	}
}

func TestAssistantActions(t *testing.T) {
	t.Parallel()

	session := connectAssistant(t, "{}", "exit 1", true)

	checkActionHints(t, session)
}

func TestAssistantExplicitOptions(t *testing.T) {
	t.Parallel()

	const target = "copy"

	session := connectAssistant(t, "libvirt: {socket: /nonexistent}", "echo '[]'", true)

	for _, test := range []struct {
		args map[string]string
		tool string
	}{
		{map[string]string{snapshotField: ""}, config.Verify},
		{map[string]string{"read": ""}, config.Verify},
		{map[string]string{fromField: ""}, toolSnapshots},
		{map[string]string{"to": ""}, toolSnapshots},
		{map[string]string{"max_age": ""}, toolStatus},
		{map[string]string{"max_age": ""}, toolNotifyStatus},
		{
			map[string]string{snapshotField: "", machineField: webName, "at": "1d", destinationField: target},
			restoreCommandName,
		},
		{map[string]string{snapshotField: storedID, machineField: "", destinationField: target}, restoreCommandName},
		{map[string]string{"name": "", snapshotField: storedID, destinationField: target}, restoreCommandName},
		{map[string]string{"format": "", snapshotField: storedID, destinationField: target}, restoreCommandName},
		{map[string]string{"at": "", machineField: webName, directoryField: mountDirectory}, browseName},
		{map[string]string{limitField: "", machineField: webName, directoryField: mountDirectory}, browseName},
	} {
		text, failed := ask(t, session, test.tool, test.args)
		if !failed || !strings.Contains(text, "empty") {
			t.Errorf("%s %v: %s", test.tool, test.args, text)
		}
	}

	for _, key := range []string{
		"timeout", "freeze", "powered_off", "staging", "region_size", "staging_limit", "scratch_reserve",
	} {
		text, failed := ask(t, session, toolPreviewBackup, map[string]string{key: ""})
		if !failed || !strings.Contains(text, "empty") {
			t.Errorf("empty %s: %s", key, text)
		}
	}

	for _, key := range []string{"parallel", "parallel_full"} {
		text, failed := ask(t, session, backupName, map[string]int{key: 0})
		if !failed || !strings.Contains(text, "at least one") {
			t.Errorf("zero %s: %s", key, text)
		}
	}
}

func TestAssistantBackupReason(t *testing.T) {
	t.Parallel()

	session := connectAssistant(t, "libvirt: {socket: /nonexistent}\nmachines: [{name: web}]", "exit 1", true)

	text, failed := ask(t, session, backupName, map[string]any{})
	if !failed || !strings.Contains(text, "web: connect to libvirt") {
		t.Errorf("the reason is not in %q", text)
	}
}

func checkActionHints(t *testing.T, session *mcp.ClientSession) {
	t.Helper()

	tools, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	var actions []string

	for _, tool := range tools.Tools {
		hints := tool.Annotations
		if hints != nil && !hints.ReadOnlyHint {
			actions = append(actions, tool.Name)

			if tool.Name == config.Consolidate && (hints.DestructiveHint == nil || !*hints.DestructiveHint) {
				t.Error("consolidation is destructive")
			}
		}
	}

	if !slices.Equal(
		actions,
		[]string{
			backupName,
			browseName,
			config.Consolidate,
			mountName,
			toolNotifyStatus,
			config.Prune,
			config.Replicate,
			restoreCommandName,
			toolTestNotifications,
			unmountName,
			config.Verify,
		},
	) {
		t.Errorf("actions = %v", actions)
	}
}

func TestAssistantRejectsNullSelectors(t *testing.T) {
	t.Parallel()

	called := filepath.Join(t.TempDir(), "called")
	session := connectAssistant(t, keepOne, `: > "`+called+`"; echo '[]'`, true)

	for _, tool := range []string{toolSnapshots, toolPreviewConsolidation, config.Consolidate, config.Verify} {
		for _, field := range []string{secondaryKey, machinesKey} {
			args := map[string]any{field: nil}
			if tool == config.Consolidate {
				args["confirm"] = true
			}

			text, failed := ask(t, session, tool, args)
			if !failed || !strings.Contains(text, field) {
				t.Errorf("%s with null %s: %s", tool, field, text)
			}
		}
	}

	_, err := os.Stat(called)
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected no calls to Restic, stat returned %v", err)
	}
}

func TestAssistantConfirmation(t *testing.T) {
	t.Parallel()

	const script = `case " $* " in
*" snapshots "*) echo '` + snapshotList + `' ;;
*" unlock "*|*" forget s1 "*) ;;
*) echo "unexpected operation: $*" >&2; exit 1 ;;
esac`

	session := connectAssistant(t, "retention: {last: 1}", script, true)

	input := map[string]any{"confirm": false, "prune": false, machinesKey: []string{webName}}

	text, failed := ask(t, session, config.Consolidate, input)
	if !failed || !strings.Contains(text, "confirm") {
		t.Fatalf("unconfirmed deletion: %s", text)
	}

	input["confirm"] = true

	text, failed = ask(t, session, config.Consolidate, input)
	if failed || !strings.Contains(text, "s1") || strings.Contains(text, "s2") {
		t.Errorf("consolidation: %s", text)
	}

	input[machinesKey] = []string{}

	text, failed = ask(t, session, config.Consolidate, input)
	if failed || !strings.Contains(text, "s1") {
		t.Errorf("default machine selection: %s", text)
	}

	text, failed = ask(t, session, "verify", map[string]any{"snapshot": "12345678", "all": true})
	if !failed || !strings.Contains(text, "cannot be combined") {
		t.Errorf("verification: %s", text)
	}

	text, failed = ask(t, session, config.Prune, map[string]any{secondaryKey: nil})
	if !failed || !strings.Contains(text, secondaryKey) {
		t.Errorf("prune with null secondary: %s", text)
	}
}
