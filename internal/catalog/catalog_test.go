package catalog_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/inode64/virtkeep/internal/catalog"
	"github.com/inode64/virtkeep/internal/restic"
	"github.com/inode64/virtkeep/internal/retention"
)

const (
	webID      = "11111111-1111-1111-1111-111111111111"
	databaseID = "22222222-2222-2222-2222-222222222222"
	renamed    = "web, new"
	host       = "h1"
)

var errFake = errors.New("fake failure")

type fakeRepository struct {
	err       error
	snapshots []restic.Snapshot
}

func (r fakeRepository) Snapshots(context.Context, ...string) ([]restic.Snapshot, error) {
	return r.snapshots, r.err
}

func at(hours int) time.Time {
	return time.Date(2026, time.March, 1, hours, 0, 0, 0, time.UTC)
}

func snapshot(id, name, machine, parent string, hours, total int) restic.Snapshot {
	return restic.Snapshot{
		ID: id, Time: at(hours), Host: host, Parent: parent,
		Tags: []string{
			catalog.ProductTag, catalog.DomainTag + "=" + machine, catalog.NameTag + "=" + name,
			catalog.RunTag + "=run-" + id, restic.FilesTag + "=3",
		},
		Summary: restic.Summary{SnapshotID: "", Changed: 0, Unmodified: 0, Total: total, Stored: 0},
	}
}

func samplePoints(t *testing.T) []catalog.Point {
	t.Helper()

	points, err := catalog.Points(t.Context(), fakeRepository{err: nil, snapshots: []restic.Snapshot{
		snapshot("s3", catalog.EscapeName(renamed), webID, "s1", 3, 3),
		snapshot("s1", "web", webID, "", 1, 3),
		snapshot("s4", catalog.EscapeName(renamed), webID, "s3", 4, 1),
		snapshot("s2", "", databaseID, "", 2, 3),
	}})
	if err != nil {
		t.Fatal(err)
	}

	return points
}

func TestPoints(t *testing.T) {
	t.Parallel()

	points := samplePoints(t)

	want := []catalog.Point{
		{
			Time: at(1), Snapshot: "s1", Machine: "web", UUID: webID, Host: host, Run: "run-s1",
			Full: true, Complete: true, ExpectedFiles: 3, Partial: false, Result: "ok",
		},
		{
			// Without a name it shows the UUID.
			Time: at(2), Snapshot: "s2", Machine: databaseID, UUID: databaseID, Host: host, Run: "run-s2",
			Full: true, Complete: true, ExpectedFiles: 3, Partial: false, Result: "ok",
		},
		{
			Time: at(3), Snapshot: "s3", Machine: renamed, UUID: webID, Host: host, Run: "run-s3",
			Full: false, Complete: true, ExpectedFiles: 3, Partial: false, Result: "ok",
		},
		{
			Time: at(4), Snapshot: "s4", Machine: renamed, UUID: webID, Host: host, Run: "run-s4",
			Full: false, Complete: false, ExpectedFiles: 3, Partial: true, Result: "failed",
		},
	}
	if !slices.Equal(points, want) {
		t.Errorf("points = %+v\nwant %+v", points, want)
	}

	if got := catalog.Select(points, "web", databaseID); !slices.Equal(got, want) {
		t.Errorf("selected %+v", got)
	}

	if got := catalog.Select(points); len(got) != len(want) {
		t.Errorf("without names it selected %+v", got)
	}

	_, err := catalog.Points(t.Context(), fakeRepository{err: errFake, snapshots: nil})
	if !errors.Is(err, errFake) {
		t.Errorf("error = %v", err)
	}
}

// TestNameThatIsNotText has a tag of another program. Printed as JSON, it would hide the backups of every machine.
func TestNameThatIsNotText(t *testing.T) {
	t.Parallel()

	points, err := catalog.Points(t.Context(), fakeRepository{err: nil, snapshots: []restic.Snapshot{
		snapshot("s1", "%FF", webID, "", 1, 3),
	}})
	if err != nil || len(points) != 1 || points[0].Machine != webID {
		t.Errorf("points = %+v, %v, want the UUID as the name", points, err)
	}
}

// TestCopiedPoint reads an incremental backup from a secondary repository, where restic does not keep its parent.
func TestCopiedPoint(t *testing.T) {
	t.Parallel()

	copied := snapshot("s1", "web", webID, "", 1, 3)
	copied.Summary.Changed = 1

	points, err := catalog.Points(t.Context(), fakeRepository{err: nil, snapshots: []restic.Snapshot{copied}})
	if err != nil || len(points) != 1 || points[0].Full {
		t.Errorf("points = %+v, %v", points, err)
	}
}

func TestConflictingTagsDoNotDisplaceTheLastBackup(t *testing.T) {
	t.Parallel()

	for _, extra := range []string{"files=4", "vm=" + databaseID, "run=other"} {
		first := snapshot("s1", "web", webID, "", 1, 3)
		next := snapshot("s2", "web", webID, "", 2, 3)
		next.Tags = append(next.Tags, extra)

		points, err := catalog.Points(t.Context(), fakeRepository{err: nil, snapshots: []restic.Snapshot{first, next}})
		if err != nil || len(points) != 2 || points[1].Result != catalog.ResultUnknown {
			t.Errorf("with %q, want an unknown result: %+v, %v", extra, points, err)
		}

		var policy retention.Policy

		policy.Last = 1

		for _, history := range catalog.Machines(points) {
			if excess := policy.Excess(history, at(3)); len(excess) != 0 {
				t.Errorf("with %q, would delete %v", extra, excess)
			}
		}
	}
}

func TestCheck(t *testing.T) {
	t.Parallel()

	points := samplePoints(t)
	expect := func(name, host string, limit time.Duration) catalog.Expected {
		identifier, err := catalog.Resolve(points, name, host)
		if err != nil {
			t.Fatal(err)
		}

		return catalog.Expected{Name: name, UUID: identifier, Host: host, MaxAge: limit}
	}

	cases := map[string]struct {
		snapshot string
		state    catalog.State
		expected catalog.Expected
	}{
		"recent":           {"s3", catalog.StateRecent, expect(renamed, host, 2*time.Hour)},
		"incomplete":       {"s3", catalog.StateLate, expect(renamed, host, time.Hour)},
		"without a backup": {"", catalog.StateNever, expect("other", host, time.Hour)},
		"another host":     {"", catalog.StateNever, expect(renamed, "h2", 24*time.Hour)},
		"any host":         {"s2", catalog.StateRecent, expect(databaseID, "", 24*time.Hour)},
	}

	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := catalog.Check(points, []catalog.Expected{test.expected}, at(5))
			if len(got) != 1 || got[0].State != test.state || got[0].Snapshot != test.snapshot {
				t.Errorf("status = %+v, want %s with %q", got, test.state, test.snapshot)
			}
		})
	}
}

func TestRenamedHistory(t *testing.T) {
	t.Parallel()

	points := samplePoints(t)
	twin := points[0]
	twin.Host, twin.UUID = "h2", databaseID
	points = append(points, twin)

	for _, name := range []string{"web", renamed} {
		identifier, err := catalog.Resolve(points, name, host)
		if err != nil || identifier != webID {
			t.Fatalf("resolve %q = %s, %v", name, identifier, err)
		}

		expected := catalog.Expected{Name: name, UUID: identifier, Host: host, MaxAge: 2 * time.Hour}

		got := catalog.Check(points, []catalog.Expected{expected}, at(5))[0]
		if got.Machine != name || got.Snapshot != "s3" || got.Complete != 2 || got.Incomplete != 1 {
			t.Errorf("history of %q = %+v", name, got)
		}
	}

	twin.Host = host

	_, err := catalog.Resolve(append(points, twin), "web", host)
	if err == nil {
		t.Error("a reused local name selected two machines")
	}
}

func TestFind(t *testing.T) {
	t.Parallel()

	machines, states := []string{webID, databaseID}, []bool{true, true, false}
	points := make([]catalog.Point, 0, len(machines)*len(states))

	for index, complete := range states {
		for _, machine := range machines {
			var point catalog.Point

			point.Snapshot = machine[:8] + strconv.Itoa(index)
			point.Run = "run-" + point.Snapshot
			point.Machine, point.UUID, point.Time, point.Complete = "vm-"+machine[:1], machine, at(index), complete
			points = append(points, point)
		}
	}

	const firstName = "vm-1"

	twin := points[1]
	twin.UUID, twin.Snapshot = "other", "abcdefgh"

	cases := map[string]struct {
		before    time.Time
		reference string
		want      string
		points    []catalog.Point
	}{
		"last":                {before: time.Time{}, reference: firstName, want: "111111111", points: points},
		"by identifier":       {before: time.Time{}, reference: databaseID, want: "222222221", points: points},
		"on a date":           {before: at(0), reference: firstName, want: "111111110", points: points},
		"too early":           {before: at(-1), reference: firstName, want: "", points: points},
		"snapshot":            {before: time.Time{}, reference: "111111110", want: "111111110", points: points},
		"incomplete snapshot": {before: time.Time{}, reference: "111111112", want: "", points: points},
		"several snapshots":   {before: time.Time{}, reference: "11111111", want: "", points: points},
		"short identifier":    {before: time.Time{}, reference: "1111111", want: "", points: points},
		"unknown":             {before: time.Time{}, reference: "vm-3", want: "", points: points},
		"repeated name":       {before: time.Time{}, reference: "vm-2", want: "", points: append(points, twin)},
	}

	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := catalog.Find(test.points, test.reference, test.before)
			if got.Snapshot != test.want || (err != nil) != (test.want == "") {
				t.Errorf("found %q, %v, want %q", got.Snapshot, err, test.want)
			}
		})
	}
}

func TestMachines(t *testing.T) {
	t.Parallel()

	points := samplePoints(t)
	missingRun, missingUUID := points[0], points[1]
	missingRun.Run, missingUUID.UUID = "", ""
	points[2].Host = "another"

	source := []catalog.Point{missingUUID, points[0], points[1], missingRun, points[2], points[3]}

	groups := catalog.Machines(source)
	if len(groups) != 2 || !slices.Equal(groups[0], []catalog.Point{points[0], points[2], points[3]}) ||
		!slices.Equal(groups[1], []catalog.Point{points[1]}) {
		t.Fatalf("histories = %+v", groups)
	}

	groups[0][0].Machine = renamed

	if source[1] != points[0] {
		t.Error("grouping changed the source catalog")
	}
}

func TestEverything(t *testing.T) {
	t.Parallel()

	points := samplePoints(t)

	got := catalog.Check(points, catalog.Everything(points, 90*time.Minute), at(5))
	if len(got) != 2 {
		t.Fatalf("statuses = %+v", got)
	}

	want := catalog.Status{
		Machine: renamed, UUID: webID, Host: host, Snapshot: "s3", Last: at(3), State: catalog.StateLate,
		AgeSeconds: 7200, Complete: 2, Incomplete: 1, LatestTime: at(4), LatestResult: "failed",
	}
	if got[1] != want {
		t.Errorf("status = %+v\nwant %+v", got[1], want)
	}

	// The administrator knows the name of a machine, not its UUID.
	points = points[3:]

	got = catalog.Check(points, catalog.Everything(points, time.Hour), at(5))
	if len(got) != 1 || got[0].Machine != renamed || got[0].State != catalog.StateNever {
		t.Errorf("status without complete backups = %+v", got)
	}
}

func TestStatusPerHost(t *testing.T) {
	t.Parallel()

	points := samplePoints(t)
	moved := points[0]
	moved.Host, moved.Time, moved.Snapshot = "h2", at(5), "s5"
	unknown := moved
	unknown.Run, unknown.Machine = "", "other"
	points = append(points, moved, unknown)

	all := catalog.Everything(points, time.Hour)
	if len(all) != 2 || all[0].UUID != webID || all[0].Name != moved.Machine || all[1].UUID != databaseID {
		t.Fatalf("unexpected machines or order: %+v", all)
	}

	got := catalog.Check(points, []catalog.Expected{
		{Name: moved.Machine, UUID: webID, Host: host, MaxAge: time.Hour},
		{Name: moved.Machine, UUID: webID, Host: moved.Host, MaxAge: time.Hour},
		{Name: moved.Machine, UUID: webID, Host: "", MaxAge: time.Hour},
		{Name: moved.Machine, UUID: webID, Host: "", MaxAge: time.Minute},
	}, at(6))

	local := catalog.Status{
		Machine: moved.Machine, UUID: webID, Host: host, Snapshot: "s3", Last: at(3), State: catalog.StateLate,
		AgeSeconds: 10800, Complete: 2, Incomplete: 1, LatestTime: at(4), LatestResult: catalog.ResultFailed,
	}
	remote := catalog.Status{
		Machine: moved.Machine, UUID: webID, Host: moved.Host, Snapshot: "s5", Last: at(5), State: catalog.StateRecent,
		AgeSeconds: 3600, Complete: 1, Incomplete: 0, LatestTime: at(5), LatestResult: catalog.ResultOK,
	}
	combined := remote
	combined.Complete, combined.Incomplete = 3, 1
	late := combined
	late.State = catalog.StateLate

	if !slices.Equal(got, []catalog.Status{local, remote, combined, late}) {
		t.Errorf("unexpected statuses: %+v", got)
	}
}

func TestPending(t *testing.T) {
	t.Parallel()

	points := samplePoints(t)
	web, database := catalog.Select(points, webID), catalog.Select(points, databaseID)
	sameTime := slices.Clone(web)
	sameTime[1].Time = sameTime[0].Time
	withoutRun := web[1]
	withoutRun.Run = ""
	other := database[0]
	other.Run = web[0].Run

	cases := map[string]struct {
		points, copied []catalog.Point
		want           []string
	}{
		"empty source":             {nil, web, nil},
		"nothing copied":           {web, nil, []string{"s1", "s3"}},
		"missing source run":       {[]catalog.Point{withoutRun}, nil, nil},
		"same run on another VM":   {web, []catalog.Point{other}, []string{"s1", "s3"}},
		"shared secondary":         {points, []catalog.Point{web[0], database[0]}, []string{"s3"}},
		"another machine":          {database, web, []string{"s2"}},
		"one is missing":           {web, web[:1], []string{"s3"}},
		"deleted by retention":     {web, web[1:2], nil},
		"incomplete on secondary":  {web, web[2:], []string{"s1", "s3"}},
		"no run on secondary":      {web, []catalog.Point{withoutRun}, []string{"s1", "s3"}},
		"same time, different run": {sameTime, sameTime[:1], []string{"s3"}},
		"both runs copied":         {sameTime, sameTime[:2], nil},
	}

	for name, test := range cases {
		pending := catalog.IndexCopies(test.copied).Pending(test.points)

		got := make([]string, 0, len(pending))
		for _, point := range pending {
			got = append(got, point.Snapshot)
		}

		if !slices.Equal(got, test.want) {
			t.Errorf("%s: pending = %q, want %q", name, got, test.want)
		}
	}
}

// TestWrongClock has a backup that was made while the clock of the host was days ahead.
func TestWrongClock(t *testing.T) {
	t.Parallel()

	points := wrongClock(t, snapshot("s1", "web", webID, "", 1, 3), snapshot("s2", "web", webID, "", 2, 3))

	last, err := catalog.Find(points, "web", time.Time{})
	if err != nil || last.Snapshot != "s2" {
		t.Errorf("the last backup is %+v, %v", last, err)
	}

	pending := catalog.IndexCopies(wrongClock(t, snapshot("s1", "web", webID, "", 1, 3))).Pending(points)
	if len(pending) != 1 || pending[0].Snapshot != "s2" {
		t.Errorf("pending = %+v", pending)
	}

	for want, some := range map[string][]catalog.Point{"s2": points, "wrong": points[:1]} {
		got := catalog.Check(some, catalog.Everything(some, time.Hour), time.Now())
		if got[0].State != catalog.StateLate || got[0].Snapshot != want {
			t.Errorf("status = %+v, want late with %s", got, want)
		}
	}

	var one retention.Policy

	one.Last = 1

	excess := one.Excess(points, time.Now().UTC())
	if len(excess) != 2 || excess[0].Snapshot != "s1" || excess[1].Snapshot != "wrong" {
		t.Errorf("excess = %+v", excess)
	}
}

// wrongClock adds a backup with a date in the future.
func wrongClock(t *testing.T, snapshots ...restic.Snapshot) []catalog.Point {
	t.Helper()

	wrong := snapshot("wrong", "web", webID, "", 0, 3)
	wrong.Time = time.Now().Add(48 * time.Hour)

	points, err := catalog.Points(t.Context(), fakeRepository{err: nil, snapshots: append(snapshots, wrong)})
	if err != nil {
		t.Fatal(err)
	}

	return points
}

func TestFindRenamedMachine(t *testing.T) {
	t.Parallel()

	points := samplePoints(t)

	got, err := catalog.Find(points, renamed, at(2))
	if err != nil || got.Snapshot != "s1" {
		t.Errorf("before the rename: %v, %v", got, err)
	}

	got, err = catalog.Find(points, "web", time.Time{})
	if err != nil || got.Snapshot != "s3" {
		t.Errorf("by the original name: %v, %v", got, err)
	}

	if history := catalog.Select(points, renamed); !slices.Equal(history, catalog.Select(points, webID)) {
		t.Errorf("incomplete history: %v", history)
	}
}

func TestFindRequiresIdentity(t *testing.T) {
	t.Parallel()

	point := samplePoints(t)[0]
	point.Snapshot = "abcdefgh12345678"

	for _, missing := range []string{"run", "uuid"} {
		incomplete := point
		if missing == "run" {
			incomplete.Run = ""
		} else {
			incomplete.UUID = ""
		}

		for _, reference := range []string{point.Machine, point.UUID, point.Snapshot} {
			_, err := catalog.Find([]catalog.Point{incomplete}, reference, time.Time{})
			if err == nil {
				t.Errorf("found %q without %s", reference, missing)
			}
		}
	}
}

func TestHistory(t *testing.T) {
	t.Parallel()

	points := samplePoints(t)
	if got := catalog.History(points, at(2), at(3), false); !slices.Equal(got, points[1:3]) {
		t.Errorf("inclusive range: %+v", got)
	}

	last := catalog.History(points, time.Time{}, time.Time{}, true)
	if !slices.Equal(last, []catalog.Point{points[1], points[3]}) {
		t.Errorf("latest including incomplete: %+v", last)
	}

	web := catalog.Select(points, "web")
	if got := catalog.History(web, at(2), at(3), true); !slices.Equal(got, points[2:3]) {
		t.Errorf("old name outside range: %+v", got)
	}

	if got := catalog.History(web, at(5), time.Time{}, true); len(got) != 0 {
		t.Errorf("unexpected fallback: %+v", got)
	}
}

func TestLatestAtRangeBoundaries(t *testing.T) {
	t.Parallel()

	points := samplePoints(t)
	points[3].Time = points[2].Time

	// A later entry without a run cannot displace the database, even at the same time.
	unknown := points[1]
	unknown.Time, unknown.Run = points[3].Time, ""
	points = append(points, unknown)

	after := points[2]
	after.Time = at(4)
	points = append(points, after)

	got := catalog.History(points, at(2), at(3), true)
	if !slices.Equal(got, []catalog.Point{points[1], points[3]}) {
		t.Errorf("latest including the last tied entry: %+v", got)
	}
}

func TestUnknownResult(t *testing.T) {
	t.Parallel()

	points, err := catalog.Points(t.Context(), fakeRepository{err: nil, snapshots: []restic.Snapshot{
		snapshot("s1", "web", webID, "", 1, 3),
		snapshot("s2", "web", webID, "s1", 2, 0),
	}})
	if err != nil {
		t.Fatal(err)
	}

	status := catalog.Check(points, catalog.Everything(points, 24*time.Hour), at(3))[0]
	if points[1].Result != "unknown" || status.LatestResult != points[1].Result || status.Snapshot != "s1" ||
		status.State != catalog.StateRecent {
		t.Errorf("unknown count changed the last usable snapshot: %+v", status)
	}
}

func TestSkipped(t *testing.T) {
	t.Parallel()
	points := samplePoints(t)

	last := points[2]
	if got := last.Skipped(points, "web", time.Time{}); !slices.Equal(got, points[3:]) {
		t.Errorf("skipped after rename: %+v", got)
	}

	if len(last.Skipped(points, webID, at(3))) != 0 || len(last.Skipped(points, last.Snapshot, time.Time{})) != 0 {
		t.Error("an explicit ID or earlier cutoff reported a later interruption")
	}
}
