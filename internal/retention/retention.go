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
	Last    int `yaml:"last"`
	Hourly  int `yaml:"hourly"`
	Daily   int `yaml:"daily"`
	Weekly  int `yaml:"weekly"`
	Monthly int `yaml:"monthly"`
	Yearly  int `yaml:"yearly"`
}

// IsZero reports that nobody has chosen a policy.
func (p Policy) IsZero() bool { return p == Policy{} }

// Validate rejects a policy that makes no sense.
func (p Policy) Validate() error {
	for _, count := range []int{p.Last, p.Hourly, p.Daily, p.Weekly, p.Monthly, p.Yearly} {
		if count < 0 {
			return fmt.Errorf("%w: a count is negative", errPolicy)
		}
	}

	return nil
}

// rule keeps the newest backup of each period, until it has enough.
type rule struct {
	period func(time.Time) string
	last   string
	count  int
}

func (r *rule) keeps(moment time.Time) bool {
	period := r.period(moment)
	if r.count == 0 || period == r.last {
		return false
	}

	r.count--
	r.last = period

	return true
}

func format(layout string) func(time.Time) string {
	return func(moment time.Time) string { return moment.Format(layout) }
}

// Excess returns the backups of one machine that can be deleted. The newest complete one is always kept, because the
// next incremental starts from it. The partial ones are useless, and never count as one of those to keep.
func (p Policy) Excess(points []catalog.Point, location *time.Location) []catalog.Point {
	newest := slices.SortedStableFunc(slices.Values(points), func(a, b catalog.Point) int {
		return b.Time.Compare(a.Time)
	})
	rules := p.rules()
	first := true

	return slices.DeleteFunc(newest, func(point catalog.Point) bool {
		if !point.Complete {
			return !point.Partial
		}

		keep := first
		first = false

		for index := range rules {
			// Every rule has to see it, also when another one already keeps it.
			if rules[index].keeps(point.Time.In(location)) {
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
		{period: func(moment time.Time) string { return moment.Format(time.RFC3339Nano) }, last: "", count: p.Last},
		{period: format("2006-01-02 15 -0700"), last: "", count: p.Hourly},
		{period: format(time.DateOnly), last: "", count: p.Daily},
		{period: week, last: "", count: p.Weekly},
		{period: format("2006-01"), last: "", count: p.Monthly},
		{period: format("2006"), last: "", count: p.Yearly},
	}
}
