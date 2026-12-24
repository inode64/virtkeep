package healthchecks_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/inode64/virtkeep/internal/healthchecks"
	"github.com/inode64/virtkeep/internal/post"
)

func TestPings(t *testing.T) {
	t.Parallel()

	received := make([]string, 0, 4)

	server := httptest.NewTestServer(t, http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Error(err)
		}

		received = append(received, request.URL.Path+" "+string(body))
	}))
	check := healthchecks.New("https://example.com/ping/key/", post.Sender{Transport: server.Client().Transport})

	err := check.Start(t.Context())
	if err != nil {
		t.Error(err)
	}

	for _, line := range []string{strings.Repeat("x", 20_000), "the end"} {
		_, err = io.WriteString(check, line)
		if err != nil {
			t.Error(err)
		}
	}

	log := strings.Repeat("x", 10_000-len("the end")) + "the end"

	for _, end := range []struct {
		err  error
		path string
	}{
		{check.Succeed(t.Context()), "/ping/key"},
		{check.Fail(t.Context()), "/ping/key/fail"},
		{check.Skip(t.Context()), "/ping/key/log"},
	} {
		if end.err != nil || !slices.Contains(received, end.path+" "+log) {
			t.Errorf("%s: %v", end.path, end.err)
		}
	}

	if len(received) != 4 || received[0] != "/ping/key/start " {
		t.Errorf("received %d pings, the first one %.40q", len(received), received[0])
	}
}

func TestWithoutAddress(t *testing.T) {
	t.Parallel()

	check := healthchecks.New("", post.Sender{Transport: nil})
	for _, ping := range []error{
		check.Start(t.Context()), check.Succeed(t.Context()), check.Fail(t.Context()), check.Skip(t.Context()),
	} {
		if ping != nil {
			t.Errorf("a check without an address failed: %v", ping)
		}
	}
}

func TestValidate(t *testing.T) {
	t.Parallel()

	for address, valid := range map[string]bool{
		"https://example.com/ping/key": true, "example.com": false, "https://example.com/ping/key?create=1": false,
	} {
		err := healthchecks.Validate(address)
		if (err == nil) != valid {
			t.Errorf("Validate(%q) = %v", address, err)
		}
	}
}
