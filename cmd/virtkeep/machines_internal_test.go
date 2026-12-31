package main

import (
	"io"
	"strings"
	"testing"
	"time"

	"github.com/inode64/virtkeep/internal/catalog"
)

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

	expected, err := values.expected(points, "here", map[string]string{"renamed": "live"})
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

	_, err = values.expected(points, "here", nil)
	if err == nil || !strings.Contains(err.Error(), "previous and third used the name renamed") {
		t.Errorf("ambiguous names: %v", err)
	}
}
