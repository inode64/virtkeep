// Package retention decides which backups are kept.
package retention

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/inode64/virtkeep/internal/catalog"
)

var errPolicy = errors.New("invalid retention")

// Policy says how many backups of each machine are kept. For each period it keeps the newest backup of the last ones
// that have any, so a machine that has been off for months does not lose its backups.
type Policy struct {
	KeepIncomplete time.Duration `yaml:"keep_incomplete"`
	Last           int           `yaml:"last"`
	Hourly         int           `yaml:"hourly"`
	Daily          int           `yaml:"daily"`
	Weekly         int           `yaml:"weekly"`
	Monthly        int           `yaml:"monthly"`
	Yearly         int           `yaml:"yearly"`
}

// IsZero reports that nobody has chosen a policy.
func (p Policy) IsZero() bool { return p == Policy{} }

// Validate rejects a policy that makes no sense.
func (p Policy) Validate() error {
	if p.KeepIncomplete < 0 {
		return fmt.Errorf("%w: keep_incomplete cannot be negative", errPolicy)
	}

	var hasCount bool

	for _, count := range []int{p.Last, p.Hourly, p.Daily, p.Weekly, p.Monthly, p.Yearly} {
		if count < 0 {
			return fmt.Errorf("%w: a count is negative", errPolicy)
		}

		hasCount = hasCount || count > 0
	}

	if p.KeepIncomplete > 0 && !hasCount {
		return fmt.Errorf("%w: keep_incomplete requires a positive retention count", errPolicy)
	}

	return nil
}

// rule keeps the newest backup of each period, until it has enough.
type rule struct {
	period func(time.Time) string
	seen   map[string]struct{}
	count  int
}

func newRule(count int, period func(time.Time) string) rule {
	var seen map[string]struct{}

	if count != 0 {
		seen = make(map[string]struct{})
	}

	return rule{period: period, seen: seen, count: count}
}

func (r *rule) keeps(moment time.Time) bool {
	if r.count == 0 {
		return false
	}

	// The catalog moves future points to the front, so a period can occur in two separate runs.
	period := r.period(moment)
	if _, found := r.seen[period]; found {
		return false
	}

	r.count--
	r.seen[period] = struct{}{}

	return true
}

func format(layout string) func(time.Time) string {
	return func(moment time.Time) string { return moment.Format(layout) }
}

// Excess returns which of the backups of one machine, which are in order, can be deleted. The newest complete one is
// always kept, because the next incremental starts from it. Recent partial backups can be kept for salvage without
// displacing complete ones. The operator's time zone determines the boundaries of calendar periods.
func (p Policy) Excess(points []catalog.Point, now time.Time) []catalog.Point {
	newest := slices.Clone(points)
	slices.Reverse(newest)

	rules := p.rules()
	complete := 0

	return slices.DeleteFunc(newest, func(point catalog.Point) bool {
		if !point.Complete {
			return !point.Partial ||
				p.KeepIncomplete > 0 && (point.Time.IsZero() || point.Time.Add(p.KeepIncomplete).After(now))
		}

		// Different snapshots can have the same timestamp.
		complete++
		keep := complete <= max(1, p.Last)
		local := point.Time.In(now.Location())

		for index := range rules {
			// Every rule has to see it, also when another one already keeps it.
			if rules[index].keeps(local) {
				keep = true
			}
		}

		return keep
	})
}

func (p Policy) rules() []rule {
	week := func(moment time.Time) string {
		year, number := moment.ISOWeek()

		return fmt.Sprint(year, "-", number)
	}

	return []rule{
		newRule(p.Hourly, format("2006-01-02 15 -0700")),
		newRule(p.Daily, format(time.DateOnly)),
		newRule(p.Weekly, week),
		newRule(p.Monthly, format("2006-01")),
		newRule(p.Yearly, format("2006")),
	}
}
