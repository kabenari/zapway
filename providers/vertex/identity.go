package vertex

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"golang.org/x/oauth2/google"

	"github.com/zapway/zapway/pkg/provider"
)

const identityCallTimeout = 3 * time.Second

// metadataClient reaches the metadata server directly, without proxy or
// redirects.
var metadataClient = &http.Client{
	Transport:     &http.Transport{},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// impersonationURLEmail extracts the service account email from a
// service_account_impersonation_url.
var impersonationURLEmail = regexp.MustCompile(`/serviceAccounts/([^/:]+):generateAccessToken`)

// TestConnection obtains an access token in the configured auth mode and
// reports the Google identity it acts as. Getting the token forces the JWT
// exchange, the ADC load or the impersonation call, so a bad key, a missing
// role or an unreachable metadata server shows up here. It makes no Vertex
// call, because no model is known when a provider is saved, so the project and
// region are checked by pattern only. The result holds no secret: neither the
// key, nor the token, nor a full key id.
func (a *Adapter) TestConnection(ctx context.Context) (provider.ConnectionResult, error) {
	cred, err := a.pick(ctx)
	if err != nil {
		return provider.ConnectionResult{}, err
	}
	tok, err := a.res.token(ctx, cred)
	if err != nil {
		a.report(cred.ID, err)
		return provider.ConnectionResult{}, err
	}
	a.report(cred.ID, nil)

	d := map[string]string{
		"project_id":   a.settings.ProjectID,
		"region":       a.settings.Region,
		"auth_mode":    a.res.mode,
		"token_expiry": tok.Expiry.UTC().Format(time.RFC3339),
	}
	if tok.Expiry.IsZero() {
		delete(d, "token_expiry")
	}
	var identity string
	switch a.res.mode {
	case modeKey:
		email, keyID := a.res.keyInfo(cred)
		identity = email
		d["credential_source"] = "service_account_key"
		d["private_key_id"] = maskKeyID(keyID)
	case modeADC:
		email, source := a.adcIdentity(ctx)
		identity = email
		d["credential_source"] = source
		if identity == "" {
			identity = a.tokenInfoEmail(ctx, tok.AccessToken)
		}
	case modeImpersonation:
		identity = a.settings.TargetAccount
		d["credential_source"] = "impersonation"
		d["target_service_account"] = a.settings.TargetAccount
		if email, _ := a.adcIdentity(ctx); email != "" {
			d["source_identity"] = email
		}
	}
	if identity == "" {
		identity = "unknown"
		d["identity_resolution"] = "unavailable"
	}
	return provider.ConnectionResult{Identity: identity, Details: d}, nil
}

// adcIdentity returns the principal of the loaded ADC credentials, when it is
// known without a network call or from the metadata server, and the
// credential_source label.
func (a *Adapter) adcIdentity(ctx context.Context) (email, source string) {
	creds := a.res.adcCredentials()
	if creds == nil {
		return "", "adc_other"
	}
	email, source = adcInfo(creds)
	if source == "adc_metadata_server" {
		email = a.metadataEmail(ctx)
	}
	return email, source
}

// adcInfo reads the principal out of the ADC JSON, when it names one.
func adcInfo(creds *google.Credentials) (email, source string) {
	if creds.JSON == nil {
		return "", "adc_metadata_server"
	}
	var f struct {
		Type         string `json:"type"`
		ClientEmail  string `json:"client_email"`
		ImpersonateU string `json:"service_account_impersonation_url"`
	}
	if json.Unmarshal(creds.JSON, &f) != nil {
		return "", "adc_other"
	}
	switch f.Type {
	case "service_account":
		return f.ClientEmail, "adc_service_account"
	case "authorized_user":
		return "", "adc_authorized_user"
	}
	if m := impersonationURLEmail.FindStringSubmatch(f.ImpersonateU); m != nil {
		if e, err := url.PathUnescape(m[1]); err == nil {
			return e, "adc_other"
		}
	}
	return "", "adc_other"
}

// metadataEmail asks the GCE or GKE metadata server for the default service
// account. It returns "" on any failure.
func (a *Adapter) metadataEmail(ctx context.Context) string {
	host := os.Getenv("GCE_METADATA_HOST")
	if host == "" {
		host = "169.254.169.254"
	}
	ctx, cancel := context.WithTimeout(ctx, identityCallTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+host+"/computeMetadata/v1/instance/service-accounts/default/email", nil) //nolint:gosec // G704: host is the standard GCE_METADATA_HOST variable, set by the operator
	if err != nil {
		return ""
	}
	req.Header.Set("Metadata-Flavor", "Google")
	// Not a.client: the host's guard refuses the metadata address, and no
	// credential is sent with this request.
	resp, err := metadataClient.Do(req) //nolint:gosec // G704: see the request above
	if err != nil {
		return ""
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
	email := strings.TrimSpace(string(raw))
	if !strings.Contains(email, "@") {
		return ""
	}
	return email
}

// tokenInfoEmail resolves the email a token carries through tokeninfo. The
// token travels as a form body field, never in a URL, so it cannot reach proxy
// logs. It returns "" when the token carries no email.
func (a *Adapter) tokenInfoEmail(ctx context.Context, token string) string {
	ctx, cancel := context.WithTimeout(ctx, identityCallTimeout*2)
	defer cancel()
	form := url.Values{"access_token": {token}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.res.infoURL, strings.NewReader(form.Encode()))
	if err != nil {
		return ""
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "zapway")
	resp, err := a.client.Do(req)
	if err != nil {
		return ""
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var out struct {
		Email string `json:"email"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if json.Unmarshal(raw, &out) != nil {
		return ""
	}
	return out.Email
}

// keyInfo returns the client email and private key id of the parsed key for cred.
func (r *tokenResolver) keyInfo(cred provider.Credential) (email, keyID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e := r.keys[cred.ID]; e != nil {
		return e.blob.cfg.Email, e.blob.cfg.PrivateKeyID
	}
	return "", ""
}

// maskKeyID keeps the first and last four characters of a private key id.
func maskKeyID(id string) string {
	if len(id) <= 8 {
		return strings.Repeat("*", len(id))
	}
	return id[:4] + "…" + id[len(id)-4:]
}
