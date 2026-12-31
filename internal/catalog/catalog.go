// Package catalog describes the backups that a repository contains. Nothing about them is stored in the host.
package catalog

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/inode64/virtkeep/internal/restic"
)

// These tags identify the snapshots of virtkeep.
const (
	ProductTag = "virtkeep"
	// DomainTag holds the UUID of the machine, which survives a change of name.
	DomainTag = "vm"
	// NameTag holds the name of the machine, see EscapeName.
	NameTag = "name"
	RunTag  = "run"
)

// Repository lists the snapshots. The implementation is in the restic package.
type Repository interface {
	Snapshots(ctx context.Context, tags ...string) ([]restic.Snapshot, error)
}

// Snapshot results are shared by the catalog, filters and recovery diagnostics.
const (
	ResultOK      = "ok"
	ResultFailed  = "failed"
	ResultUnknown = "unknown"
)

// Point is a state of a machine that can be restored, if it is complete.
type Point struct {
	Time     time.Time `json:"time"`
	Snapshot string    `json:"snapshot"`
	Machine  string    `json:"machine"`
	UUID     string    `json:"uuid"`
	Host     string    `json:"host"`
	Run      string    `json:"run"`
	// Result describes the recorded file count. It does not certify the contents.
	Result string `json:"result"`
	// Full tells how the data was read. Every point is independent in both cases.
	Full bool `json:"full"`
	// Complete means the stored file count matches the expected count.
	Complete bool `json:"complete"`
	// Partial is true when it is certain that files are missing, so the point can be deleted.
	Partial       bool `json:"-"`
	ExpectedFiles int  `json:"-"`
}

const (
	// MinIdentifier is the length of the short identifiers shown by Restic.
	MinIdentifier = 8

	// clockError is how much the clocks of two computers can differ.
	clockError = time.Hour
)

var (
	errAmbiguous  = errors.New("the name is not enough")
	errIncomplete = errors.New("the snapshot is incomplete")
	errNotFound   = errors.New("there is no complete backup")
)

// EscapeName returns the name of a machine as it is stored in a tag, where restic does not allow commas.
func EscapeName(name string) string { return url.QueryEscape(name) }

// Points lists the backups of all the machines, the oldest first. A clock that was wrong gives some of them a date in
// the future. They go before the others: at the end, they would hide every later backup until that day.
func Points(ctx context.Context, repository Repository) ([]Point, error) {
	snapshots, err := repository.Snapshots(ctx, ProductTag)
	if err != nil {
		return nil, fmt.Errorf("list the snapshots: %w", err)
	}

	points := make([]Point, 0, len(snapshots))

	for _, snapshot := range snapshots {
		identifier := snapshot.Tag(DomainTag)

		name, err := url.QueryUnescape(snapshot.Tag(NameTag))
		// JSON cannot carry any other text, and one name must not hide every machine.
		if err != nil || name == "" || !utf8.ValidString(name) {
			name = identifier
		}

		point := Point{
			ExpectedFiles: snapshot.ExpectedFiles(),
			Time:          snapshot.Time,
			Snapshot:      snapshot.ID,
			Machine:       name,
			UUID:          identifier,
			Host:          snapshot.Host,
			Run:           snapshot.Tag(RunTag),
			Full:          isFull(snapshot),
			Complete:      snapshot.Complete(),
			Partial:       snapshot.Partial(),
			Result:        ResultUnknown,
		}

		switch {
		case point.Partial:
			point.Result = ResultFailed
		case point.identified() && point.Complete:
			point.Result = ResultOK
		}

		points = append(points, point)
	}

	slices.SortStableFunc(points, func(a, b Point) int { return a.Time.Compare(b.Time) })

	now := time.Now()
	future := slices.IndexFunc(points, func(point Point) bool { return IsFuture(point.Time, now) })

	if future >= 0 {
		points = slices.Concat(points[future:], points[:future])
	}

	return points, nil
}

// Restic forgets the parent when it copies a snapshot to another repository, but not how the files compared with it.
// Every backup has at least a manifest, which always changes.
func isFull(snapshot restic.Snapshot) bool {
	return snapshot.Parent == "" && snapshot.Summary.Changed+snapshot.Summary.Unmodified == 0
}

// IsFuture reports whether the catalog treats a timestamp as unreliable because of clock skew.
func IsFuture(moment, now time.Time) bool { return moment.After(now.Add(clockError)) }

// Matches reports whether the machine had this name or UUID when the backup was made.
func (p Point) Matches(name string) bool {
	return name == p.Machine || name == p.UUID
}

// Skipped reports only newer points in the same machine's history within the requested cutoff.
// An explicit snapshot ID never falls back to another point.
func (p Point) Skipped(points []Point, reference string, before time.Time) []Point {
	if !slices.ContainsFunc(points, func(other Point) bool {
		return other.identified() && other.UUID == p.UUID && other.Matches(reference)
	}) {
		return nil
	}

	var skipped []Point

	for _, point := range slices.Backward(points) {
		if point.Snapshot == p.Snapshot {
			break
		}

		if !point.Complete && point.inHistory(p.UUID, before) {
			skipped = append(skipped, point)
		}
	}

	return skipped
}

func (p Point) identified() bool { return p.UUID != "" && p.Run != "" }

// A recovery and its report of skipped snapshots share the same inclusive cutoff.
func (p Point) inHistory(uuid string, before time.Time) bool {
	return p.identified() && p.UUID == uuid && (before.IsZero() || !p.Time.After(before))
}

// Select includes the whole history of every UUID that used one of the names. Without filters it lists all points.
func Select(points []Point, machines ...string) []Point {
	if len(machines) == 0 {
		return points
	}

	names := make(map[string]bool, len(machines))
	for _, name := range machines {
		names[name] = true
	}

	identifiers := make(map[string]bool)

	for _, point := range points {
		if point.identified() && (names[point.Machine] || names[point.UUID]) {
			identifiers[point.UUID] = true
		}
	}

	return filter(points, func(point Point) bool {
		return point.identified() && identifiers[point.UUID]
	})
}

// History preserves catalog order and includes incomplete points, unlike a recovery selection.
// Apply it after Select so that renames outside the range still identify the right machines.
func History(points []Point, start, end time.Time, latest bool) []Point {
	inRange := func(point Point) bool {
		return (start.IsZero() || !point.Time.Before(start)) && (end.IsZero() || !point.Time.After(end))
	}

	if !latest {
		if start.IsZero() && end.IsZero() {
			return points
		}

		return filter(points, inRange)
	}

	seen := make(map[string]bool)

	var result []Point

	for _, point := range slices.Backward(points) {
		if point.identified() && !seen[point.UUID] && inRange(point) {
			result = append(result, point)
			seen[point.UUID] = true
		}
	}

	slices.Reverse(result)

	return result
}

// Collect indices first so even a sparse result needs neither a full clone nor repeated copies of large points.
func filter(points []Point, keep func(Point) bool) []Point {
	var indices []int

	for index, point := range points {
		if keep(point) {
			indices = append(indices, index)
		}
	}

	selected := make([]Point, len(indices))
	for index, position := range indices {
		selected[index] = points[position]
	}

	return selected
}

// Find returns the newest complete backup of a machine that was made before a moment, which can be zero for the last
// one. Instead of a machine, the reference can be the start of the identifier of a snapshot.
func Find(points []Point, reference string, before time.Time) (Point, error) {
	return findReference(points, reference, before, before.IsZero())
}

// FindMachine only accepts a name or UUID, even if it looks like a snapshot prefix.
func FindMachine(points []Point, reference string, before time.Time) (Point, error) {
	return findReference(points, reference, before, false)
}

func findReference(points []Point, reference string, before time.Time, allowSnapshot bool) (Point, error) {
	identifier, err := Resolve(points, reference, "")
	if err != nil {
		return Point{}, err
	}

	if identifier == "" && allowSnapshot {
		return FindSnapshot(points, reference)
	}

	for _, point := range slices.Backward(points) {
		if point.Complete && point.inHistory(identifier, before) {
			return point, nil
		}
	}

	return Point{}, fmt.Errorf("%w: %s", errNotFound, reference)
}

// FindSnapshot requires a unique snapshot prefix, even if a machine has the same name.
func FindSnapshot(points []Point, start string) (Point, error) {
	point, err := LookupSnapshot(points, start)
	if err == nil && !point.Complete {
		return Point{}, fmt.Errorf("%w: %s", errIncomplete, start)
	}

	return point, err
}

// LookupSnapshot also resolves incomplete snapshots for explicit diagnostics and salvage.
func LookupSnapshot(points []Point, start string) (Point, error) {
	if len(start) < MinIdentifier {
		return Point{}, fmt.Errorf("%w: %s", errNotFound, start)
	}

	var match Point

	for _, point := range points {
		if !strings.HasPrefix(point.Snapshot, start) {
			continue
		}

		if match.Snapshot != "" {
			return Point{}, fmt.Errorf("%w: several snapshots start with %s", errAmbiguous, start)
		}

		match = point
	}

	if !match.identified() {
		return Point{}, fmt.Errorf("%w: %s", errNotFound, start)
	}

	return match, nil
}

// State tells whether a machine has a recent backup.
type State string

// The possible states.
const (
	StateRecent State = "ok"
	StateLate   State = "late"
	StateNever  State = "never"
)

// Expected is a machine that should have backups.
type Expected struct {
	Name string
	UUID string
	// Host is the one that makes the backups: another one that uses the same repository can have a machine with the
	// same name. It is empty when it does not matter.
	Host   string
	MaxAge time.Duration
}

// Status summarizes the backups of a machine.
type Status struct {
	// The latest snapshot can be incomplete even when the last usable backup is recent.
	LatestTime   time.Time `json:"latest_time,omitzero"`
	LatestResult string    `json:"latest_result,omitzero"`
	// Last is the time of the newest complete backup. It is zero when there is none.
	Last     time.Time `json:"last,omitzero"`
	Machine  string    `json:"machine"`
	UUID     string    `json:"uuid,omitzero"`
	Host     string    `json:"host,omitzero"`
	Snapshot string    `json:"snapshot,omitzero"`
	State    State     `json:"state"`
	// AgeSeconds is the time since the newest complete backup.
	AgeSeconds int64 `json:"age_seconds,omitzero"`
	Complete   int   `json:"complete"`
	Incomplete int   `json:"incomplete"`
}

// Age returns the time since the newest complete backup.
func (s Status) Age() time.Duration { return time.Duration(s.AgeSeconds) * time.Second }

// Replica indexes one secondary for all the machines under consideration.
type Replica struct {
	now    time.Time
	newest map[string]time.Time
	runs   map[execution]bool
}

type execution struct {
	uuid string
	run  string
}

func (p Point) execution() execution { return execution{uuid: p.UUID, run: p.Run} }

// IndexCopies takes one clock reading for both sides of the comparison.
func IndexCopies(copied []Point) Replica {
	replica := Replica{now: time.Now(), newest: make(map[string]time.Time), runs: make(map[execution]bool, len(copied))}

	for _, point := range copied {
		if !point.replicable(replica.now) {
			continue
		}

		replica.runs[point.execution()] = true
		if point.Time.After(replica.newest[point.UUID]) {
			replica.newest[point.UUID] = point.Time
		}
	}

	return replica
}

func (p Point) replicable(now time.Time) bool {
	return p.identified() && p.Complete && !IsFuture(p.Time, now)
}

// Pending returns the backups to copy, oldest first. Retention may have deleted anything older than
// the newest complete copy. When times coincide, only the run identifies which backups arrived.
func (r Replica) Pending(points []Point) []Point {
	return filter(points, func(point Point) bool {
		return point.replicable(r.now) && !point.Time.Before(r.newest[point.UUID]) && !r.runs[point.execution()]
	})
}

// Machines groups the points by machine. The last point in each group has the most recently stored name.
func Machines(points []Point) [][]Point {
	positions := make(map[string]int)
	sizes := make([]int, 0)

	// Count first so growing a long history never copies its points repeatedly.
	for _, point := range points {
		if !point.identified() {
			// It has the tag of this program, but another one made it.
			continue
		}

		index, found := positions[point.UUID]
		if !found {
			index = len(sizes)
			positions[point.UUID] = index

			sizes = append(sizes, 0)
		}

		sizes[index]++
	}

	groups := make([][]Point, len(sizes))
	for index, size := range sizes {
		groups[index] = make([]Point, 0, size)
	}

	for _, point := range points {
		if point.identified() {
			index := positions[point.UUID]
			groups[index] = append(groups[index], point)
		}
	}

	return groups
}

func (p Point) identifiedOn(host string) bool {
	return p.identified() && (host == "" || p.Host == host)
}

// Resolve finds the UUID behind a name in the history of one host. A reused name is unsafe for retention.
func Resolve(points []Point, name, host string) (string, error) {
	var identifier string

	for _, point := range points {
		if !point.identifiedOn(host) || !point.Matches(name) {
			continue
		}

		if identifier != "" && point.UUID != identifier {
			return "", ambiguousName(name, identifier, point.UUID)
		}

		identifier = point.UUID
	}

	return identifier, nil
}

// ResolveNames looks up several names in one host's history in a single pass.
func ResolveNames(points []Point, names []string, host string) (map[string]string, error) {
	identifiers := make(map[string]string, len(names))
	if len(names) == 0 {
		return identifiers, nil
	}

	for _, name := range names {
		identifiers[name] = ""
	}

	conflicts := make(map[string]string)
	record := func(name, uuid string) {
		first, wanted := identifiers[name]
		switch {
		case !wanted:
			return
		case first == "":
			identifiers[name] = uuid
		case first != uuid && conflicts[name] == "":
			conflicts[name] = uuid
		}
	}

	for _, point := range points {
		if point.identifiedOn(host) {
			record(point.Machine, point.UUID)
			record(point.UUID, point.UUID)
		}
	}

	// Report the first ambiguous name in configuration order, not snapshot order.
	for _, name := range names {
		if other := conflicts[name]; other != "" {
			return nil, ambiguousName(name, identifiers[name], other)
		}
	}

	return identifiers, nil
}

func ambiguousName(name, first, other string) error {
	return fmt.Errorf("%w: %s and %s used the name %s", errAmbiguous, first, other, name)
}

// Everything expects a backup of each machine that has ever had one.
func Everything(points []Point, maxAge time.Duration) []Expected {
	machines := make([]Expected, 0)
	positions := make(map[string]int)

	// Preserve the first appearance of each UUID but use its most recent name.
	for _, point := range points {
		if !point.identified() {
			continue
		}

		if index, found := positions[point.UUID]; found {
			machines[index].Name = point.Machine

			continue
		}

		positions[point.UUID] = len(machines)
		machines = append(machines, Expected{Name: point.Machine, UUID: point.UUID, Host: "", MaxAge: maxAge})
	}

	return machines
}

// Check compares the backups with what is expected at the given time.
func Check(points []Point, expected []Expected, now time.Time) []Status {
	statuses := make([]Status, len(expected))
	// The same UUID can be monitored on a specific host and across all hosts.
	positions := make(map[string][]int, len(expected))

	for index, machine := range expected {
		positions[machine.UUID] = append(positions[machine.UUID], index)
		statuses[index] = Status{
			Machine: machine.Name, State: StateNever, Last: time.Time{}, UUID: "", Host: machine.Host, Snapshot: "",
			AgeSeconds: 0, Complete: 0, Incomplete: 0, LatestTime: time.Time{}, LatestResult: "",
		}
	}

	for _, point := range points {
		if !point.identified() {
			continue
		}

		for _, index := range positions[point.UUID] {
			if host := expected[index].Host; host == "" || host == point.Host {
				recordPoint(&statuses[index], point)
			}
		}
	}

	for index, machine := range expected {
		checkAge(&statuses[index], now, machine.MaxAge)
	}

	slices.SortStableFunc(statuses, func(a, b Status) int { return cmp.Compare(a.Machine, b.Machine) })

	return statuses
}

func recordPoint(status *Status, point Point) {
	status.UUID = point.UUID
	status.LatestTime, status.LatestResult = point.Time, point.Result

	if !point.Complete {
		status.Incomplete++

		return
	}

	status.Complete++
	status.Last, status.Host, status.Snapshot = point.Time, point.Host, point.Snapshot
}

func checkAge(status *Status, now time.Time, maxAge time.Duration) {
	if status.Complete == 0 {
		return
	}

	age := now.Sub(status.Last)
	status.AgeSeconds = int64(age / time.Second)
	status.State = StateRecent

	if age > maxAge || IsFuture(status.Last, now) {
		status.State = StateLate
	}
}
