package retention_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/inode64/virtkeep/internal/catalog"
	"github.com/inode64/virtkeep/internal/retention"
)

// series returns complete backups, one at each time, named by their position.
func series(times ...time.Time) []catalog.Point {
	points := make([]catalog.Point, 0, len(times))

	for index, moment := range times {
		var point catalog.Point

		point.Time, point.Complete, point.Snapshot = moment, true, string(rune('a'+index))
		points = append(points, point)
	}

	return points
}

func every(period time.Duration, count int) []time.Time {
	start := time.Date(2026, time.January, 1, 0, 30, 0, 0, time.UTC)
	times := make([]time.Time, 0, count)

	for index := range count {
		times = append(times, start.Add(time.Duration(index)*period))
	}

	return times
}

func policy(change func(*retention.Policy)) retention.Policy {
	var result retention.Policy

	change(&result)

	return result
}

// kept returns the names of what remains, the oldest first.
func kept(chosen retention.Policy, points []catalog.Point) string {
	excess := chosen.Excess(points, time.Time{})

	var names []string

	for _, point := range points {
		if !slices.Contains(excess, point) {
			names = append(names, point.Snapshot)
		}
	}

	return strings.Join(names, "")
}

func TestExcess(t *testing.T) {
	t.Parallel()

	const day = 24 * time.Hour

	cases := map[string]struct {
		want   string
		points []catalog.Point
		policy retention.Policy
	}{
		"last":         {"de", series(every(day, 5)...), policy(func(p *retention.Policy) { p.Last = 2 })},
		"same instant": {"bc", series(every(0, 3)...), policy(func(p *retention.Policy) { p.Last = 2 })},
		"nothing":      {"e", series(every(day, 5)...), policy(func(*retention.Policy) {})},
		// Two backups an hour, the first of them at half past.
		"hourly": {"acef", series(every(30*time.Minute, 6)...), policy(func(p *retention.Policy) { p.Hourly = 4 })},
		"daily":  {"fh", series(every(12*time.Hour, 8)...), policy(func(p *retention.Policy) { p.Daily = 2 })},
		// The first of January of 2026 is a Thursday.
		"weekly":  {"dkl", series(every(day, 12)...), policy(func(p *retention.Policy) { p.Weekly = 3 })},
		"monthly": {"bce", series(every(20*day, 5)...), policy(func(p *retention.Policy) { p.Monthly = 3 })},
		"yearly":  {"bd", series(every(200*day, 4)...), policy(func(p *retention.Policy) { p.Yearly = 5 })},
		"several": {
			"hij", series(every(12*time.Hour, 10)...),
			policy(func(p *retention.Policy) { p.Last, p.Daily, p.Weekly = 3, 2, 2 }),
		},
		"none": {"", nil, policy(func(p *retention.Policy) { p.Last = 1 })},
	}

	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if got := kept(test.policy, test.points); got != test.want {
				t.Errorf("kept %q, want %q", got, test.want)
			}
		})
	}
}

// TestIncompleteBackups checks that an incomplete backup never takes the place of a good one.
func TestIncompleteBackups(t *testing.T) {
	t.Parallel()

	points := series(every(time.Hour, 5)...)
	points[1].Complete, points[4].Complete = false, false
	points[1].Partial, points[4].Partial = true, true

	if got := kept(policy(func(p *retention.Policy) { p.Last = 2 }), points); got != "cd" {
		t.Errorf("kept %q, want the last two complete ones", got)
	}

	if got := kept(policy(func(*retention.Policy) {}), points); got != "d" {
		t.Errorf("kept %q, want the last complete one", got)
	}
}

// TestUnknownBackup checks that a backup that cannot be verified is neither deleted nor trusted.
func TestUnknownBackup(t *testing.T) {
	t.Parallel()

	points := series(every(time.Hour, 4)...)
	points[3].Complete = false

	if got := kept(policy(func(p *retention.Policy) { p.Last = 1 }), points); got != "cd" {
		t.Errorf("kept %q, want the last complete one and the unknown one", got)
	}
}

func TestDaysAreLocal(t *testing.T) {
	t.Parallel()

	// The same day in UTC, but not one hour to the east.
	points := series(
		time.Date(2026, time.March, 1, 22, 0, 0, 0, time.UTC), time.Date(2026, time.March, 1, 23, 30, 0, 0, time.UTC),
	)
	daily := policy(func(p *retention.Policy) { p.Daily = 2 })

	if excess := daily.Excess(points, points[1].Time.In(time.FixedZone("east", 3600))); len(excess) != 0 {
		t.Errorf("deleted %+v", excess)
	}

	if excess := daily.Excess(points, time.Time{}); len(excess) != 1 {
		t.Errorf("deleted %+v, want the first one", excess)
	}
}

func TestValidate(t *testing.T) {
	t.Parallel()

	negative := policy(func(p *retention.Policy) { p.Weekly = -1 })
	if negative.Validate() == nil || negative.IsZero() {
		t.Error("a negative count was accepted")
	}

	if empty := policy(func(*retention.Policy) {}); empty.Validate() != nil || !empty.IsZero() {
		t.Error("the empty policy was rejected")
	}
}

func TestNonAdjacentPeriods(t *testing.T) {
	t.Parallel()

	// The catalog moves future snapshots ahead of the others, splitting a calendar period in two.
	current := time.Date(2026, time.December, 24, 12, 0, 0, 0, time.UTC)
	points := series(current.Add(30*time.Minute), current.AddDate(-1, 0, 0), current)

	for _, rule := range []retention.Policy{
		policy(func(p *retention.Policy) { p.Hourly = 3 }),
		policy(func(p *retention.Policy) { p.Daily = 3 }),
		policy(func(p *retention.Policy) { p.Weekly = 3 }),
		policy(func(p *retention.Policy) { p.Monthly = 3 }),
		policy(func(p *retention.Policy) { p.Yearly = 3 }),
	} {
		if got := kept(rule, points); got != "bc" {
			t.Errorf("%+v kept %q, want bc", rule, got)
		}
	}
}

func TestSalvagePeriod(t *testing.T) {
	t.Parallel()

	points := series(every(time.Hour, 7)...)
	for _, index := range []int{1, 3, 4, 5, 6} {
		points[index].Complete, points[index].Partial = false, true
	}

	now := points[5].Time
	points[5].Time = time.Time{}

	chosen := policy(func(p *retention.Policy) { p.Last, p.KeepIncomplete = 1, 2*time.Hour })

	err := chosen.Validate()
	if err != nil {
		t.Fatal(err)
	}

	got := chosen.Excess(points, now)
	if !slices.Equal(got, []catalog.Point{points[3], points[1], points[0]}) {
		t.Errorf("wrong expiration at the grace period boundary: %+v", got)
	}

	chosen.Last = 0
	if chosen.Validate() == nil {
		t.Error("a grace period alone must not enable deletion of complete backups")
	}

	chosen.Last, chosen.KeepIncomplete = 1, -time.Hour
	if chosen.Validate() == nil {
		t.Error("accepted a negative grace period")
	}
}
