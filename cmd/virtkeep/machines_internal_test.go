package main

import (
	"io"
	"strings"
	"testing"
	"time"

	"github.com/inode64/virtkeep/internal/catalog"
)

func TestStatusRejectsTwoNamesForOneMachine(t *testing.T) {
	t.Parallel()

	const conflict = "site and web both refer to u1"

	address, received := warningReceiver(t)
	configuration := "machines: [{name: site}, {name: web}]\nbackup: {max_age: 1000000h}\n" +
		"notifiers: {hook: {type: webhook, webhook: '" + address + "'}}"

	code, _, output := maintenance(t, statusName, configuration, "-json", "-notify")
	if code != exitFailure || !strings.Contains(output, conflict) || strings.Contains(output, `"state"`) {
		t.Errorf("exit %d, want the identity conflict without any status rows", code)
	}

	select {
	case message := <-received:
		if message.Event != eventLate || !strings.Contains(message.Text, conflict) {
			t.Error("the alert did not identify the conflicting names")
		}
	default:
		t.Error("missing alert for unknown backup age")
	}
}

func TestStatusKeepsUnresolvedMachines(t *testing.T) {
	t.Parallel()

	const machines = "machines: [{name: missing}, {name: web}, {name: absent}]"

	code, _, output := maintenance(t, statusName, machines, "-json")
	if code != exitFailure || strings.Count(output, `"state": "never"`) != 2 ||
		!strings.Contains(output, `"complete": 2`) {
		t.Errorf("exit %d, want two missing machines and the full history of the renamed machine", code)
	}
}

func TestExpectedWithoutLibvirt(t *testing.T) {
	t.Parallel()

	values := newSettings(statusName, io.Discard)
	file := configure(t, `
backup: {max_age: 12h}
machines:
  - {name: renamed, max_age: 2h}
  - {name: old}
  - {name: other}
  - {name: by-id}
`)

	err := values.parse([]string{configOption, file})
	if err != nil {
		t.Fatal(err)
	}

	var points []catalog.Point

	add := func(name, uuid, host, run string) {
		var point catalog.Point

		point.Machine, point.UUID, point.Host, point.Run = name, uuid, host, run
		points = append(points, point)
	}

	add("renamed", "previous", "here", "a")
	add("renamed", "second", "here", "")
	add("old", "first", "here", "c")
	add("new", "first", "here", "d")
	add("other", "foreign", "there", "e")
	add("other", "unknown", "here", "")
	add("same", "by-id", "here", "f")

	expected, err := values.expected(values.Machines, points, "here", map[string]string{"renamed": "live"})
	if err != nil {
		t.Fatal(err)
	}

	for index, uuid := range []string{"live", "first", "", "by-id"} {
		machine := expected[index]
		if machine.Name != values.Machines[index].Name || machine.UUID != uuid || machine.Host != "here" {
			t.Errorf("machine %d: %+v, want UUID %q", index, machine, uuid)
		}
	}

	if expected[0].MaxAge != 2*time.Hour || expected[1].MaxAge != 12*time.Hour {
		t.Errorf("age limits: %+v", expected)
	}

	// Report the first ambiguous name in configuration order, even when its conflict appeared last.
	add("old", "another", "here", "g")
	add("renamed", "third", "here", "h")

	_, err = values.expected(values.Machines, points, "here", nil)
	if err == nil || !strings.Contains(err.Error(), "previous and third used the name renamed") {
		t.Errorf("ambiguous names: %v", err)
	}
}
