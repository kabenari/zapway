package guardcheck

// What the outside services (WI-80) share.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
)

// ServiceURL reads the address setting called name: an absolute URL without
// credentials, query or fragment, whose host may be dialled, and https unless
// the operator listed the host.
func ServiceURL(env Env, name, raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New(name + " must be an absolute https URL without credentials, query or fragment")
	}
	if env.CheckHost != nil {
		if err := env.CheckHost(u.Hostname()); err != nil {
			return nil, errors.New(name + ": " + err.Error())
		}
	}
	if u.Scheme == "http" && (env.Listed == nil || !env.Listed(u.Hostname())) {
		return nil, errors.New(name + " must use https unless the host is listed in GW_ALLOWED_PRIVATE_HOSTS")
	}
	return u, nil
}

// CredentialHeader is the header a credential travels in: Authorization when
// the setting called name is empty.
func CredentialHeader(name, header string) (string, error) {
	if header == "" {
		return "Authorization", nil
	}
	if !HeaderName(header) {
		return "", errors.New(name + " must be a header name the gateway does not set itself")
	}
	return header, nil
}

// List reads a comma separated setting.
func List(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' })
}

// NewJSONRequest makes a POST of body as JSON and returns the bytes too, for a
// service whose requests are signed.
func NewJSONRequest(ctx context.Context, url string, body any) (*http.Request, []byte, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, nil, FailOther
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return nil, nil, FailSettings
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	return req, raw, nil
}

// Send sends req once and returns the body of a 200. Every error is a Failure.
func Send(client *http.Client, req *http.Request) ([]byte, error) {
	resp, err := client.Do(req) //nolint:gosec // G704: an admin's setting, dialled by the guarded client that follows no redirect
	if err != nil {
		return nil, TransportError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, ResponseFailure(resp.StatusCode)
	}
	reply, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, TransportError(err)
	}
	return reply, nil
}

// atOnce is the most calls one check makes at the same time.
const atOnce = 4

// PerText asks about each text on its own. Any block wins and stops the rest;
// otherwise a failed call fails the check. A Replace verdict of check holds the
// one changed text.
func PerText(ctx context.Context, texts []string, check func(context.Context, string) (Verdict, error)) (Verdict, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	verdicts := make([]Verdict, len(texts))
	errs := make([]error, len(texts))
	slots := make(chan struct{}, atOnce)
	var wg sync.WaitGroup
	for i, text := range texts {
		slots <- struct{}{}
		if err := ctx.Err(); err != nil {
			errs[i] = TransportError(err)
			<-slots
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			verdicts[i], errs[i] = check(ctx, text)
			if errs[i] == nil && verdicts[i].Action == Block {
				cancel()
			}
		}()
	}
	wg.Wait()
	if slices.ContainsFunc(verdicts, func(v Verdict) bool { return v.Action == Block }) {
		return Verdict{Action: Block}, nil
	}
	out := Verdict{Action: Allow}
	changed := slices.Clone(texts)
	for i, v := range verdicts {
		if errs[i] != nil {
			return Verdict{}, errs[i]
		}
		if v.Action == Replace && len(v.Texts) == 1 {
			out.Action, changed[i] = Replace, v.Texts[0]
		}
	}
	if out.Action == Replace {
		out.Texts = changed
	}
	return out, nil
}

// Span is a part of a text to hide, in code points, and what to put there.
type Span struct {
	Start, End int
	With       string
}

// Mask hides the spans of text; overlapping ones become one, named after the
// first. It reports false when a span is not inside the text.
func Mask(text string, spans []Span) (string, bool) {
	runes := []rune(text)
	spans = slices.Clone(spans)
	slices.SortFunc(spans, func(a, b Span) int { return cmp.Or(a.Start-b.Start, b.End-a.End) })
	var merged []Span
	for _, s := range spans {
		if s.Start < 0 || s.End <= s.Start || s.End > len(runes) {
			return "", false
		}
		if n := len(merged); n > 0 && s.Start < merged[n-1].End {
			merged[n-1].End = max(merged[n-1].End, s.End)
			continue
		}
		merged = append(merged, s)
	}
	var out strings.Builder
	done := 0
	for _, s := range merged {
		out.WriteString(string(runes[done:s.Start]) + s.With)
		done = s.End
	}
	out.WriteString(string(runes[done:]))
	return out.String(), true
}

// Strings lists the string values of the members called key, at any depth of a
// JSON document.
func Strings(raw []byte, key string) []string {
	var doc any
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	var out []string
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for name, member := range v {
				if s, ok := member.(string); ok && name == key {
					out = append(out, s)
				}
				walk(member)
			}
		case []any:
			for _, item := range v {
				walk(item)
			}
		}
	}
	walk(doc)
	return out
}
