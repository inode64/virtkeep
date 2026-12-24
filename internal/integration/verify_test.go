//go:build integration

package integration_test

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestVerify damages the stored data, which only a check that reads it can notice.
func TestVerify(t *testing.T) {
	t.Parallel()

	machine := newConfiguredLab(t)
	machine.configure()
	machine.write("vda", 2*regionSize, block, 3)

	snapshot := machine.backUp(kindFull)

	verify := func(arguments ...string) (string, error) {
		// The configuration also has a machine without backups, which is another failure.
		arguments = slices.Concat([]string{"verify", "-config", machine.file}, arguments, []string{machine.name})
		output, err := machine.process(machine.binary, arguments...).CombinedOutput()

		return string(output), err
	}

	report, err := verify("-restore", "-read", "100%")
	if err != nil || !strings.Contains(report, snapshot) {
		t.Fatalf("verify: %v\n%s", err, report)
	}

	machine.damage()

	report, err = verify()
	if err != nil {
		t.Errorf("the damage is inside a file, so nobody has to notice it yet: %v\n%s", err, report)
	}

	for _, argument := range []string{"-restore", "-read=100%"} {
		report, err = verify(argument)
		if err == nil {
			t.Errorf("verify %s did not notice the damage:\n%s", argument, report)
		}
	}
}

// damage changes a byte of the largest stored region, which is not read to open the repository.
func (l *configuredLab) damage() {
	l.t.Helper()

	restic := func(arguments ...string) string {
		return l.command("restic", append(arguments, "--repo", l.repository, "--password-file", l.password)...)
	}

	var index struct {
		Packs []struct {
			ID    string `json:"id"`
			Blobs []struct {
				Type   string `json:"type"`
				Offset int64  `json:"offset"`
				Length int64  `json:"length"`
				Size   int64  `json:"uncompressed_length"`
			} `json:"blobs"`
		} `json:"packs"`
	}

	identifier := strings.TrimSpace(restic("list", "index"))
	check(l.t, json.Unmarshal([]byte(restic("cat", "index", identifier)), &index))

	var (
		pack            string
		position, large int64
	)

	for _, candidate := range index.Packs {
		for _, blob := range candidate.Blobs {
			if blob.Type == "data" && blob.Size > large {
				pack, position, large = candidate.ID, blob.Offset+blob.Length/2, blob.Size
			}
		}
	}

	if pack == "" {
		l.t.Fatal("the repository has no data")
	}

	path := filepath.Join(l.repository, "data", pack[:2], pack)
	data := readFile(l.t, path)
	data[position] ^= 0xff

	check(l.t, os.Chmod(path, 0o600))
	check(l.t, os.WriteFile(path, data, 0o600))
}

func TestVerifyHistory(t *testing.T) {
	t.Parallel()

	machine := newConfiguredLab(t)
	machine.configure()
	machine.write("vda", 0, block, 1)
	first := machine.backUp(kindFull)
	machine.write("vda", 0, block, 2)
	last := machine.backUp(kindIncremental)

	verify := func(arguments ...string) string {
		t.Helper()

		return machine.command(
			machine.binary,
			slices.Concat([]string{"verify", configFlag, machine.file}, arguments)...,
		)
	}

	if latest := verify(machine.name); !strings.Contains(latest, last) || strings.Contains(latest, first) {
		t.Fatalf("latest backup:\n%s", latest)
	}

	one := verify("-restore", "-snapshot", first[:8])
	if !strings.Contains(one, first) || strings.Contains(one, last) {
		t.Fatalf("one backup by prefix:\n%s", one)
	}

	all := verify("-all", "-restore", machine.name)
	if !strings.Contains(all, first) || !strings.Contains(all, last) {
		t.Fatalf("all backups:\n%s", all)
	}
}
