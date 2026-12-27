package notify_test

import (
	"bufio"
	"encoding/json/v2"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/inode64/virtkeep/internal/notify"
	"github.com/inode64/virtkeep/internal/post"
)

const (
	hidden    = "must-not-be-shown"
	hook      = "https://example.com/" + hidden
	sender    = "virtkeep <virtkeep@example.org>"
	recipient = "ops@example.org"
	reason    = "web: no space"
)

func message() notify.Message {
	return notify.Message{Event: "backup_failed", Host: "h1", Subject: "2 failed backups", Text: reason}
}

func email(dsn string, to ...string) notify.Channel {
	return notify.Channel{Type: notify.TypeEmail, DSN: dsn, From: sender, To: to, Webhook: "", Token: "", ChatID: ""}
}

func webhook(kind, address string) notify.Channel {
	return notify.Channel{Type: kind, Webhook: address, DSN: "", From: "", To: nil, Token: "", ChatID: ""}
}

func telegram(token, chat string) notify.Channel {
	return notify.Channel{
		Type: notify.TypeTelegram, Token: token, ChatID: chat, Webhook: "", DSN: "", From: "", To: nil,
	}
}

func TestValidate(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		channel notify.Channel
		valid   bool
	}{
		"email":             {email("smtp://user:"+hidden+"@example.org", recipient), true},
		"email, TLS":        {email("smtps://example.org:465", recipient), true},
		"no recipient":      {email("smtp://example.org"), false},
		"bad recipient":     {email("smtp://example.org", "ops"), false},
		"bad server":        {email("http://user:"+hidden+"@example.org", recipient), false},
		"parameters":        {email("smtp://user:"+hidden+"@example.org?tls=none", recipient), false},
		"unreadable server": {email("smtp://user:"+hidden+"%@example.org", recipient), false},
		"slack":             {webhook(notify.TypeSlack, hook), true},
		"no address":        {webhook(notify.TypeSlack, ""), false},
		"bad address":       {webhook(notify.TypeWebhook, "ftp://"+hidden), false},
		"telegram":          {telegram(hidden, "-100"), true},
		"no chat":           {telegram(hidden, ""), false},
		"unknown type":      {webhook("pager", hook), false},
		"mixed settings": {
			notify.Channel{
				Type: notify.TypeSlack, Webhook: hook, Token: hidden, DSN: "", From: "", To: nil, ChatID: "",
			}, false,
		},
	}

	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := test.channel.Validate()
			if (err == nil) != test.valid || (err != nil && strings.Contains(err.Error(), hidden)) {
				t.Errorf("error = %v", err)
			}
		})
	}
}

func TestHTTPChannels(t *testing.T) {
	t.Parallel()

	var mutex sync.Mutex

	received := make(map[string]map[string]string)
	server := httptest.NewTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var body map[string]string

		err := json.UnmarshalRead(request.Body, &body)
		if err != nil {
			t.Error(err)
		}

		mutex.Lock()
		defer mutex.Unlock()

		received[request.Host+request.URL.Path] = body

		if request.URL.Path == "/broken" {
			writer.WriteHeader(http.StatusNotFound)
		}
	}))

	err := notify.Send(t.Context(), map[string]notify.Channel{
		"team": webhook(notify.TypeSlack, hook), "chat": telegram("1:a", "-100"),
		"other": webhook(notify.TypeWebhook, "https://example.com/hook"),
		"bad":   webhook(notify.TypeWebhook, "https://example.com/broken"),
	}, post.Sender{Transport: server.Client().Transport}, message())

	// One channel that fails does not stop the others.
	if err == nil || !strings.Contains(err.Error(), "notify bad") || strings.Contains(err.Error(), "team") {
		t.Errorf("error = %v", err)
	}

	const text = "2 failed backups\n\n" + reason

	if got := received["example.com/"+hidden]; got["text"] != text {
		t.Errorf("slack received %q", got)
	}

	if got := received["api.telegram.org/bot1:a/sendMessage"]; got["text"] != text || got["chat_id"] != "-100" {
		t.Errorf("telegram received %q", got)
	}

	if got := received["example.com/hook"]; got["event"] != "backup_failed" || got["host"] != "h1" ||
		got["subject"] != "2 failed backups" || got["text"] != reason {
		t.Errorf("the webhook received %q", got)
	}
}

func TestLongTextIsCut(t *testing.T) {
	t.Parallel()

	var body map[string]string

	server := httptest.NewTestServer(t, http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		err := json.UnmarshalRead(request.Body, &body)
		if err != nil {
			t.Error(err)
		}
	}))

	long := message()
	long.Text = "x" + strings.Repeat("ñ", 4000)

	err := notify.Send(t.Context(), map[string]notify.Channel{"chat": telegram("1:a", "-100")},
		post.Sender{Transport: server.Client().Transport}, long)
	if err != nil {
		t.Fatal(err)
	}

	if text := body["text"]; len(text) > 4096 || !strings.HasSuffix(text, "ñ…") || !utf8.ValidString(text) {
		t.Errorf("sent %d bytes that end in %q", len(text), text[len(text)-5:])
	}
}

// TestBrokenTextIsSent sends the output of a program cut in the middle of a character, which JSON does not accept.
func TestBrokenTextIsSent(t *testing.T) {
	t.Parallel()

	var body map[string]string

	server := httptest.NewTestServer(t, http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		err := json.UnmarshalRead(request.Body, &body)
		if err != nil {
			t.Error(err)
		}
	}))

	broken := message()
	broken.Text = "web: " + "ñ"[1:] + "o space"

	err := notify.Send(t.Context(), map[string]notify.Channel{"team": webhook(notify.TypeSlack, hook)},
		post.Sender{Transport: server.Client().Transport}, broken)
	if err != nil {
		t.Fatal(err)
	}

	if text := body["text"]; !strings.HasSuffix(text, "web: \uFFFDo space") {
		t.Errorf("sent %q", text)
	}
}

// TestEmail talks to a mail server on this computer, which is the only one that may not encrypt the connection.
func TestEmail(t *testing.T) {
	t.Parallel()

	var listening net.ListenConfig

	listener, err := listening.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	received := make(chan string, 1)

	go func() { received <- serveMail(listener) }()

	err = notify.Send(t.Context(), map[string]notify.Channel{
		"mail": email("smtp://user:"+hidden+"@"+listener.Addr().String(), recipient, "Night <night@example.org>"),
	}, post.Sender{Transport: nil}, message())
	if err != nil {
		t.Error(err)
	}

	err = listener.Close()
	if err != nil {
		t.Error(err)
	}

	session := <-received
	for _, want := range []string{
		"AUTH PLAIN", "MAIL FROM:<virtkeep@example.org>", "RCPT TO:<ops@example.org>", "RCPT TO:<night@example.org>",
		"Subject: 2 failed backups", reason,
	} {
		if !strings.Contains(session, want) {
			t.Errorf("the session does not have %q:\n%s", want, session)
		}
	}
}

// serveMail accepts one message and returns everything that the client said.
func serveMail(listener net.Listener) string {
	connection, err := listener.Accept()
	if err != nil {
		return err.Error()
	}

	var session []byte

	_, err = connection.Write([]byte("220 ready\r\n"))
	reading := false

	for scanner := bufio.NewScanner(connection); err == nil && scanner.Scan(); {
		line := scanner.Text()
		session = append(session, line+"\n"...)

		answer := "250 ok\r\n"

		switch {
		case strings.HasPrefix(line, "EHLO"):
			answer = "250-ready\r\n250 AUTH LOGIN PLAIN\r\n"
		case strings.HasPrefix(line, "AUTH PLAIN"):
			answer = "235 welcome\r\n"
		case reading && line != ".":
			continue
		case line == "DATA":
			answer = "354 go on\r\n"
			reading = true
		case line == "QUIT":
			answer = "221 bye\r\n"
		default:
			reading = false
		}

		_, err = connection.Write([]byte(answer))
	}

	err = errors.Join(err, connection.Close())
	if err != nil {
		return err.Error()
	}

	return string(session)
}
