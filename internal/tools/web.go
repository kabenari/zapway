package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zapway/zapway/internal/mcp"
	"github.com/zapway/zapway/internal/netguard"
	"github.com/zapway/zapway/internal/store"
)

const webTimeout = 20 * time.Second

// webReply is a web tool's answer as the model reads it.
type webReply struct {
	Status int    `json:"status"`
	Body   string `json:"body"`
	CutOff bool   `json:"cut_off,omitempty"`
}

// callWeb sends the arguments to the tool's one address: as the query of a GET,
// or the JSON body of a POST. The address is the approved one; nothing in the
// arguments changes it.
func (c *Catalog) callWeb(ctx context.Context, t store.Tool, args []byte) (webReply, error) {
	var out webReply
	secret := ""
	if t.Secret != "" {
		if c.c.Cipher == nil {
			return out, toolError("the gateway has no master key, so it cannot open the tool's credential")
		}
		plain, err := c.c.Cipher.Open(t.Secret, Label(t.ID, t.URL))
		if err != nil {
			return out, toolError("the tool's credential cannot be opened")
		}
		secret = string(plain)
	}
	u, err := url.Parse(t.URL)
	if err != nil {
		return out, toolError("the tool's address is not valid")
	}
	var body io.Reader
	if t.Method == http.MethodPost {
		body = bytes.NewReader(args)
	} else if u.RawQuery, err = query(args); err != nil {
		return out, err
	}
	ctx, cancel := context.WithTimeout(ctx, webTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, t.Method, u.String(), body)
	if err != nil {
		return out, toolError("the tool's address is not valid")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json, text/plain")
	if t.AuthHeader != "" && secret != "" {
		req.Header.Set(t.AuthHeader, secret)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// The client's error names the address with its query: never passed on.
		if errors.Is(err, netguard.ErrBlocked) {
			return out, toolError("the tool's address is not allowed")
		}
		return out, toolError("the tool's address could not be reached")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return out, toolError("the tool's address redirected, which is not followed")
	}
	// Read past the limit by the credential's length, so that one cut in half
	// at the limit is still found and removed.
	raw, err := io.ReadAll(io.LimitReader(resp.Body, int64(MaxResult+2*len(secret)+1)))
	if err != nil {
		return out, toolError("the tool's reply could not be read")
	}
	out.Status = resp.StatusCode
	text := scrub(raw, secret, u.RawQuery)
	if !utf8.ValidString(text) {
		text = strings.ToValidUTF8(text, "")
	}
	if len(text) > MaxResult/2 {
		text, out.CutOff = strings.ToValidUTF8(text[:MaxResult/2], ""), true
	}
	out.Body = text
	return out, nil
}

// scrub removes the credential from a reply, in the forms an echo would take.
func scrub(raw []byte, secret, query string) string {
	if secret == "" {
		return string(raw)
	}
	text := string(raw)
	if json.Valid(raw) {
		text = string(mcp.Scrub(raw, secret))
	}
	text = mcp.ScrubText(text, secret)
	_, token, ok := strings.Cut(secret, " ")
	if !ok {
		token = secret
	}
	if len(token) >= 4 {
		for _, form := range []string{url.QueryEscape(token), url.PathEscape(token)} {
			text = strings.ReplaceAll(text, form, "[redacted]")
		}
	}
	return text
}

// query writes an object of plain values as a query string; a list repeats its
// name.
func query(args []byte) (string, error) {
	v, err := decode(args)
	if err != nil {
		return "", toolError("the arguments are not JSON")
	}
	m, _ := v.(map[string]any)
	q := url.Values{}
	add := func(name string, x any) error {
		switch s := x.(type) {
		case string:
			q.Add(name, s)
		case json.Number:
			q.Add(name, s.String())
		case bool:
			q.Add(name, map[bool]string{true: "true", false: "false"}[s])
		case nil:
		default:
			return toolError("a GET tool takes plain values and lists of them only")
		}
		return nil
	}
	for name, x := range m {
		list, ok := x.([]any)
		if !ok {
			list = []any{x}
		}
		for _, e := range list {
			if err := add(name, e); err != nil {
				return "", err
			}
		}
	}
	return q.Encode(), nil
}
