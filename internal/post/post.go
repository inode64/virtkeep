// Package post sends short messages to HTTP services. Its errors never contain the address, because whoever knows the
// address of a webhook or of a check can use it.
package post

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	attempts     = 3
	retryDelay   = 5 * time.Second
	attemptLimit = 20 * time.Second
)

var (
	errAddress = errors.New("invalid address")
	errRefused = errors.New("the server refused the message")
)

// Sender sends messages.
type Sender struct {
	// Transport is only set by the tests.
	Transport http.RoundTripper
}

// Validate accepts an address that messages can be sent to.
func Validate(address string) error {
	parsed, err := url.Parse(address)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return fmt.Errorf("%w: it must start with http:// or https://", errAddress)
	}

	return nil
}

// Once sends a message without insisting.
func (s Sender) Once(ctx context.Context, address, contentType string, body []byte) error {
	_, err := s.attempt(ctx, address, contentType, body)

	return err
}

// Send sends a message, and tries again if the network or the server fails.
func (s Sender) Send(ctx context.Context, address, contentType string, body []byte) error {
	var failure error

	for attempt := range attempts {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return errors.Join(failure, context.Cause(ctx))
			case <-time.After(retryDelay):
			}
		}

		temporary, err := s.attempt(ctx, address, contentType, body)
		if err == nil || !temporary {
			return err
		}

		failure = err
	}

	return failure
}

// attempt also reports whether the failure can be temporary.
func (s Sender) attempt(ctx context.Context, address, contentType string, body []byte) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, attemptLimit)
	defer cancel()

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(body))
	if err != nil {
		return false, errAddress
	}

	request.Header.Set("Content-Type", contentType)

	client := http.Client{
		// A redirection would turn the message into a request without content.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     s.Transport, Jar: nil, Timeout: 0,
	}

	response, err := client.Do(request)
	if err != nil {
		if failure, found := errors.AsType[*url.Error](err); found {
			err = failure.Err
		}

		return true, fmt.Errorf("send the message: %w", err)
	}

	err = response.Body.Close()
	if response.StatusCode >= http.StatusMultipleChoices {
		temporary := response.StatusCode >= http.StatusInternalServerError ||
			response.StatusCode == http.StatusTooManyRequests

		return temporary, fmt.Errorf("%w: %s", errRefused, strings.TrimSpace(response.Status))
	}

	if err != nil {
		return false, fmt.Errorf("finish the message: %w", err)
	}

	return false, nil
}
