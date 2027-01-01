// Package modelarmor checks text with Google Cloud Model Armor (WI-80).
package modelarmor

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"golang.org/x/oauth2/jwt"

	"github.com/zapway/zapway/internal/guardcheck"
)

const (
	scope = "https://www.googleapis.com/auth/cloud-platform"
	// tokenURI is the only token endpoint a pasted key may name.
	tokenURI = "https://oauth2.googleapis.com/token" //nolint:gosec // G101: a public endpoint, not a credential
	// refreshBefore is how long before it expires a token is replaced.
	refreshBefore = time.Minute

	noMatch = "NO_MATCH_FOUND"
	matched = "MATCH_FOUND"
	sdp     = "sdpFilterResult"
)

// The allow-lists: none of these can change the host or leave its part of the
// path.
var (
	projectPattern  = regexp.MustCompile(`^([a-z][a-z0-9-]{4,28}[a-z0-9]|[0-9]{6,20})$`)
	locationPattern = regexp.MustCompile(`^[a-z]+(-[a-z]+[0-9]{1,2})?$`)
	templatePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,63}$`)
)

func init() {
	guardcheck.Register(guardcheck.Kind{
		ID: "model-armor", Name: "Google Model Armor", Outside: true, CanHide: true,
		Docs: "https://cloud.google.com/security-command-center/docs/sanitize-prompts-responses",
		Does: "Sends the text to Model Armor in your Google Cloud project, which applies a template you made there: " +
			"it blocks, or hides sensitive data.",
		Misses: "what your template does not screen. Record only keeps that it matched, not which filter.",
		Fields: []guardcheck.Field{
			{Name: "project", Label: "Project", Type: guardcheck.FieldText, Required: true, Destination: true, Help: "The project ID or number."},
			{Name: "location", Label: "Location", Type: guardcheck.FieldText, Required: true, Destination: true, Help: "Such as us-central1."},
			{Name: "template", Label: "Template", Type: guardcheck.FieldText, Required: true, Destination: true, Help: "The template's ID."},
			{Name: "service_account_json", Label: "Service account key", Type: guardcheck.FieldSecret, Required: true,
				Help: "The whole JSON key file, on one line when sent through the API. Its account needs Model Armor User."},
		},
		Receiver: func(s map[string]string) string { return "Google Model Armor in " + s["location"] },
		New:      newChecker,
	})
}

type checker struct {
	base   string
	key    *jwt.Config
	client *http.Client

	lock  chan struct{} // guards token
	token *oauth2.Token
}

// parseKey reads a service account key, and only that: other credential shapes
// can read local files or call any address. The error holds nothing of it.
func parseKey(blob string) (*jwt.Config, error) {
	bad := errors.New("service_account_json must be a service_account JSON key of " + tokenURI)
	var f struct {
		Type     string `json:"type"`
		Email    string `json:"client_email"`
		TokenURI string `json:"token_uri"`
	}
	if json.Unmarshal([]byte(blob), &f) != nil || f.Type != "service_account" || f.Email == "" || f.TokenURI != tokenURI {
		return nil, bad
	}
	cfg, err := google.JWTConfigFromJSON([]byte(blob), scope)
	if err != nil {
		return nil, bad
	}
	block, _ := pem.Decode(cfg.PrivateKey)
	if block == nil {
		return nil, bad
	}
	if _, err := x509.ParsePKCS8PrivateKey(block.Bytes); err != nil {
		if _, err := x509.ParsePKCS1PrivateKey(block.Bytes); err != nil {
			return nil, bad
		}
	}
	cfg.TokenURL = tokenURI
	return cfg, nil
}

func newChecker(c guardcheck.Config) (guardcheck.Checker, error) {
	project, location, template := c.Settings["project"], c.Settings["location"], c.Settings["template"]
	switch {
	case !projectPattern.MatchString(project):
		return nil, errors.New("project must be a project ID or number")
	case !locationPattern.MatchString(location):
		return nil, errors.New("location must be a location such as us-central1")
	case !templatePattern.MatchString(template):
		return nil, errors.New("template must be a template ID")
	}
	key, err := parseKey(c.Secrets["service_account_json"])
	if err != nil {
		return nil, err
	}
	return &checker{key: key, client: c.Env.HTTP, lock: make(chan struct{}, 1),
		base: "https://modelarmor." + location + ".rep.googleapis.com/v1/projects/" + project +
			"/locations/" + location + "/templates/" + template}, nil
}

// tap keeps what the token call met, which the oauth2 library's errors lose,
// and binds the call to the check: the library posts without a context.
type tap struct {
	ctx    context.Context
	next   http.RoundTripper
	status int
	err    error
}

func (t *tap) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(r.WithContext(t.ctx))
	if t.err = err; err == nil {
		t.status = resp.StatusCode
	}
	return resp, err
}

// accessToken returns the cached token, or fetches one through the guarded
// client.
func (m *checker) accessToken(ctx context.Context) (string, error) {
	select {
	case m.lock <- struct{}{}:
		defer func() { <-m.lock }()
	case <-ctx.Done():
		return "", guardcheck.TransportError(ctx.Err())
	}
	if m.token != nil && time.Until(m.token.Expiry) > refreshBefore {
		return m.token.AccessToken, nil
	}
	seen := &tap{ctx: ctx, next: m.client.Transport}
	client := &http.Client{Transport: seen, CheckRedirect: m.client.CheckRedirect}
	token, err := m.key.TokenSource(context.WithValue(ctx, oauth2.HTTPClient, client)).Token()
	switch {
	case seen.err != nil:
		return "", guardcheck.TransportError(seen.err)
	// Google answers 400 for a key it does not accept.
	case seen.status == http.StatusBadRequest:
		return "", guardcheck.FailCredentials
	case seen.status != http.StatusOK && seen.status != 0:
		return "", guardcheck.ResponseFailure(seen.status)
	case ctx.Err() != nil:
		return "", guardcheck.TransportError(ctx.Err())
	case err != nil || token.AccessToken == "" || token.Expiry.IsZero():
		return "", guardcheck.FailAnswer
	}
	m.token = token
	return token.AccessToken, nil
}

// Check implements guardcheck.Checker.
func (m *checker) Check(ctx context.Context, r guardcheck.Request) (guardcheck.Verdict, error) {
	token, err := m.accessToken(ctx)
	if err != nil {
		return guardcheck.Verdict{}, err
	}
	op, field := ":sanitizeUserPrompt", "userPromptData"
	if r.Direction == guardcheck.DirReply {
		op, field = ":sanitizeModelResponse", "modelResponseData"
	}
	return guardcheck.PerText(ctx, r.Texts, func(ctx context.Context, text string) (guardcheck.Verdict, error) {
		req, _, err := guardcheck.NewJSONRequest(ctx, m.base+op, map[string]any{field: map[string]string{"text": text}})
		if err != nil {
			return guardcheck.Verdict{}, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		raw, err := guardcheck.Send(m.client, req)
		if err != nil {
			return guardcheck.Verdict{}, err
		}
		return read(raw)
	})
}

// read takes the verdict of one sanitize reply.
func read(raw []byte) (guardcheck.Verdict, error) {
	var reply struct {
		Result struct {
			State      string          `json:"filterMatchState"`
			Invocation string          `json:"invocationResult"`
			Filters    json.RawMessage `json:"filterResults"`
		} `json:"sanitizationResult"`
	}
	if json.Unmarshal(raw, &reply) != nil || reply.Result.Invocation != "SUCCESS" {
		return guardcheck.Verdict{}, guardcheck.FailAnswer
	}
	switch reply.Result.State {
	case noMatch:
		return guardcheck.Verdict{Action: guardcheck.Allow}, nil
	case matched:
	default:
		return guardcheck.Verdict{}, guardcheck.FailAnswer
	}
	if text, ok := deidentified(reply.Result.Filters); ok {
		return guardcheck.Verdict{Action: guardcheck.Replace, Texts: []string{text}}, nil
	}
	return guardcheck.Verdict{Action: guardcheck.Block}, nil
}

// deidentified returns the changed text when sensitive data is all that matched
// and Model Armor rewrote it. filterResults is a list in the guide and a map in
// the generated clients; both hold objects with one "...FilterResult" member.
func deidentified(filters json.RawMessage) (string, bool) {
	var list []map[string]json.RawMessage
	if json.Unmarshal(filters, &list) != nil {
		var byName map[string]map[string]json.RawMessage
		if json.Unmarshal(filters, &byName) != nil {
			return "", false
		}
		list = nil
		for _, f := range byName {
			list = append(list, f)
		}
	}
	var found []string
	var text *string
	for _, f := range list {
		for name, body := range f {
			if !slices.Contains(guardcheck.Strings(body, "matchState"), matched) {
				continue
			}
			found = append(found, name)
			if name != sdp {
				continue
			}
			var s struct {
				Deidentify struct {
					Data struct {
						Text *string `json:"text"`
					} `json:"data"`
				} `json:"deidentifyResult"`
			}
			if json.Unmarshal(body, &s) == nil {
				text = s.Deidentify.Data.Text
			}
		}
	}
	if len(found) != 1 || found[0] != sdp || text == nil {
		return "", false
	}
	return *text, true
}
