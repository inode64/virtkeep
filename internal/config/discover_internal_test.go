package config

import (
	"errors"
	"slices"
	"testing"
	"uuid"

	"github.com/inode64/virtkeep/internal/hypervisor"
)

func TestDiscoverValidation(t *testing.T) {
	t.Parallel()

	for name, data := range map[string]string{
		"defaults": "discover: {}",
		"full":     "discover: {state: all, include: ['web-*', 'db-?'], exclude: ['web-tmp-*'], tags: [prod, daily]}",
	} {
		t.Run("valid/"+name, func(t *testing.T) {
			t.Parallel()

			got := defaults()

			err := got.decode([]byte(data))
			if err != nil {
				t.Errorf("error = %v, want nil", err)
			}
		})
	}

	for name, data := range map[string]string{
		"null discover":  "discover: null",
		"null state":     "discover: {state: null}",
		"bad state":      "discover: {state: paused}",
		"null include":   "discover: {include: null}",
		"empty pattern":  "discover: {include: ['']}",
		"null pattern":   "discover: {exclude: [null]}",
		"bad glob":       "discover: {include: ['[unclosed']}",
		"repeat pattern": "discover: {include: ['web-*', 'web-*']}",
		"null tags":      "discover: {tags: null}",
		"space tag":      "discover: {tags: ['prod db']}",
		"repeat tag":     "discover: {tags: [prod, prod]}",
	} {
		t.Run("invalid/"+name, func(t *testing.T) {
			t.Parallel()

			got := defaults()

			err := got.decode([]byte(data))
			if !errors.Is(err, errInvalid) {
				t.Errorf("error = %v, want errInvalid", err)
			}
		})
	}
}

func TestDiscoverMatchingAndMerge(t *testing.T) {
	t.Parallel()

	cfg := defaults()

	err := cfg.decode([]byte(`
exclude_machines: [web-excluded]
discover:
  state: running
  include: ["web-*", "db-*"]
  exclude: ["*-tmp"]
  tags: [prod, backup]
machines:
  - name: web-1
    include: [vda]
`))
	if err != nil {
		t.Fatal(err)
	}

	const prodTag = "prod"

	found := []hypervisor.Discovered{
		{Name: "db-1", UUID: uuid.New(), Running: true, Tags: []string{prodTag}},
		{Name: "db-off", UUID: uuid.New(), Running: false, Tags: []string{prodTag}},
		{Name: "db-tmp", UUID: uuid.New(), Running: true, Tags: []string{prodTag}},
		{Name: "other", UUID: uuid.New(), Running: true, Tags: []string{prodTag}},
		{Name: "web-1", UUID: uuid.New(), Running: true, Tags: []string{prodTag}},
		{Name: "web-2", UUID: uuid.New(), Running: true, Tags: []string{"backup"}},
		{Name: "web-excluded", UUID: uuid.New(), Running: true, Tags: []string{prodTag}},
		{Name: "web-untagged", UUID: uuid.New(), Running: true, Tags: []string{"dev"}},
	}

	merged := cfg.MergeDiscovered(found)

	names := make([]string, 0, len(merged))
	for _, machine := range merged {
		names = append(names, machine.Name)
	}

	want := []string{"web-1", "db-1", "web-2"}
	if !slices.Equal(names, want) {
		t.Fatalf("merged = %v, want %v", names, want)
	}

	if !slices.Equal(merged[0].Disks.Include, []string{"vda"}) {
		t.Errorf("explicit machine lost disk selection: %+v", merged[0])
	}

	cfg.Discover.State = DiscoverAll
	if !cfg.MatchesDiscovery("db-off", false, []string{prodTag}) {
		t.Error("state=all should match powered-off domains")
	}
}
