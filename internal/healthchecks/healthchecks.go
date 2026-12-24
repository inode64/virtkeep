// Package healthchecks reports the runs of a task to a check of Healthchecks (https://healthchecks.io), which warns
// when one fails and also when it does not run at all.
package healthchecks

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/inode64/virtkeep/internal/post"
)

// The server keeps this much of each message. The end is what explains a failure.
const maxLog = 10_000

const contentType = "text/plain; charset=utf-8"

var errAddress = errors.New("invalid ping address")

// Check is a check, together with the log of the current run. Without an address it does nothing.
type Check struct {
	sender  post.Sender
	address string
	log     []byte
}

// New returns the check with this ping address.
func New(address string, sender post.Sender) *Check {
	return &Check{sender: sender, address: address, log: nil}
}

// Validate accepts a ping address, to which the pings add a path.
func Validate(address string) error {
	err := post.Validate(address)
	if err != nil {
		return err
	}

	if strings.ContainsAny(address, "?#") {
		return fmt.Errorf("%w: it has parameters", errAddress)
	}

	return nil
}

// Write adds to the log of the run.
func (c *Check) Write(data []byte) (int, error) {
	c.log = append(c.log, data...)
	if excess := len(c.log) - maxLog; excess > 0 {
		c.log = c.log[excess:]
	}

	return len(data), nil
}

// Start reports that the run has started. It is tried only once: the run must not wait, and the end matters more.
func (c *Check) Start(ctx context.Context) error {
	if c.address == "" {
		return nil
	}

	address, err := url.JoinPath(c.address, "start")
	if err != nil {
		return errAddress
	}

	err = c.sender.Once(ctx, address, contentType, nil)
	if err != nil {
		return fmt.Errorf("report the start: %w", err)
	}

	return nil
}

// Succeed reports the end of the run.
func (c *Check) Succeed(ctx context.Context) error { return c.finish(ctx, "") }

// Fail reports that the run has failed.
func (c *Check) Fail(ctx context.Context) error { return c.finish(ctx, "fail") }

// Skip adds the log to the check without changing its state.
func (c *Check) Skip(ctx context.Context) error { return c.finish(ctx, "log") }

func (c *Check) finish(ctx context.Context, result string) error {
	if c.address == "" {
		return nil
	}

	address, err := url.JoinPath(c.address, url.PathEscape(result))
	if err != nil {
		return errAddress
	}

	err = c.sender.Send(ctx, address, contentType, c.log)
	if err != nil {
		return fmt.Errorf("report the end: %w", err)
	}

	return nil
}
