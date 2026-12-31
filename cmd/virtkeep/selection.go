package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/inode64/virtkeep/internal/catalog"
	"github.com/inode64/virtkeep/internal/manifest"
	"github.com/inode64/virtkeep/internal/restic"
)

const (
	latest    = "latest"
	yesterday = "yesterday"
)

var errReferenceID = errors.New("invalid snapshot ID in catalog")

var errMoment = errors.New("expected a date such as 2026-01-31, 2026-01-31 18:30, yesterday, 12h, 2d or 1w")

type selection struct {
	At              flagText `json:"at,omitempty"               jsonschema:"local date/time, yesterday, 12h, 2d or latest"`
	AllowIncomplete bool     `json:"allow_incomplete,omitempty" jsonschema:"salvage by ID only; restore needs disks"`
	Latest          bool     `json:"latest,omitempty"           jsonschema:"newest complete backup instead of at"`
}

func (s *settings) addSelection() *selection {
	var choice selection
	s.flags.Func(
		"at",
		"last complete backup up to this `date` or time, yesterday, 12h, 2d, 1w or latest",
		nonEmpty(&choice.At),
	)
	s.flags.BoolVar(&choice.Latest, latest, false, "use the last complete backup of the named machine")

	s.flags.BoolVar(&choice.AllowIncomplete, allowIncompleteOption, false,
		"attempt recovery by explicit snapshot ID despite missing files (restore requires -disk)")

	return &choice
}

func (choice selection) explicit() bool { return choice.Latest || choice.At != "" }

func (choice selection) appendOptions(options []string) []string {
	if choice.At != "" {
		options = append(options, "-at="+string(choice.At))
	}

	if choice.Latest {
		options = append(options, "-latest")
	}

	if choice.AllowIncomplete {
		options = append(options, "-"+allowIncompleteOption)
	}

	return options
}

func (choice selection) cutoff() (time.Time, error) {
	if choice.AllowIncomplete && choice.explicit() {
		return time.Time{}, fmt.Errorf("%w: -allow-incomplete requires an ID without -at or -latest", errUsage)
	}

	if choice.Latest && choice.At != "" {
		return time.Time{}, fmt.Errorf("%w: -latest and -at cannot be combined", errUsage)
	}

	if choice.At == latest {
		return time.Time{}, nil
	}

	return timeOption("-at", string(choice.At), time.Now(), true)
}

func timeOption(option, text string, now time.Time, end bool) (time.Time, error) {
	if text == "" {
		return time.Time{}, nil
	}

	moment, err := parseMoment(text, now, end)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: %s: %w", errUsage, option, err)
	}

	return moment, nil
}

func parseMoment(text string, now time.Time, end bool) (time.Time, error) {
	if text == yesterday {
		text = wallTimeIn(now, time.UTC).AddDate(0, 0, -1).Format(time.DateOnly)
	}

	day, err := time.Parse(time.DateOnly, text)
	if err == nil && day.Year() > 0 {
		return dayBoundary(day, now.Location(), end)
	}

	for _, layout := range []string{time.DateTime, "2006-01-02 15:04"} {
		wall, parseErr := time.Parse(layout, text)
		if parseErr == nil && wall.Year() > 0 {
			return localMoment(wall, now.Location())
		}
	}

	moment, err := time.ParseInLocation(time.RFC3339, text, now.Location())
	if err == nil && moment.Year() > 0 && !moment.IsZero() {
		return moment, nil
	}

	return relativeMoment(text, now)
}

// Keep the clock fields in UTC during calendar arithmetic so a zone change
// cannot silently move the requested cutoff to a different hour or date.
func wallTimeIn(moment time.Time, zone *time.Location) time.Time {
	year, month, day := moment.Date()
	hour, minute, second := moment.Clock()

	return time.Date(year, month, day, hour, minute, second, moment.Nanosecond(), zone)
}

func localMoment(wall time.Time, zone *time.Location) (time.Time, error) {
	moment := wallTimeIn(wall, zone)
	if !wallTimeIn(moment, time.UTC).Equal(wall) {
		return time.Time{}, fmt.Errorf("local time does not exist in %s: %w", zone, errMoment)
	}

	if moment.IsZero() {
		return time.Time{}, errMoment
	}

	return moment, nil
}

func dayBoundary(day time.Time, zone *time.Location, end bool) (time.Time, error) {
	start := dayStart(day, zone)
	if start.Day() != day.Day() {
		return time.Time{}, fmt.Errorf("date does not exist in %s: %w", zone, errMoment)
	}

	if end {
		return dayStart(day.AddDate(0, 0, 1), zone).Add(-time.Nanosecond), nil
	}

	return start, nil
}

func dayStart(day time.Time, zone *time.Location) time.Time {
	midnight := wallTimeIn(day, zone)

	// A gap at midnight can put time.Date on either side of the transition.
	switch wallTimeIn(midnight, time.UTC).Compare(day) {
	case -1:
		_, next := midnight.ZoneBounds()

		return next
	case 1:
		start, _ := midnight.ZoneBounds()

		return start
	}

	// If midnight occurred twice, the first occurrence starts the day.
	previous := midnight.Add(-time.Nanosecond)
	if previous.Day() == day.Day() {
		return previous.Add(day.Sub(wallTimeIn(previous, time.UTC)))
	}

	return midnight
}

func relativeMoment(text string, now time.Time) (time.Time, error) {
	const (
		daysPerWeek = 7
		countBits   = 16
	)

	if len(text) < len("1h") {
		return time.Time{}, errMoment
	}

	count, err := strconv.ParseUint(text[:len(text)-1], 10, countBits)
	if err != nil || count == 0 {
		return time.Time{}, errMoment
	}

	unit := text[len(text)-1]
	switch unit {
	case 'h':
		return now.Add(-time.Duration(count) * time.Hour), nil
	case 'd', 'w':
		days := int(count)
		if unit == 'w' {
			days *= daysPerWeek
		}

		return localMoment(wallTimeIn(now, time.UTC).AddDate(0, 0, -days), now.Location())
	default:
		return time.Time{}, errMoment
	}
}

// needsID also rejects a name where only the identifier of a snapshot is safe.
func (s *settings) needsID(choice *selection) (bool, error) {
	reference := s.flags.Arg(0)

	byID := choice.AllowIncomplete || s.flags.Name() == restoreCommandName && !choice.explicit()
	if byID && !snapshotID(reference) {
		return false, fmt.Errorf("%w: %q is not the identifier of a snapshot", errUsage, reference)
	}

	return byID, nil
}

// Resolve every reference once, including explicit prefixes. Never pass a moving
// Restic reference to the separate reads that make up a restoration.
func (s *settings) recoveryPoint(ctx context.Context, before time.Time, choice *selection) (catalog.Point, error) {
	reference := s.flags.Arg(0)

	byID, err := s.needsID(choice)
	if err != nil {
		return catalog.Point{}, err
	}

	points, err := s.points(ctx)
	if err != nil {
		return catalog.Point{}, err
	}

	var point catalog.Point

	switch {
	case choice.AllowIncomplete:
		point, err = catalog.LookupSnapshot(points, reference)
	case byID:
		point, err = catalog.FindSnapshot(points, reference)
	case choice.explicit():
		point, err = catalog.FindMachine(points, reference, before)
	default:
		point, err = catalog.Find(points, reference, before)
	}

	if err != nil {
		return catalog.Point{}, fmt.Errorf("find the backup: %w", err)
	}

	if !snapshotID(point.Snapshot) {
		return catalog.Point{}, errReferenceID
	}

	if byID {
		points = nil
	}

	report := selectionReport(points, point, reference, before)

	return point, report.send(s.flags.Output())
}

func snapshotID(id string) bool {
	const maxID = 64

	return len(id) >= catalog.MinIdentifier && len(id) <= maxID && strings.Trim(id, "0123456789abcdef") == ""
}

// Validate the pinned snapshot before opening a mount or creating any part of the destination.
func (s *settings) prepareRecovery(
	ctx context.Context,
	logger *slog.Logger,
	point catalog.Point,
	allowIncomplete bool, disks []string,
) (*restic.Repository, manifest.Manifest, error) {
	repository, err := s.awaitRepository(ctx, logger)
	if err != nil {
		return nil, manifest.Manifest{}, err
	}

	report, err := assess(ctx, repository, point)
	if err == nil && allowIncomplete {
		err = s.salvage(point, report, disks)
	} else {
		err = errors.Join(err, report.Problem)
	}

	if err != nil {
		return nil, manifest.Manifest{}, fmt.Errorf("check snapshot %s: %w", point.Snapshot, err)
	}

	return repository, report.Manifest, nil
}
