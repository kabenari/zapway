package alerts

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/zapway/zapway/internal/netguard"
	"github.com/zapway/zapway/internal/secrets"
)

// Settings, read from the environment only: the webhook URLs and the SMTP
// password are secrets, and flags show in ps.
const (
	EnvWebhookURL   = "GW_ALERT_WEBHOOK_URL"
	EnvSlackURL     = "GW_ALERT_SLACK_WEBHOOK_URL"
	EnvSMTPAddr     = "GW_ALERT_SMTP_ADDR" // host:port
	EnvSMTPUsername = "GW_ALERT_SMTP_USERNAME"
	EnvSMTPPassword = "GW_ALERT_SMTP_PASSWORD" //nolint:gosec // G101 false positive: a variable name
	EnvEmailFrom    = "GW_ALERT_EMAIL_FROM"
	EnvEmailTo      = "GW_ALERT_EMAIL_TO" // comma separated
)

// implicitTLSPort is the SMTP port that speaks TLS from the first byte.
const implicitTLSPort = "465"

// FromEnv returns the configured channels, none when nothing is set. Targets go
// through guard (nil allows no private host). No error contains a URL or a
// password.
func FromEnv(getenv func(string) string, guard *netguard.Guard) ([]Sender, error) {
	if guard == nil {
		guard = &netguard.Guard{}
	}
	get := func(k string) string { return strings.TrimSpace(getenv(k)) }
	var out []Sender
	var client *http.Client
	for _, h := range []struct {
		env, name string
		body      func(Alert) any
	}{
		{EnvWebhookURL, "webhook", func(a Alert) any {
			if a.Data != nil {
				return a.Data
			}
			return a
		}},
		{EnvSlackURL, "slack", func(a Alert) any { return map[string]string{"text": slackEscape(a.Text)} }},
	} {
		raw := get(h.env)
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
			return nil, fmt.Errorf("%s: want an http or https URL", h.env)
		}
		if err := guard.CheckHost(u.Hostname()); err != nil {
			return nil, fmt.Errorf("%s: %w", h.env, err)
		}
		if client == nil {
			client = &http.Client{
				Transport: guard.Transport(sendTimeout),
				// A redirect would hand the message to a host nobody typed in.
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			}
		}
		out = append(out, &httpSender{name: h.name, url: secrets.NewSecret(raw), client: client, body: h.body})
	}

	addr, user, pass := get(EnvSMTPAddr), get(EnvSMTPUsername), getenv(EnvSMTPPassword)
	from, to := get(EnvEmailFrom), get(EnvEmailTo)
	if addr == "" {
		if user != "" || pass != "" || from != "" || to != "" {
			return nil, fmt.Errorf("email settings are set without %s", EnvSMTPAddr)
		}
		return out, nil
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host == "" || port == "" {
		return nil, fmt.Errorf("%s: want host:port", EnvSMTPAddr)
	}
	if err := guard.CheckHost(host); err != nil {
		return nil, fmt.Errorf("%s: %w", EnvSMTPAddr, err)
	}
	if (user == "") != (pass == "") {
		return nil, fmt.Errorf("%s and %s must be set together", EnvSMTPUsername, EnvSMTPPassword)
	}
	sender, err := mail.ParseAddress(from)
	if err != nil {
		return nil, fmt.Errorf("%s: want one email address", EnvEmailFrom)
	}
	rcpts, err := mail.ParseAddressList(to)
	if err != nil {
		return nil, fmt.Errorf("%s: want email addresses, comma separated", EnvEmailTo)
	}
	return append(out, &smtpSender{
		host: host, port: port, user: user, pass: secrets.NewSecret(pass),
		from: sender, to: rcpts, dial: guard.DialContext(sendTimeout),
	}), nil
}

type httpSender struct {
	name   string
	url    secrets.Secret
	client *http.Client
	body   func(Alert) any
}

func (s *httpSender) Name() string { return s.name }

func (s *httpSender) Send(ctx context.Context, a Alert) error {
	b, err := json.Marshal(s.body(a))
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url.Reveal(), bytes.NewReader(b))
	if err != nil {
		return errors.New("request could not be built")
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := s.client.Do(req)
	if err != nil {
		// url.Error repeats the URL, which holds the token.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return err
	}
	defer func() { _ = res.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4<<10))
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return fmt.Errorf("status %d", res.StatusCode)
	}
	return nil
}

// slackEscape keeps a name from being read as Slack markup such as <!channel>.
func slackEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// clean replaces control characters, so a name cannot add lines or headers.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

type smtpSender struct {
	host, port, user string
	pass             secrets.Secret
	from             *mail.Address
	to               []*mail.Address
	dial             func(ctx context.Context, network, addr string) (net.Conn, error)
	roots            *tls.Config // tests only; nil verifies against the system roots
}

func (s *smtpSender) Name() string { return "email" }

// Mailer sends one plain-text message to one address over the configured SMTP
// server.
type Mailer interface {
	SendMail(ctx context.Context, to *mail.Address, subject, body string) error
}

// MailerOf returns the email channel among senders as a Mailer, or nil when
// SMTP is not set up.
func MailerOf(senders []Sender) Mailer {
	for _, s := range senders {
		if m, ok := s.(Mailer); ok {
			return m
		}
	}
	return nil
}

// Send delivers one alert to the configured recipients.
func (s *smtpSender) Send(ctx context.Context, a Alert) error {
	subject := fmt.Sprintf("zapway: %s budget at %d%% (%s)", a.Period, a.Threshold, clean(a.Name))
	if a.Data != nil {
		subject = "zapway: " + clean(a.Name)
	}
	return s.deliver(ctx, s.to, subject, a.Text)
}

// SendMail implements Mailer.
func (s *smtpSender) SendMail(ctx context.Context, to *mail.Address, subject, body string) error {
	return s.deliver(ctx, []*mail.Address{to}, clean(subject), body)
}

// deliver sends one message. Credentials are only sent over TLS.
func (s *smtpSender) deliver(ctx context.Context, rcpts []*mail.Address, subject, body string) error {
	conn, err := s.dial(ctx, "tcp", net.JoinHostPort(s.host, s.port))
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if d, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(d); err != nil {
			return err
		}
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if s.roots != nil {
		cfg = s.roots.Clone()
	}
	cfg.ServerName = s.host
	secure := s.port == implicitTLSPort
	if secure {
		conn = tls.Client(conn, cfg)
	}
	c, err := smtp.NewClient(conn, s.host)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if ok, _ := c.Extension("STARTTLS"); ok && !secure {
		if err := c.StartTLS(cfg); err != nil {
			return err
		}
		secure = true
	}
	if s.user != "" {
		if !secure {
			return errors.New("the server offers no TLS, so the password was not sent")
		}
		if err := c.Auth(smtp.PlainAuth("", s.user, s.pass.Reveal(), s.host)); err != nil {
			return err
		}
	}
	if err := c.Mail(s.from.Address); err != nil {
		return err
	}
	to := make([]string, len(rcpts))
	for i, r := range rcpts {
		if err := c.Rcpt(r.Address); err != nil {
			return err
		}
		to[i] = r.String()
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMIME-Version: 1.0\r\n"+
		"Content-Type: text/plain; charset=utf-8\r\n\r\n%s\r\n",
		s.from.String(), strings.Join(to, ", "), mime.QEncoding.Encode("utf-8", subject),
		time.Now().UTC().Format(time.RFC1123Z), body)
	if err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}
