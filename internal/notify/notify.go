// Package notify sends warnings to the administrator.
package notify

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"net/mail"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/inode64/virtkeep/internal/post"
)

// The types of channel.
const (
	TypeEmail    = "email"
	TypeSlack    = "slack"
	TypeTelegram = "telegram"
	TypeWebhook  = "webhook"
)

const (
	settingDSN     = "dsn"
	settingFrom    = "from"
	settingTo      = "to"
	settingWebhook = "webhook"
	settingToken   = "token"
	settingChat    = "chat_id"

	contentType = "application/json"
	telegramAPI = "https://api.telegram.org/bot"

	// Telegram accepts 4096 characters, fewer than the others.
	maxText = 3500
)

var (
	errChannel = errors.New("invalid channel")
	errMissing = errors.New("a setting is missing")
	errForeign = errors.New("a setting belongs to another type")
)

// Channel is a way to reach the administrator. Each type uses some of the settings.
type Channel struct {
	Type string `yaml:"type"`
	// DSN is the mail server, such as smtp://user:password@example.org:587, or smtps:// for implicit TLS.
	DSN  string `yaml:"dsn"`
	From string `yaml:"from"`
	// Webhook is the address that receives the message, for slack and for webhook.
	Webhook string `yaml:"webhook"`
	Token   string `yaml:"token"`
	ChatID  string `yaml:"chat_id"`
	// To are the recipients of the mail.
	To []string `yaml:"to"`
}

// Message is a warning.
type Message struct {
	Event   string `json:"event"`
	Host    string `json:"host"`
	Subject string `json:"subject"`
	Text    string `json:"text"`
}

// Validate checks that the channel has the settings of its type and no other. Its errors do not contain the values,
// because most of them are secrets.
func (c Channel) Validate() error {
	required := c.requiredSettings()
	if required == nil {
		return fmt.Errorf("%w: the type must be email, slack, telegram or webhook", errChannel)
	}

	for name, value := range map[string]string{
		settingDSN: c.DSN, settingFrom: c.From, settingTo: strings.Join(c.To, ""), settingWebhook: c.Webhook,
		settingToken: c.Token, settingChat: c.ChatID,
	} {
		needed := slices.Contains(required, name)
		if needed && value == "" {
			return fmt.Errorf("%w: %s needs %s", errMissing, c.Type, name)
		}

		if !needed && value != "" {
			return fmt.Errorf("%w: %s does not use %s", errForeign, c.Type, name)
		}
	}

	switch c.Type {
	case TypeEmail:
		return c.validateEmail()
	case TypeTelegram:
		return nil
	default:
		return post.Validate(c.Webhook)
	}
}

func (c Channel) requiredSettings() []string {
	switch c.Type {
	case TypeEmail:
		return []string{settingDSN, settingFrom, settingTo}
	case TypeSlack, TypeWebhook:
		return []string{settingWebhook}
	case TypeTelegram:
		return []string{settingToken, settingChat}
	default:
		return nil
	}
}

func (c Channel) validateEmail() error {
	_, err := parseServer(c.DSN)
	if err != nil {
		return err
	}

	for _, address := range append([]string{c.From}, c.To...) {
		_, err = mail.ParseAddress(address)
		if err != nil {
			return fmt.Errorf("%w: %q is not a mail address", errChannel, address)
		}
	}

	return nil
}

// Send sends the message through every channel, and tells which ones failed.
func Send(ctx context.Context, channels map[string]Channel, sender post.Sender, message Message) error {
	// It can have the output of another program cut in the middle of a character, and JSON does not accept that.
	message.Text = strings.ToValidUTF8(message.Text, string(utf8.RuneError))
	if len(message.Text) > maxText {
		message.Text = strings.ToValidUTF8(message.Text[:maxText], "") + "…"
	}

	var wait sync.WaitGroup

	names := slices.Sorted(maps.Keys(channels))
	failures := make([]error, len(names))

	for index, name := range names {
		wait.Go(func() {
			err := channels[name].send(ctx, sender, message)
			if err != nil {
				failures[index] = fmt.Errorf("notify %s: %w", name, err)
			}
		})
	}

	wait.Wait()

	return errors.Join(failures...)
}

func (c Channel) send(ctx context.Context, sender post.Sender, message Message) error {
	text := message.Subject + "\n\n" + message.Text

	switch c.Type {
	case TypeEmail:
		return c.sendEmail(ctx, message)
	case TypeSlack:
		return sendJSON(ctx, sender, c.Webhook, map[string]string{"text": text})
	case TypeTelegram:
		return sendJSON(ctx, sender, telegramAPI+c.Token+"/sendMessage",
			map[string]string{settingChat: c.ChatID, "text": text})
	default:
		return sendJSON(ctx, sender, c.Webhook, message)
	}
}

func sendJSON(ctx context.Context, sender post.Sender, address string, content any) error {
	body, err := json.Marshal(content)
	if err != nil {
		return fmt.Errorf("encode the message: %w", err)
	}

	return sender.Send(ctx, address, contentType, body)
}
