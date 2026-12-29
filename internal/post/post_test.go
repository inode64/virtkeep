package post_test

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/inode64/virtkeep/internal/post"
)

const (
	plain   = "text/plain"
	message = "a message"
	target  = "http://example.com/a-secret-path"
)

// answering returns a sender whose server gives these answers, and the number of messages that it received.
func answering(t *testing.T, answers ...int) (post.Sender, *int) {
	t.Helper()

	received := new(int)
	server := httptest.NewTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, err := io.ReadAll(request.Body)
		if err != nil || string(body) != message || request.Header.Get("Content-Type") != plain {
			t.Errorf("received %q, %v", body, err)
		}

		writer.Header().Set("Location", "/")
		writer.WriteHeader(answers[*received])
		*received++
	}))

	return post.Sender{Transport: server.Client().Transport}, received
}

func TestSend(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		answers  []int
		attempts int
		fails    bool
	}{
		"accepted":          {[]int{200}, 1, false},
		"recovers":          {[]int{503, 429, 204}, 3, false},
		"does not recover":  {[]int{500, 500, 500, 200}, 3, true},
		"refused":           {[]int{404, 200}, 1, true},
		"is not redirected": {[]int{302, 200}, 1, true},
	}

	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				sender, received := answering(t, test.answers...)

				err := sender.Send(t.Context(), target, plain, []byte(message))
				if (err != nil) != test.fails || *received != test.attempts {
					t.Errorf("%d attempts, error %v", *received, err)
				}
			})
		})
	}
}

func TestOnceDoesNotInsist(t *testing.T) {
	t.Parallel()

	sender, received := answering(t, http.StatusServiceUnavailable, http.StatusOK)

	err := sender.Once(t.Context(), target, plain, []byte(message))
	if err == nil || *received != 1 {
		t.Errorf("%d attempts, error %v", *received, err)
	}
}

// A server can echo the private path in its status line or a malformed redirect.
type echoTransport int

var errEcho = errors.New("could not finish " + target)

type echoBody struct{ io.ReadCloser }

func (echoBody) Close() error { return errEcho }

func (code echoTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	reply := httptest.NewRecorder()
	reply.Header().Set("Location", request.URL.Path+"%")
	reply.WriteHeader(int(code))

	response := reply.Result()
	response.Status += " " + request.URL.Path
	response.Body = echoBody{response.Body}

	return response, nil
}

func TestServerCannotExposeTheAddress(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusForbidden, http.StatusFound, http.StatusOK} {
		sender := post.Sender{Transport: echoTransport(status)}

		err := sender.Once(t.Context(), target, plain, nil)
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("status %d: error = %v", status, err)
		} else if status == http.StatusForbidden && !strings.Contains(err.Error(), "403 Forbidden") {
			t.Errorf("missing HTTP status: %v", err)
		}
	}
}

type brokenTransport struct{ cause error }

func (b brokenTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, b.cause
}

func TestSafeFailureDetails(t *testing.T) {
	t.Parallel()

	var (
		dns         net.DNSError
		certificate tls.CertificateVerificationError
	)

	dns.Name = target
	certificate.Err = errEcho

	for _, test := range []struct {
		cause error
		want  string
	}{
		{&dns, "DNS"},
		{&certificate, "TLS"},
		{syscall.ECONNREFUSED, syscall.ECONNREFUSED.Error()},
		{context.Canceled, context.Canceled.Error()},
		{context.DeadlineExceeded, context.DeadlineExceeded.Error()},
	} {
		sender := post.Sender{Transport: brokenTransport{cause: test.cause}}

		err := sender.Once(t.Context(), target, plain, nil)
		if err == nil || !strings.Contains(err.Error(), test.want) || strings.Contains(err.Error(), "secret") {
			t.Errorf("%T: got %v, want only the safe cause %q", test.cause, err, test.want)
		}
	}
}

func TestErrorsDoNotShowTheAddress(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		sender := post.Sender{Transport: brokenTransport{cause: io.ErrUnexpectedEOF}}

		for _, address := range []string{target, "http://a-secret-path\x7f", "://a-secret-path"} {
			err := sender.Send(t.Context(), address, plain, nil)
			if err == nil || strings.Contains(err.Error(), "secret") {
				t.Errorf("error = %v", err)
			}
		}
	})
}

func TestCancelBeforeRetry(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		sender, received := answering(t, http.StatusServiceUnavailable, http.StatusOK)
		ctx, cancel := context.WithCancel(t.Context())

		done := make(chan error, 1)
		go func() { done <- sender.Send(ctx, target, plain, []byte(message)) }()

		synctest.Sleep(time.Second)
		cancel()

		err := <-done
		if !errors.Is(err, context.Canceled) || *received != 1 {
			t.Errorf("got %d attempts and %v, want cancellation after one attempt", *received, err)
		}
	})
}

func TestValidate(t *testing.T) {
	t.Parallel()

	for address, valid := range map[string]bool{
		target: true, "https://example.com": true, "": false, "example.com/x": false, "ftp://example.com": false,
		"https://": false, "http://a-secret-path\x7f": false,
	} {
		err := post.Validate(address)
		if (err == nil) != valid || (err != nil && strings.Contains(err.Error(), "secret")) {
			t.Errorf("Validate(%q) = %v", address, err)
		}
	}
}
