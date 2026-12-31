package config

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode"

	"github.com/inode64/virtkeep/internal/hypervisor"
)

const (
	// DiscoverRunning selects only active domains.
	DiscoverRunning = "running"
	// DiscoverAll selects both active and inactive domains.
	DiscoverAll = "all"
)

// Discover selects local virtual machines automatically by running state, name patterns or tags.
type Discover struct {
	// State is "running" (default) or "all".
	State   string   `yaml:"state"`
	Include []string `yaml:"include"`
	Exclude []string `yaml:"exclude"`
	// Tags requires a domain to carry at least one of these tags when non-empty.
	Tags []string `yaml:"tags"`
}

func requireDiscoverValues(options map[string]any) error {
	if options == nil {
		return fmt.Errorf(
			"%w: discover has no value: omit the key to disable discovery or write {} to use defaults",
			errInvalid,
		)
	}

	for _, key := range [...]string{"state", includeKey, excludeKey, "tags"} {
		value, found := options[key]
		if !found {
			continue
		}

		if value == nil {
			return fmt.Errorf("%w: discover.%s needs a value", errInvalid, key)
		}

		if key != "state" {
			err := checkStringList("discover."+key, value)
			if err != nil {
				return err
			}
		}
	}

	return nil
}

func checkStringList(option string, value any) error {
	items, ok := value.([]any)
	if !ok {
		return fmt.Errorf("%w: %s must be a list", errInvalid, option)
	}

	for _, item := range items {
		text, ok := item.(string)
		if !ok || text == "" {
			return fmt.Errorf("%w: %s contains an empty or null entry", errInvalid, option)
		}
	}

	return nil
}

func (c *Config) validateDiscover() error {
	if c.Discover == nil {
		return nil
	}

	switch c.Discover.State {
	case "", DiscoverRunning, DiscoverAll:
	default:
		return fmt.Errorf("%w: discover.state must be %q or %q", errInvalid, DiscoverRunning, DiscoverAll)
	}

	for _, group := range []struct {
		name     string
		patterns []string
	}{
		{includeKey, c.Discover.Include},
		{excludeKey, c.Discover.Exclude},
	} {
		err := validatePatterns(group.name, group.patterns)
		if err != nil {
			return err
		}
	}

	seen := make(map[string]bool, len(c.Discover.Tags))
	for _, tag := range c.Discover.Tags {
		if tag == "" || strings.ContainsFunc(tag, unicode.IsSpace) || seen[tag] {
			return fmt.Errorf("%w: discover.tags contains an invalid or repeated tag %q", errInvalid, tag)
		}

		seen[tag] = true
	}

	return nil
}

func validatePatterns(option string, patterns []string) error {
	seen := make(map[string]bool, len(patterns))

	for _, pattern := range patterns {
		if pattern == "" || seen[pattern] {
			return fmt.Errorf("%w: discover.%s contains an empty or repeated pattern %q", errInvalid, option, pattern)
		}

		_, err := path.Match(pattern, "")
		if err != nil {
			return fmt.Errorf("%w: discover.%s pattern %q: %w", errInvalid, option, pattern, err)
		}

		seen[pattern] = true
	}

	return nil
}

// MatchesDiscovery reports whether a local domain matches the automatic discovery filters.
func (c *Config) MatchesDiscovery(name string, running bool, tags []string) bool {
	if c.Discover == nil || slices.Contains(c.ExcludeMachines, name) {
		return false
	}

	if c.Discover.State != DiscoverAll && !running {
		return false
	}

	if len(c.Discover.Include) != 0 && !matchesAny(c.Discover.Include, name) {
		return false
	}

	if matchesAny(c.Discover.Exclude, name) {
		return false
	}

	if len(c.Discover.Tags) != 0 && !hasAnyTag(tags, c.Discover.Tags) {
		return false
	}

	return true
}

// MergeDiscovered appends matching discovered domains after explicitly configured machines without duplicates.
func (c *Config) MergeDiscovered(discovered []hypervisor.Discovered) []Machine {
	if c.Discover == nil {
		return c.Machines
	}

	merged := make([]Machine, len(c.Machines), len(c.Machines)+len(discovered))
	copy(merged, c.Machines)

	configured := make(map[string]bool, len(c.Machines))
	for _, machine := range c.Machines {
		configured[machine.Name] = true
	}

	for _, domain := range discovered {
		if configured[domain.Name] {
			continue
		}

		if c.MatchesDiscovery(domain.Name, domain.Running, domain.Tags) {
			merged = append(merged, unconfigured(domain.Name))
			configured[domain.Name] = true
		}
	}

	return merged
}

func matchesAny(patterns []string, name string) bool {
	for _, pattern := range patterns {
		matched, err := path.Match(pattern, name)
		if err == nil && matched {
			return true
		}
	}

	return false
}

func hasAnyTag(domainTags, wanted []string) bool {
	for _, tag := range domainTags {
		if slices.Contains(wanted, tag) {
			return true
		}
	}

	return false
}
