package alerts

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/mail"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/netguard"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
)

const (
	pagerDutyUS = "https://events.pagerduty.com/v2/enqueue"
	pagerDutyEU = "https://events.eu.pagerduty.com/v2/enqueue"
	// maxSummary is the longest summary PagerDuty takes.
	maxSummary = 1024

	actionTrigger = "trigger"
	actionResolve = "resolve"

	statusFired    = "fired"
	statusResolved = "resolved"
)

var (
	errSecret = errors.New("the stored secret could not be read")
	errNoTLS  = errors.New("the server offers no TLS, so the password was not sent")
	errLogin  = errors.New("the server refused the login")
)

// statusError is an HTTP answer that is not a success.
type statusError int

func (e statusError) Error() string { return "status " + strconv.Itoa(int(e)) }

// outgoing is one message to a channel an admin added. It is also the body of
// the webhook type.
type outgoing struct {
	ID        string          `json:"id"`
	Type      string          `json:"type"`
	Status    string          `json:"status"`
	Title     string          `json:"title"`
	Text      string          `json:"text"`
	Severity  string          `json:"severity"`
	OrgID     string          `json:"org_id"`
	TeamID    string          `json:"team_id"`
	CreatedAt time.Time       `json:"created_at"`
	Data      json.RawMessage `json:"data"`
	// deliveryID is the webhook-id, the same on every retry.
	deliveryID string
}

// message is what a delivery of an event says.
func message(e store.AlertEvent, d store.AlertDelivery) outgoing {
	m := outgoing{ID: e.ID, Type: e.Kind, Status: statusFired, Title: strings.TrimPrefix(e.Title, "zapway: "), Text: e.Text,
		Severity: e.Severity, OrgID: e.OrgID, TeamID: e.TeamID, CreatedAt: e.CreatedAt, Data: json.RawMessage(e.Data),
		deliveryID: d.ID}
	if d.Phase == store.AlertEnded {
		m.Status, m.Text = statusResolved, m.Title+": recovered."
		m.Title = "recovered: " + m.Title
	}
	return m
}

// guardedClient posts only to hosts the guard allows and follows no redirect,
// which would hand a message to a host nobody typed in.
func guardedClient(guard *netguard.Guard) *http.Client {
	return &http.Client{
		Transport:     guard.Transport(sendTimeout),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// post sends a JSON body. Its errors never hold the URL, which can be a secret.
func post(ctx context.Context, client *http.Client, target string, body []byte, headers map[string]string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return errors.New("request could not be built")
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := client.Do(req)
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
		return statusError(res.StatusCode)
	}
	return nil
}

// send delivers one message to a channel an admin added.
func (h *Hub) send(ctx context.Context, c store.AlertChannel, m outgoing) error {
	sec, err := h.openSecrets(c)
	if err != nil {
		return err
	}
	cfg := Config(c)
	postJSON := func(target string, body any, headers map[string]string) error {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		return post(ctx, h.client, target, b, headers)
	}
	// The server's list of allowed hosts may have changed since the save.
	secretTarget := func() (string, error) {
		u, err := url.Parse(sec[secretURL])
		if err != nil || (u.Scheme != "https" && !h.o.Guard.Listed(u.Hostname())) {
			return "", netguard.ErrBlocked
		}
		if err := h.o.Guard.CheckHost(u.Hostname()); err != nil {
			return "", err
		}
		return sec[secretURL], nil
	}
	switch c.Type {
	case TypeSlack:
		target, err := secretTarget()
		if err != nil {
			return err
		}
		return postJSON(target, map[string]string{"text": slackEscape(m.Text)}, nil)
	case TypeTeams:
		target, err := secretTarget()
		if err != nil {
			return err
		}
		return postJSON(target, teamsCard(m), nil)
	case TypeWebhook:
		target, err := secretTarget()
		if err != nil {
			return err
		}
		body, err := json.Marshal(m)
		if err != nil {
			return err
		}
		ts := strconv.FormatInt(h.o.Now().Unix(), 10)
		signature, err := sign(sec[secretSigning], m.deliveryID, ts, body)
		if err != nil {
			return err
		}
		return post(ctx, h.client, target, body, map[string]string{
			"webhook-id": m.deliveryID, "webhook-timestamp": ts, "webhook-signature": signature})
	case TypePagerDuty:
		target := pagerDutyUS
		if cfg.Region == regionEU {
			target = pagerDutyEU
		}
		if h.o.PagerDutyURL != "" {
			target = h.o.PagerDutyURL
		}
		body := map[string]any{"routing_key": sec[secretRouting], "event_action": actionResolve, "dedup_key": m.ID}
		if m.Status == statusFired {
			summary := m.Text
			if len(summary) > maxSummary {
				summary = strings.ToValidUTF8(summary[:maxSummary], "")
			}
			body["event_action"] = actionTrigger
			body["payload"] = map[string]any{"summary": summary, "source": "zapway", "severity": m.Severity}
		}
		return postJSON(target, body, nil)
	case TypeEmail:
		return h.mailer(cfg, sec).Send(ctx, Alert{Name: m.Title, Text: m.Text, Data: m.Data})
	}
	return errors.New("unknown channel type")
}

// sign is the Standard Webhooks signature of one message.
func sign(secret, id, timestamp string, body []byte) (string, error) {
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, signingPrefix))
	if err != nil {
		return "", errSecret
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(id + "." + timestamp + "."))
	_, _ = mac.Write(body)
	return "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil)), nil
}

// teamsCard is an adaptive card for a Teams Workflows webhook. Text runs are
// shown as written, so a name cannot add a link.
func teamsCard(m outgoing) any {
	block := func(text, weight string) any {
		run := map[string]any{"type": "TextRun", "text": text}
		if weight != "" {
			run["weight"] = weight
		}
		return map[string]any{"type": "RichTextBlock", "inlines": []any{run}}
	}
	return map[string]any{"type": "message", "attachments": []any{map[string]any{
		"contentType": "application/vnd.microsoft.card.adaptive",
		"content": map[string]any{"$schema": "http://adaptivecards.io/schemas/adaptive-card.json", "type": "AdaptiveCard",
			"version": "1.4", "body": []any{block(m.Title, "bolder"), block(m.Text, "")}},
	}}}
}

func (h *Hub) mailer(cfg ChannelConfig, sec map[string]string) *smtpSender {
	host, port, _ := net.SplitHostPort(cfg.Address)
	from, err := mail.ParseAddress(cfg.From)
	if err != nil {
		from = &mail.Address{}
	}
	var to []*mail.Address
	for _, v := range cfg.To {
		if a, err := mail.ParseAddress(v); err == nil {
			to = append(to, a)
		}
	}
	return &smtpSender{host: host, port: port, user: cfg.Username, pass: secrets.NewSecret(sec[secretPassword]),
		from: from, to: to, dial: h.o.Guard.DialContext(sendTimeout), roots: h.smtpRoots}
}

// reason says why a send failed, from a fixed set of phrases: never the other
// side's words, and never an address.
func reason(err error) string {
	var status statusError
	var netErr net.Error
	var dns *net.DNSError
	var op *net.OpError
	var cert *tls.CertificateVerificationError
	var smtpErr *textproto.Error
	switch {
	case errors.As(err, &status):
		return fmt.Sprintf("answered with status %d", int(status))
	case errors.Is(err, netguard.ErrBlocked):
		return "address not allowed"
	case errors.Is(err, errSecret), errors.Is(err, errNoTLS), errors.Is(err, errLogin):
		for _, e := range []error{errSecret, errNoTLS, errLogin} {
			if errors.Is(err, e) {
				return e.Error()
			}
		}
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return "timed out"
	case errors.As(err, &cert):
		return "the secure connection failed"
	case errors.As(err, &smtpErr):
		return "the server refused the message"
	case errors.As(err, &dns), errors.As(err, &op) && op.Op == "dial":
		return "could not connect"
	}
	return "could not send"
}
