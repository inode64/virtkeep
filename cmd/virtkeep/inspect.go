package main

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/inode64/virtkeep/internal/catalog"
	"github.com/inode64/virtkeep/internal/config"
	"github.com/inode64/virtkeep/internal/hypervisor"
)

const (
	// Restic insists for a long time before it says that a remote repository does not answer.
	repositoryLimit = time.Minute

	noValue  = "-"
	yesValue = "yes"
)

var (
	errNoAnswer = errors.New("the repository does not answer")
	errLate     = errors.New("these machines do not have a recent backup")
)

func listCommand(ctx context.Context, arguments []string, stdout, stderr io.Writer) error {
	values := newSettings(listName, stderr)
	values.addLibvirt()
	asJSON := values.addJSON()

	err := values.parseExactly(0, arguments)
	if err != nil {
		return err
	}

	machines, err := values.machines(ctx)
	if err != nil {
		return err
	}

	if *asJSON {
		return writeJSON(stdout, machines)
	}

	table := newTable(stdout, "MACHINE", "STATE", "CONFIGURED", "DISK", "FORMAT", "SIZE", "BACKUP", "SOURCE")

	for _, machine := range machines {
		state, configured := "off", "no"
		if machine.Running {
			state = "running"
		}

		if machine.Configured {
			configured = yesValue
		}

		if len(machine.Disks) == 0 {
			table.row(machine.Name, state, configured, noValue, noValue, noValue, noValue, noValue)
		}

		for _, disk := range machine.Disks {
			backup := yesValue
			if disk.Whole {
				backup = "yes, always read whole"
			}

			table.row(machine.Name, state, configured, disk.Name, cmp.Or(disk.Format, noValue),
				config.Size(disk.Size).String(), cmp.Or(disk.Problem, backup), cmp.Or(disk.Source, noValue))
		}
	}

	return table.flush()
}

// listedMachine adds to a machine whether "virtkeep backup" copies it.
type listedMachine struct {
	hypervisor.Machine

	Configured bool `json:"configured"`
}

func (s *settings) machines(ctx context.Context) ([]listedMachine, error) {
	client, err := s.connect()
	if err != nil {
		return nil, err
	}

	machines, err := client.Machines(
		ctx,
		func(name string) hypervisor.DiskSelection { return s.Machine(name).Disks },
	)

	err = errors.Join(err, client.Close())
	if err != nil {
		return nil, fmt.Errorf("list the machines: %w", err)
	}

	listed := make([]listedMachine, 0, len(machines))
	for _, machine := range machines {
		configured := s.Configured(machine.Name) || s.MatchesDiscovery(machine.Name, machine.Running, machine.Tags)
		listed = append(listed, listedMachine{Machine: machine, Configured: configured})
	}

	return listed, nil
}

func (s *settings) snapshots(ctx context.Context, input snapshotsInput) ([]catalog.Point, error) {
	if input.OnlyValid && input.OnlyErrors {
		return nil, fmt.Errorf("%w: -only-valid and -only-errors cannot be combined", errUsage)
	}

	now := time.Now()

	start, err := timeOption("-from", string(input.From), now, false)
	if err != nil {
		return nil, err
	}

	end, err := timeOption("-to", string(input.To), now, true)
	if err != nil {
		return nil, err
	}

	if input.To != "" && start.After(end) {
		return nil, fmt.Errorf("%w: -from must not be later than -to", errUsage)
	}

	defer s.release()

	points, err := s.points(ctx)
	if err != nil {
		return nil, err
	}

	selected := catalog.Select(points, input.Machines...)
	if input.OnlyValid || input.OnlyErrors {
		selected = slices.DeleteFunc(selected, func(point catalog.Point) bool {
			return (point.Result == catalog.ResultOK) != input.OnlyValid
		})
	}

	return catalog.History(selected, start, end, input.Latest), nil
}

func snapshotsCommand(ctx context.Context, arguments []string, stdout, stderr io.Writer) error {
	var input snapshotsInput

	values := newSettings(snapshotsName, stderr)
	values.flags.BoolVar(
		&input.OnlyValid,
		"only-valid",
		false,
		"only identified snapshots with the expected file count",
	)
	values.flags.BoolVar(&input.OnlyErrors, "only-errors", false, "only failed or unknown snapshots")
	values.flags.Func("from", "first included `date` or time, yesterday, 12h, 2d or 1w", nonEmpty(&input.From))
	values.flags.Func("to", "last included `date` or time, yesterday, 12h, 2d or 1w", nonEmpty(&input.To))
	values.flags.BoolVar(&input.Latest, latest, false, "show the last snapshot per machine, even if incomplete")
	values.addSecondary()
	asJSON := values.addJSON()

	err := values.parse(arguments)
	if err != nil {
		return err
	}

	input.Machines = values.flags.Args()

	points, err := values.snapshots(ctx, input)
	if err != nil {
		return err
	}

	if *asJSON {
		return writeJSON(stdout, points)
	}

	table := newTable(stdout, "SNAPSHOT", "TIME", "MACHINE", "HOST", "READ", "STATE", "RESULT")

	for _, point := range points {
		table.row(
			point.Snapshot,
			formatTime(point.Time),
			point.Machine,
			point.Host,
			readKind(point.Full),
			stateName(point.Complete),
			point.Result,
		)
	}

	return table.flush()
}

func statusCommand(ctx context.Context, arguments []string, stdout, stderr io.Writer) error {
	values := newSettings(statusName, stderr)
	values.addSecondary()
	asJSON := values.addJSON()
	values.flags.DurationVar(&values.Backup.MaxAge, "max-age", values.Backup.MaxAge,
		"a machine is late when its last backup is older than this `time`, if it does not have its own limit")
	warn := values.flags.Bool("notify", false, "warn through the notifiers when a machine is late")

	err := values.parseExactly(0, arguments)
	if err != nil {
		return err
	}

	statuses, err := values.status(ctx, stderr)

	var warnErr error
	if *warn {
		warnErr = values.warnLate(ctx, statuses, err)
	}

	if err != nil {
		return errors.Join(err, warnErr)
	}

	if *asJSON {
		err = writeJSON(stdout, statuses)
	} else {
		err = writeStatus(stdout, statuses)
	}

	return errors.Join(err, warnErr, requireRecent(statuses))
}

func requireRecent(statuses []catalog.Status) error {
	var late []string

	for _, status := range statuses {
		if status.State != catalog.StateRecent {
			late = append(late, status.Machine)
		}
	}

	if len(late) != 0 {
		return fmt.Errorf("%w: %s", errLate, strings.Join(late, ", "))
	}

	return nil
}

func writeStatus(output io.Writer, statuses []catalog.Status) error {
	table := newTable(output, "STATE", "MACHINE", "HOST", "LAST BACKUP", "AGE", "COMPLETE", "INCOMPLETE",
		"SNAPSHOT", "LATEST POINT", "RESULT")

	for _, status := range statuses {
		last, age := noValue, noValue
		if status.Complete != 0 {
			last, age = formatTime(status.Last), status.Age().String()
		}

		recorded := noValue
		if !status.LatestTime.IsZero() {
			recorded = formatTime(status.LatestTime)
		}

		table.row(
			string(status.State),
			status.Machine,
			cmp.Or(status.Host, noValue),
			last,
			age,
			status.Complete,
			status.Incomplete,
			cmp.Or(status.Snapshot, noValue),
			recorded,
			cmp.Or(status.LatestResult, noValue),
		)
	}

	return table.flush()
}

// status checks the configured machines, or without them every machine of the repository, which is what another host
// that has lost the first one can do.
func (s *settings) status(ctx context.Context, warnings io.Writer) ([]catalog.Status, error) {
	machines, identifiers, err := s.resolveStatusMachines(ctx, warnings)
	if err != nil {
		return nil, err
	}

	defer s.release()

	points, err := s.points(ctx)
	if err != nil {
		return nil, err
	}

	if len(machines) == 0 {
		return catalog.Check(points, catalog.Everything(points, s.Backup.MaxAge), time.Now()), nil
	}

	host, err := hostName()
	if err != nil {
		return nil, err
	}

	expected, err := s.expected(machines, points, host, identifiers)
	if err != nil {
		return nil, err
	}

	// A single history must not make two configured machines look protected.
	_, err = localNames(expected)
	if err != nil {
		return nil, err
	}

	return catalog.Check(points, expected, time.Now()), nil
}

func (s *settings) resolveStatusMachines(
	ctx context.Context, warnings io.Writer,
) ([]config.Machine, map[string]string, error) {
	if s.Discover != nil {
		machines, identifiers, err := s.resolveMachines(ctx)
		if err == nil && len(machines) == 0 {
			return nil, nil, errNoDiscovered
		}

		return machines, identifiers, err
	}

	identifiers, err := s.domainIDs(ctx, warnings)

	return s.Machines, identifiers, err
}

// The caller releases the medium after the last operation on the selected snapshots.
func (s *settings) points(ctx context.Context) ([]catalog.Point, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, repositoryLimit, errNoAnswer)
	defer cancel()

	err := s.pin(ctx)
	if err != nil {
		return nil, err
	}

	points, err := catalog.Points(ctx, openUnlocked(s.Restic))
	if err != nil {
		return nil, errors.Join(context.Cause(ctx), err)
	}

	return points, nil
}

func (s *settings) addJSON() *bool {
	return s.flags.Bool("json", false, "print JSON")
}

func writeJSON(output io.Writer, value any) error {
	err := json.MarshalWrite(output, value, jsontext.WithIndent("  "))
	if err != nil {
		return fmt.Errorf("write the result: %w", err)
	}

	return write(output, "\n")
}

// readKind tells how the data of a backup was read.
func readKind(full bool) string {
	if full {
		return "full"
	}

	return "incremental"
}

func stateName(complete bool) string {
	if complete {
		return "complete"
	}

	return "incomplete"
}

func formatTime(moment time.Time) string {
	return moment.Local().Format(time.DateTime) //nolint:gosmopolitan // The administrator thinks in local time.
}

// table aligns its columns when it is flushed.
type table struct {
	writer *tabwriter.Writer
	err    error
}

func newTable(output io.Writer, header ...any) *table {
	const padding = 2

	result := &table{writer: tabwriter.NewWriter(output, 0, 0, padding, ' ', 0), err: nil}
	result.row(header...)

	return result
}

func (t *table) row(cells ...any) {
	for index, cell := range cells {
		separator := "\t"
		if index == len(cells)-1 {
			separator = "\n"
		}

		_, err := fmt.Fprint(t.writer, cell, separator)
		t.err = errors.Join(t.err, err)
	}
}

func (t *table) flush() error {
	err := errors.Join(t.err, t.writer.Flush())
	if err != nil {
		return fmt.Errorf("write the result: %w", err)
	}

	return nil
}
