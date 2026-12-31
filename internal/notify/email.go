package notify

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"time"

	"github.com/wneessen/go-mail"
)

const (
	portSubmission  = 587
	portSubmissions = 465
	portLocal       = 25

	mailLimit = 30 * time.Second
)

// server is a mail server.
type server struct {
	host     string
	user     string
	password string
	port     int
	// implicit means that the connection starts with TLS, instead of asking for it.
	implicit bool
	// local servers do not need encryption, and their certificate does not have the name localhost.
	local bool
}

// parseServer reads a DSN. Its errors do not contain it, because it can have a password.
func parseServer(dsn string) (server, error) {
	invalid := fmt.Errorf("%w: dsn must be smtp://USER:PASSWORD@HOST:PORT or smtps://", errChannel)

	parsed, err := url.Parse(dsn)
	if err != nil || parsed.Hostname() == "" || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return server{}, invalid
	}

	password, _ := parsed.User.Password()
	result := server{
		host: parsed.Hostname(), user: parsed.User.Username(), password: password, port: portSubmission,
		implicit: false, local: isLocal(parsed.Hostname()),
	}

	switch {
	case parsed.Scheme == "smtps":
		result.implicit, result.port = true, portSubmissions
	case parsed.Scheme != "smtp":
		return server{}, invalid
	case result.local:
		result.port = portLocal
	default:
	}

	const maxPort = 65535

	if parsed.Port() != "" {
		result.port, err = strconv.Atoi(parsed.Port())
		if err != nil || result.port < 1 || result.port > maxPort {
			return server{}, invalid
		}
	}

	return result, nil
}

func isLocal(host string) bool {
	address := net.ParseIP(host)

	return host == "localhost" || (address != nil && address.IsLoopback())
}

func (s server) options() []mail.Option {
	options := []mail.Option{mail.WithPort(s.port), mail.WithTimeout(mailLimit)}

	switch {
	case s.implicit:
		options = append(options, mail.WithSSL())
	case s.local:
		options = append(options, mail.WithTLSPolicy(mail.NoTLS))
	default:
		options = append(options, mail.WithTLSPolicy(mail.TLSMandatory))
	}

	if s.user != "" {
		options = append(options, s.authentication(), mail.WithUsername(s.user), mail.WithPassword(s.password))
	}

	return options
}

// authentication chooses the best method that the server has. The library never sends a password without encryption,
// unless it is asked to, but it does not leave the computer when the server is local.
func (s server) authentication() mail.Option {
	if s.implicit || !s.local {
		return mail.WithSMTPAuth(mail.SMTPAuthAutoDiscover)
	}

	return mail.WithOpportunisticSMTPAuth(mail.SMTPAuthSCRAMSHA256, mail.SMTPAuthSCRAMSHA1, mail.SMTPAuthCramMD5,
		mail.SMTPAuthPlainNoEnc, mail.SMTPAuthLoginNoEnc)
}

func (c Channel) sendEmail(ctx context.Context, message Message) error {
	target, err := parseServer(c.DSN)
	if err != nil {
		return err
	}

	letter := mail.NewMsg()

	err = letter.From(c.From)
	if err != nil {
		return fmt.Errorf("set the sender: %w", err)
	}

	err = letter.To(c.To...)
	if err != nil {
		return fmt.Errorf("set the recipients: %w", err)
	}

	letter.Subject(message.Subject)
	letter.SetBodyString(mail.TypeTextPlain, message.Text)

	client, err := mail.NewClient(target.host, target.options()...)
	if err != nil {
		return fmt.Errorf("prepare the mail: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, mailLimit)
	defer cancel()

	err = client.DialAndSendWithContext(ctx, letter)
	if err != nil {
		return fmt.Errorf("send the mail: %w", err)
	}

	return nil
}
