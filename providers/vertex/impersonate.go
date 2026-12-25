package vertex

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"golang.org/x/oauth2"
)

// defaultIAMBase is the IAM Credentials API host.
const defaultIAMBase = "https://iamcredentials.googleapis.com"

// iamError is a non-2xx reply from generateAccessToken. It holds only the
// status; the body is never kept.
type iamError struct{ Status int }

func (e *iamError) Error() string { return fmt.Sprintf("iam generateAccessToken: status %d", e.Status) }

// iamSource mints access tokens for target through the IAM Credentials
// generateAccessToken endpoint, authenticating with the source token. It
// replaces google.golang.org/api/impersonate (see the plan's Spec deviations).
type iamSource struct {
	client *http.Client
	base   string
	target string
	now    func() time.Time
	source func(ctx context.Context) (*oauth2.Token, error)
}

// token calls generateAccessToken once.
func (s *iamSource) token(ctx context.Context) (*oauth2.Token, error) {
	src, err := s.source(ctx)
	if err != nil {
		return nil, err
	}
	body, _ := json.Marshal(map[string]any{"scope": []string{cloudPlatformScope}, "lifetime": "3600s"})
	u := s.base + "/v1/projects/-/serviceAccounts/" + url.PathEscape(s.target) + ":generateAccessToken"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build iam request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+src.AccessToken)
	req.Header.Set("User-Agent", "zapway")
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, &iamError{Status: resp.StatusCode}
	}
	var out struct {
		AccessToken string `json:"accessToken"`
		ExpireTime  string `json:"expireTime"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.AccessToken == "" {
		return nil, &iamError{Status: http.StatusBadGateway}
	}
	exp, err := time.Parse(time.RFC3339, out.ExpireTime)
	if err != nil {
		exp = s.now().Add(time.Hour)
	}
	return &oauth2.Token{AccessToken: out.AccessToken, TokenType: "Bearer", Expiry: exp}, nil
}
