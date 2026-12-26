package vertex

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"golang.org/x/oauth2/jwt"

	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

const (
	// cloudPlatformScope is the scope used by every mode.
	cloudPlatformScope = "https://www.googleapis.com/auth/cloud-platform"
	// googleTokenURI is the only token endpoint a pasted key may name.
	googleTokenURI = "https://oauth2.googleapis.com/token" //nolint:gosec // G101: a public endpoint, not a credential
	// refreshWindow is how long before expiry a token is replaced.
	refreshWindow = 5 * time.Minute
	// tokenCallTimeout bounds one token or IAM call, whatever the request context does.
	tokenCallTimeout = 30 * time.Second
)

const redacted = "[redacted]"

// keyBlob is a parsed service-account key. It redacts itself in every formatter.
type keyBlob struct{ cfg *jwt.Config }

// LogValue implements slog.LogValuer.
func (keyBlob) LogValue() slog.Value { return slog.StringValue(redacted) }

// String implements fmt.Stringer.
func (keyBlob) String() string { return redacted }

// GoString implements fmt.GoStringer.
func (keyBlob) GoString() string { return redacted }

func invalidCredential() *gwerr.Error {
	return gwerr.New(gwerr.KindAuth, 0, "invalid_credential", "the service account key is not a valid service_account JSON key")
}

// parseKey strictly parses a service-account JSON key. It uses
// google.JWTConfigFromJSON, which rejects any type but service_account, and
// never CredentialsFromJSON, whose external_account and authorized_user shapes
// can read local files or call arbitrary URLs. tokenURL, when set, replaces the
// token endpoint (tests only). The error never echoes the value.
func parseKey(secret, tokenURL string) (keyBlob, error) {
	var f struct {
		Type        string `json:"type"`
		ClientEmail string `json:"client_email"`
		PrivateKey  string `json:"private_key"`
		TokenURI    string `json:"token_uri"`
	}
	if err := json.Unmarshal([]byte(secret), &f); err != nil {
		return keyBlob{}, invalidCredential()
	}
	if f.Type != "service_account" || f.ClientEmail == "" || f.PrivateKey == "" {
		return keyBlob{}, invalidCredential()
	}
	if tokenURL == "" && f.TokenURI != "" && f.TokenURI != googleTokenURI {
		return keyBlob{}, invalidCredential()
	}
	cfg, err := google.JWTConfigFromJSON([]byte(secret), cloudPlatformScope)
	if err != nil {
		return keyBlob{}, invalidCredential()
	}
	// Parse the key now, so a corrupt key is rejected at once as an invalid
	// credential and not later as an opaque token failure.
	block, _ := pem.Decode(cfg.PrivateKey)
	if block == nil {
		return keyBlob{}, invalidCredential()
	}
	if _, err := x509.ParsePKCS8PrivateKey(block.Bytes); err != nil {
		if _, err := x509.ParsePKCS1PrivateKey(block.Bytes); err != nil {
			return keyBlob{}, invalidCredential()
		}
	}
	cfg.TokenURL = googleTokenURI
	if tokenURL != "" {
		cfg.TokenURL = tokenURL
	}
	return keyBlob{cfg: cfg}, nil
}

// cachedSource caches one token and replaces it window before expiry, by an
// injectable clock. Concurrent callers share one refresh.
type cachedSource struct {
	fetch  func(ctx context.Context) (*oauth2.Token, error)
	now    func() time.Time
	window time.Duration

	mu  sync.Mutex
	tok *oauth2.Token
}

// token returns the cached token while it is valid for window more, else
// fetches a new one. The fetch runs on a context detached from ctx so one
// caller giving up does not fail the others; ctx still bounds the wait.
func (c *cachedSource) token(ctx context.Context) (*oauth2.Token, error) {
	type result struct {
		tok *oauth2.Token
		err error
	}
	ch := make(chan result, 1)
	go func() { //nolint:gosec // G118: the fetch is deliberately detached from one caller's ctx, see above
		c.mu.Lock()
		defer c.mu.Unlock()
		if t := c.tok; t != nil && t.AccessToken != "" && (t.Expiry.IsZero() || c.now().Add(c.window).Before(t.Expiry)) {
			ch <- result{t, nil}
			return
		}
		fctx, cancel := context.WithTimeout(context.Background(), tokenCallTimeout)
		defer cancel()
		t, err := c.fetch(fctx)
		if err == nil && (t == nil || t.AccessToken == "") {
			err = errors.New("empty access token")
		}
		if err != nil {
			ch <- result{nil, err}
			return
		}
		c.tok = t
		ch <- result{t, nil}
	}()
	select {
	case r := <-ch:
		return r.tok, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *cachedSource) invalidate() {
	c.mu.Lock()
	c.tok = nil
	c.mu.Unlock()
}

// adcLoader finds Application Default Credentials.
type adcLoader func(ctx context.Context, scopes ...string) (*google.Credentials, error)

type keyEntry struct {
	hash  [sha256.Size]byte
	blob  keyBlob
	cache *cachedSource
}

// tokenResolver yields access tokens for one provider instance.
type tokenResolver struct {
	mode     string
	s        settings
	client   *http.Client
	tokenURL string // JWT token endpoint override (tests)
	iamBase  string
	infoURL  string
	now      func() time.Time
	loadADC  adcLoader

	mu     sync.Mutex
	keys   map[string]*keyEntry
	adc    *google.Credentials
	adcSrc *cachedSource
	imp    *cachedSource
}

func (r *tokenResolver) needsSecret() bool { return r.mode == modeKey }

// oauthContext carries the adapter's HTTP client to the oauth2 library, so
// token calls use the same tuned or fake transport.
func (r *tokenResolver) oauthContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, oauth2.HTTPClient, r.client)
}

// token returns an access token for one attempt. cred is used only by the
// service_account_key mode.
func (r *tokenResolver) token(ctx context.Context, cred provider.Credential) (*oauth2.Token, error) {
	var (
		src *cachedSource
		err error
	)
	switch r.mode {
	case modeKey:
		var e *keyEntry
		if e, err = r.keyEntry(cred); err == nil {
			src = e.cache
		}
	case modeADC:
		src, err = r.adcSource(ctx)
	case modeImpersonation:
		src, err = r.impSource(ctx)
	}
	if err != nil {
		return nil, classifyTokenError(ctx, err)
	}
	tok, err := src.token(ctx)
	if err != nil {
		return nil, classifyTokenError(ctx, err)
	}
	return tok, nil
}

// keyEntry returns the cached token source for cred, replacing it when the
// blob under the same credential id changed.
func (r *tokenResolver) keyEntry(cred provider.Credential) (*keyEntry, error) {
	secret := cred.Secret.Reveal()
	h := sha256.Sum256([]byte(secret))
	r.mu.Lock()
	defer r.mu.Unlock()
	if e := r.keys[cred.ID]; e != nil && e.hash == h {
		return e, nil
	}
	blob, err := parseKey(secret, r.tokenURL)
	if err != nil {
		return nil, err
	}
	e := &keyEntry{hash: h, blob: blob}
	e.cache = &cachedSource{now: r.now, window: refreshWindow, fetch: func(ctx context.Context) (*oauth2.Token, error) {
		// A fresh source per refresh, so only cachedSource decides when to refresh.
		return blob.cfg.TokenSource(r.oauthContext(ctx)).Token()
	}}
	if r.keys == nil {
		r.keys = map[string]*keyEntry{}
	}
	r.keys[cred.ID] = e
	return e, nil
}

// adcSource loads ADC on first use (and again after a failure), so Init stays
// offline and a misconfigured host is reported on first use.
func (r *tokenResolver) adcSource(ctx context.Context) (*cachedSource, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.adcSrc != nil {
		return r.adcSrc, nil
	}
	// ADC comes from the host's environment and may use the metadata server,
	// which the guarded client refuses, so it keeps the library's own client.
	lctx, cancel := context.WithTimeout(context.Background(), tokenCallTimeout)
	defer cancel()
	creds, err := r.loadADC(lctx, cloudPlatformScope)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		return nil, errNoDefaultCredentials{err}
	}
	r.adc = creds
	ts := creds.TokenSource
	r.adcSrc = &cachedSource{now: r.now, window: refreshWindow, fetch: func(context.Context) (*oauth2.Token, error) { return ts.Token() }}
	return r.adcSrc, nil
}

func (r *tokenResolver) impSource(ctx context.Context) (*cachedSource, error) {
	src, err := r.adcSource(ctx)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.imp == nil {
		iam := &iamSource{client: r.client, base: r.iamBase, target: r.s.TargetAccount, now: r.now,
			source: func(c context.Context) (*oauth2.Token, error) { return src.token(c) }}
		r.imp = &cachedSource{now: r.now, window: refreshWindow, fetch: iam.token}
	}
	return r.imp, nil
}

// adcCredentials returns the loaded ADC credentials, or nil when not loaded.
func (r *tokenResolver) adcCredentials() *google.Credentials {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.adc
}

// invalidate drops the cached token for cred so the next attempt refreshes. It
// is called after the Vertex API rejected a token. ADC credentials are
// reloaded, because their library token source has its own cache.
func (r *tokenResolver) invalidate(cred provider.Credential) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch r.mode {
	case modeKey:
		if e := r.keys[cred.ID]; e != nil {
			e.cache.invalidate()
		}
	case modeADC, modeImpersonation:
		r.adc, r.adcSrc, r.imp = nil, nil, nil
	}
}

// errNoDefaultCredentials marks a failed ADC lookup.
type errNoDefaultCredentials struct{ err error }

func (e errNoDefaultCredentials) Error() string { return "no default credentials" }
func (e errNoDefaultCredentials) Unwrap() error { return e.err }

// classifyTokenError turns a failure to obtain a token into a *gwerr.Error with
// a fixed message. The cause is kept only as the unlogged Err. A context error
// is returned unclassified, and a *gwerr.Error (a rejected key) is kept.
func classifyTokenError(ctx context.Context, err error) error {
	var ge *gwerr.Error
	if errors.As(err, &ge) {
		return ge
	}
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	var nd errNoDefaultCredentials
	if errors.As(err, &nd) {
		return wrapCode(gwerr.KindAuth, 0, "gcp_credentials_unavailable", "no Google Application Default Credentials were found on this host", err)
	}
	status := 0
	var re *oauth2.RetrieveError
	var ie *iamError
	switch {
	case errors.As(err, &ie):
		status = ie.Status
		if status == http.StatusForbidden || status == http.StatusNotFound {
			return wrapCode(gwerr.KindAuth, status, "gcp_impersonation_denied", "the identity may not impersonate the target service account", err)
		}
	case errors.As(err, &re) && re.Response != nil:
		status = re.Response.StatusCode
	}
	switch status {
	case http.StatusTooManyRequests:
		return wrapCode(gwerr.KindQuota, status, "gcp_token_throttled", "the Google token endpoint is throttling requests", err)
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden:
		return wrapCode(gwerr.KindAuth, status, "gcp_credentials_rejected", "Google rejected the credentials", err)
	}
	var ne net.Error
	// The jwt token source wraps a failed POST with %v, so a transport error
	// loses its type: its message prefix is the only signal left.
	transport := status == 0 && strings.HasPrefix(err.Error(), "oauth2: cannot fetch token")
	if status >= 500 || transport || errors.As(err, &ne) || errors.Is(err, context.DeadlineExceeded) {
		return wrapCode(gwerr.KindRetryable, status, "gcp_token_unreachable", "the Google token endpoint could not be reached", err)
	}
	return wrapCode(gwerr.KindUpstream, status, "gcp_token_failed", "could not obtain a Google access token", err)
}

func wrapCode(kind gwerr.Kind, status int, code, msg string, cause error) *gwerr.Error {
	e := gwerr.New(kind, status, code, msg)
	e.Err = cause
	return e
}
