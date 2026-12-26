// Package rest is the HTTP plumbing shared by the small audio and decision
// adapters: base URL checks, one credential per attempt, no redirects, bounded
// reads and error mapping.
package rest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

const (
	// MaxBody caps a success body that is read whole.
	MaxBody      = 32 << 20
	maxErrorBody = 64 << 10
	// Unparseable replaces the message of an error body that cannot be read;
	// the raw body is never copied into an error.
	Unparseable = "unparseable upstream error body"
)

// Client is one configured upstream.
type Client struct {
	base     string
	http     *http.Client
	creds    provider.CredentialPool
	auth     func(h http.Header, secret string)
	mapError func(resp *http.Response, body []byte) *gwerr.Error
}

// New validates cfg against m and returns a client. auth sets the credential
// header. The settings keys must be non-secret fields of the auth mode; their
// string values are returned.
func New(cfg provider.Config, m provider.Manifest, creds provider.CredentialPool,
	auth func(http.Header, string), mapError func(*http.Response, []byte) *gwerr.Error) (*Client, map[string]string, error) {
	base := cfg.BaseURL
	if base == "" {
		base = m.DefaultBaseURL
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, nil, fmt.Errorf("init: base_url must be an absolute http(s) URL without credentials, query or fragment: %w", provider.ErrInvalidConfig)
	}
	mode, ok := m.Mode(cfg.AuthMode)
	if !ok {
		return nil, nil, fmt.Errorf("init: unknown auth mode %q: %w", cfg.AuthMode, provider.ErrInvalidConfig)
	}
	settings := map[string]string{}
	if raw := bytes.TrimSpace(cfg.Settings); len(raw) > 0 && !bytes.Equal(raw, []byte("null")) {
		if err := json.Unmarshal(raw, &settings); err != nil {
			return nil, nil, fmt.Errorf("init: settings must be an object of strings: %w", provider.ErrInvalidConfig)
		}
		for key := range settings {
			if !slices.ContainsFunc(mode.Fields, func(f provider.Field) bool { return f.Name == key && !f.Secret }) {
				return nil, nil, fmt.Errorf("init: unknown setting %q: %w", key, provider.ErrInvalidConfig)
			}
		}
	}
	hc := &http.Client{Transport: http.DefaultTransport}
	if cfg.HTTPClient != nil {
		c := *cfg.HTTPClient
		hc = &c
	}
	// Never follow redirects: the key must not reach a host the admin did not set.
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{base: strings.TrimRight(base, "/"), http: hc, creds: creds, auth: auth, mapError: mapError}, settings, nil
}

// Post sends one request and returns the open 2xx response. path holds the
// query. Every other outcome is an error, already reported to the credential
// pool.
func (c *Client) Post(ctx context.Context, path, contentType string, body []byte) (*http.Response, error) {
	cred, err := c.creds.Pick(ctx)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		return nil, gwerr.Wrap(gwerr.KindAuth, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, gwerr.Wrap(gwerr.KindUpstream, errors.New("build request failed"))
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("User-Agent", "zapway")
	c.auth(req.Header, cred.Secret.Reveal())
	resp, err := c.http.Do(req)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr // the caller gave up; not a provider failure
		}
		terr := gwerr.FromTransport(err)
		c.creds.Report(cred.ID, terr)
		return nil, terr
	}
	if resp.StatusCode/100 == 2 {
		c.creds.Report(cred.ID, nil)
		return resp, nil
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	mapped := c.mapError(resp, raw)
	c.creds.Report(cred.ID, mapped)
	return nil, mapped
}

// Read reads a success body whole, under MaxBody, and closes it.
func Read(ctx context.Context, resp *http.Response) ([]byte, error) {
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxBody+1))
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		return nil, gwerr.FromTransport(err)
	}
	if len(raw) > MaxBody {
		return nil, gwerr.Wrap(gwerr.KindUpstream, errors.New("response body exceeds the size limit"))
	}
	return raw, nil
}

// Unsupported is the error for a request the provider cannot honour.
func Unsupported(message string) *gwerr.Error {
	return gwerr.New(gwerr.KindBadRequest, http.StatusBadRequest, "unsupported_parameter", message)
}

// Unreadable is the error for a success body that cannot be understood.
func Unreadable() *gwerr.Error {
	return gwerr.Wrap(gwerr.KindUpstream, errors.New("unreadable upstream response"))
}
