package mcp

import (
	"bytes"
	"encoding/json"
	"strings"
)

const redacted = "[redacted]"

// secretForms lists what must never reach a client: the header value and, for
// "Bearer x" and the like, the token alone.
func secretForms(secret string) []string {
	if secret == "" {
		return nil
	}
	forms := []string{secret}
	if _, token, ok := strings.Cut(secret, " "); ok && len(strings.TrimSpace(token)) >= 4 {
		forms = append(forms, strings.TrimSpace(token))
	}
	return forms
}

func scrubString(s string, forms []string) string {
	for _, f := range forms {
		s = strings.ReplaceAll(s, f, redacted)
	}
	return s
}

// scrubJSON removes the credential from every string and object key of a
// server's JSON, so a server that echoes it cannot hand it to a client. JSON
// that does not decode is replaced by null.
func scrubJSON(raw json.RawMessage, secret string) json.RawMessage {
	forms := secretForms(secret)
	if len(raw) == 0 || forms == nil {
		return raw
	}
	var v any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if d.Decode(&v) != nil {
		return json.RawMessage("null")
	}
	b, err := json.Marshal(scrubValue(v, forms))
	if err != nil {
		return json.RawMessage("null")
	}
	return b
}

func scrubValue(v any, forms []string) any {
	switch x := v.(type) {
	case string:
		return scrubString(x, forms)
	case []any:
		for i := range x {
			x[i] = scrubValue(x[i], forms)
		}
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[scrubString(k, forms)] = scrubValue(val, forms)
		}
		return out
	}
	return v
}

// Scrub removes a credential from every string and key of a JSON document, for
// the other packages that carry a server's or a tool's reply (WI-68).
func Scrub(raw json.RawMessage, secret string) json.RawMessage { return scrubJSON(raw, secret) }

// ScrubText removes a credential from text.
func ScrubText(s, secret string) string { return scrubString(s, secretForms(secret)) }
