package hypervisor

import (
	"context"
	"errors"
	"fmt"

	"github.com/digitalocean/go-libvirt"
)

var (
	// ErrNoAgent reports that the guest did not receive the order, because its agent is not available.
	ErrNoAgent = errors.New("the agent of the guest is not available")
	// ErrRefused reports that the agent answered that it could not do it.
	ErrRefused = errors.New("the agent of the guest refused the order")
)

// Freeze makes the guest store everything and stop writing until Thaw. It returns how many file systems obeyed. After
// any error, the guest can be frozen, unless Thaw fails with the same one of ErrNoAgent or ErrRefused.
func (c *Client) Freeze(ctx context.Context, domain Domain) (int, error) {
	count, err := c.askAgent(ctx, domain, c.connection.DomainFsfreeze)
	if err != nil {
		return 0, fmt.Errorf("freeze the file systems: %w", err)
	}

	return count, nil
}

// Thaw lets the guest write again. It returns how many file systems were still frozen.
func (c *Client) Thaw(ctx context.Context, domain Domain) (int, error) {
	count, err := c.askAgent(ctx, domain, c.connection.DomainFsthaw)
	if err != nil {
		return 0, fmt.Errorf("thaw the file systems: %w", err)
	}

	return count, nil
}

// askAgent returns when the context ends, although libvirt waits for the guest without a limit.
func (c *Client) askAgent(
	ctx context.Context, domain Domain, call func(libvirt.Domain, []string, uint32) (int32, error),
) (int, error) {
	err := c.ready(ctx)
	if err != nil {
		return 0, err
	}

	type answer struct {
		err   error
		count int32
	}

	answers := make(chan answer, 1)

	go func() {
		count, err := call(domain.handle, nil, 0)
		answers <- answer{err: err, count: count}
	}()

	select {
	case result := <-answers:
		return int(result.count), classify(result.err)
	case <-ctx.Done():
		return 0, fmt.Errorf("the guest does not answer: %w", context.Cause(ctx))
	}
}

// classify tells apart the failures that say something about the guest.
func classify(err error) error {
	has := func(code libvirt.ErrorNumber) bool { return hasCode(err, code) }

	switch {
	case has(libvirt.ErrOperationInvalid) || has(libvirt.ErrArgumentUnsupported) || has(libvirt.ErrAgentUnresponsive):
		// It is paused, has no agent, or its agent does not answer.
		return fmt.Errorf("%w: %w", ErrNoAgent, err)
	case has(libvirt.ErrAgentCommandFailed) || has(libvirt.ErrInternalError):
		// Before libvirt 11.2 there was only the second one.
		return fmt.Errorf("%w: %w", ErrRefused, err)
	default:
		return err
	}
}
