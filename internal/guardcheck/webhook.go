package guardcheck

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// KindWebhook is an admin's own web service.
const KindWebhook = "webhook"

func init() {
	Register(Kind{
		ID: KindWebhook, Name: "Your own web service", CanHide: true,
		Does:   "Sends the text to a service you run, which answers allow, block or replace.",
		Misses: "whatever your service misses. Only text is sent, never images or files.",
		Fields: []Field{
			{Name: "url", Label: "Address", Type: FieldURL, Required: true, Destination: true,
				Help: "Receives a POST with the text as JSON. https, unless the host is listed in GW_ALLOWED_PRIVATE_HOSTS."},
			{Name: "header", Label: "Credential header", Type: FieldText, Help: "The header the credential travels in. Authorization when left empty."},
			{Name: "secret", Label: "Credential", Type: FieldSecret, Help: "Sent as the header's whole value. Stored encrypted and never shown again."},
		},
		Receiver: func(s map[string]string) string { return HostOf(s["url"]) },
		New:      newWebhook,
	})
}

type webhook struct {
	url, header, secret string
	client              *http.Client
}

func newWebhook(c Config) (Checker, error) {
	if _, err := ServiceURL(c.Env, "url", c.Settings["url"]); err != nil {
		return nil, err
	}
	header, err := CredentialHeader("header", c.Settings["header"])
	if err != nil {
		return nil, err
	}
	return &webhook{url: c.Settings["url"], header: header, secret: c.Secrets["secret"], client: c.Env.HTTP}, nil
}

// HeaderName reports whether a credential may travel in the header name.
func HeaderName(name string) bool {
	token := name != "" && len(name) <= 100 && !strings.ContainsFunc(name, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_'
	})
	lower := strings.ToLower(name)
	return token && lower != "host" && lower != "accept" && lower != "cookie" && !strings.HasPrefix(lower, "content-")
}

// Check implements Checker.
func (w *webhook) Check(ctx context.Context, r Request) (Verdict, error) {
	req, _, err := NewJSONRequest(ctx, w.url, map[string]any{"version": 1, "guardrail": r.Guardrail, "direction": r.Direction, "texts": r.Texts})
	if err != nil {
		return Verdict{}, err
	}
	if w.secret != "" {
		req.Header.Set(w.header, w.secret)
	}
	reply, err := Send(w.client, req)
	if err != nil {
		return Verdict{}, err
	}
	return parseReply(reply, len(r.Texts))
}

// parseReply reads the documented answer and nothing else:
// {"action":"allow|block"} or {"action":"replace","texts":[n strings]}.
func parseReply(body []byte, n int) (Verdict, error) {
	fields, ok := object(body)
	if !ok {
		return Verdict{}, FailAnswer
	}
	var v Verdict
	var texts []*string
	for name, raw := range fields {
		switch name {
		case "action":
			if json.Unmarshal(raw, &v.Action) != nil {
				return Verdict{}, FailAnswer
			}
		case "texts":
			if json.Unmarshal(raw, &texts) != nil {
				return Verdict{}, FailAnswer
			}
		default:
			return Verdict{}, FailAnswer
		}
	}
	switch v.Action {
	case Allow, Block:
		if len(texts) != 0 {
			return Verdict{}, FailAnswer
		}
	case Replace:
		if len(texts) != n {
			return Verdict{}, FailAnswer
		}
		for _, t := range texts {
			if t == nil {
				return Verdict{}, FailAnswer
			}
			v.Texts = append(v.Texts, *t)
		}
	default:
		return Verdict{}, FailAnswer
	}
	return v, nil
}

// object reads exactly one JSON object, refusing a repeated member: readers
// disagree on which one counts.
func object(body []byte) (map[string]json.RawMessage, bool) {
	dec := json.NewDecoder(bytes.NewReader(body))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, false
	}
	out := map[string]json.RawMessage{}
	for dec.More() {
		t, err := dec.Token()
		name, ok := t.(string)
		if _, dup := out[name]; err != nil || !ok || dup {
			return nil, false
		}
		var raw json.RawMessage
		if dec.Decode(&raw) != nil {
			return nil, false
		}
		out[name] = raw
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') {
		return nil, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, false
	}
	return out, true
}
