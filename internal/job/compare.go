package job

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrUnrecorded reports that the record of modified blocks missed some changes.
var ErrUnrecorded = errors.New("some regions had changed without being recorded: this backup is right, but the " +
	"previous ones have their old content")

// isDue reports whether it is time to read the whole machine again. A clock that was wrong can have left a date far in
// the future, which must not postpone it until then.
func (b *Backup) isDue(wholeRead time.Time) bool {
	return b.CompareEvery > 0 && time.Since(wholeRead).Abs() >= b.CompareEvery
}

// compares is false for a disk without a parent.
func (p *parent) compares() bool { return p != nil && p.compare }

// compare looks for differences in the regions that nobody had written to, when the backup has read them again.
func (b *Backup) compare(ctx context.Context, base *parent, result Result) error {
	if base == nil || !base.compare {
		return nil
	}

	changed, err := b.Repository.Changed(ctx, base.snapshotID, result.SnapshotID)
	if err != nil {
		return fmt.Errorf("the backup is stored, but it was not compared with the previous one: %w", err)
	}

	unrecorded := result.appeared

	for _, name := range changed {
		name = strings.TrimPrefix(name, "/")
		if _, clean := result.clean[name]; clean {
			unrecorded = append(unrecorded, name)
		}
	}

	if len(unrecorded) != 0 {
		return fmt.Errorf("%w: %d regions, the first one is %s", ErrUnrecorded, len(unrecorded), unrecorded[0])
	}

	b.Logger.InfoContext(ctx, "the whole machine was read, and every change was recorded",
		"compared", len(result.clean))

	return nil
}
