package vertex

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

func testConnection(t *testing.T, a *Adapter) (provider.ConnectionResult, error) {
	t.Helper()
	ct, ok := provider.Provider(a).(provider.ConnectionTester)
	if !ok {
		t.Fatal("adapter does not implement provider.ConnectionTester")
	}
	return ct.TestConnection(t.Context())
}

func TestTestConnection(t *testing.T) {
	t.Run("service_account_key", func(t *testing.T) {
		r := newRig(t, modeKey, testSettings, nil)
		res, err := testConnection(t, r.a)
		if err != nil {
			t.Fatalf("TestConnection: %v", err)
		}
		t.Logf("result: identity=%s details=%v", res.Identity, res.Details)
		if res.Identity != keyEmail {
			t.Errorf("Identity = %q, want %q", res.Identity, keyEmail)
		}
		wantMask := keyID[:4] + "…" + keyID[len(keyID)-4:]
		for k, want := range map[string]string{
			"project_id": testProject, "region": testRegion, "auth_mode": modeKey,
			"credential_source": "service_account_key", "private_key_id": wantMask,
		} {
			if got := res.Details[k]; got != want {
				t.Errorf("Details[%s] = %q, want %q", k, got, want)
			}
		}
		if res.Details["token_expiry"] == "" {
			t.Error("token_expiry missing")
		}
		for _, secret := range []string{"PRIVATE KEY", fakeAccessTok, keyID} {
			if strings.Contains(res.Identity, secret) {
				t.Errorf("Identity leaks %q", secret)
			}
			for k, v := range res.Details {
				if strings.Contains(v, secret) {
					t.Errorf("Details[%s] leaks %q", k, secret)
				}
			}
		}
		if picks, reports := r.pool.counts(); picks != 1 || reports != 1 {
			t.Errorf("picks=%d reports=%d, want 1/1", picks, reports)
		}
	})

	t.Run("adc", func(t *testing.T) {
		r := newRig(t, modeADC, testSettings, nil)
		res, err := testConnection(t, r.a)
		if err != nil {
			t.Fatalf("TestConnection: %v", err)
		}
		t.Logf("result: identity=%s details=%v", res.Identity, res.Details)
		if res.Identity != adcEmail {
			t.Errorf("Identity = %q, want %q", res.Identity, adcEmail)
		}
		if res.Details["credential_source"] != "adc_service_account" || res.Details["auth_mode"] != modeADC {
			t.Errorf("details = %v", res.Details)
		}
		if picks, _ := r.pool.counts(); picks != 0 {
			t.Errorf("adc called Pick %d times", picks)
		}
		for _, v := range res.Details {
			if strings.Contains(v, fakeADCToken) {
				t.Error("Details leak the access token")
			}
		}
	})

	t.Run("impersonation", func(t *testing.T) {
		r := newRig(t, modeImpersonation, impersonateSet, nil)
		res, err := testConnection(t, r.a)
		if err != nil {
			t.Fatalf("TestConnection: %v", err)
		}
		t.Logf("result: identity=%s details=%v", res.Identity, res.Details)
		if res.Identity != targetEmail {
			t.Errorf("Identity = %q, want %q", res.Identity, targetEmail)
		}
		for k, want := range map[string]string{
			"credential_source": "impersonation", "target_service_account": targetEmail, "source_identity": adcEmail,
		} {
			if got := res.Details[k]; got != want {
				t.Errorf("Details[%s] = %q, want %q", k, got, want)
			}
		}
		r.g.mu.Lock()
		defer r.g.mu.Unlock()
		if len(r.g.iam) != 1 {
			t.Fatalf("generateAccessToken calls = %d, want 1", len(r.g.iam))
		}
		c := r.g.iam[0]
		wantPath := "/v1/projects/-/serviceAccounts/" + url.PathEscape(targetEmail) + ":generateAccessToken"
		if c.Path != wantPath {
			t.Errorf("IAM path = %q, want %q", c.Path, wantPath)
		}
		if got := c.Header.Get("Authorization"); got != "Bearer "+fakeADCToken {
			t.Errorf("IAM Authorization = %q, want the source token", got)
		}
		body := string(c.Body)
		if !strings.Contains(body, cloudPlatformScope) || !strings.Contains(body, `"lifetime":"3600s"`) {
			t.Errorf("IAM body = %s", body)
		}
		for _, v := range res.Details {
			if strings.Contains(v, fakeImpersTok) || strings.Contains(v, fakeADCToken) {
				t.Error("Details leak a token")
			}
		}
	})
}

func TestTestConnectionIdentityFallbacks(t *testing.T) {
	t.Run("metadata_server", func(t *testing.T) {
		r := newRig(t, modeADC, testSettings, nil, adcLoaderOf(adcCreds("", fakeADCToken), nil))
		r.g.metadataEmail = metaEmail
		t.Setenv("GCE_METADATA_HOST", r.g.host())
		res, err := testConnection(t, r.a)
		if err != nil {
			t.Fatal(err)
		}
		if res.Identity != metaEmail || res.Details["credential_source"] != "adc_metadata_server" {
			t.Errorf("result = %+v", res)
		}
	})

	t.Run("tokeninfo_form_body", func(t *testing.T) {
		r := newRig(t, modeADC, testSettings, nil, adcLoaderOf(adcCreds(`{"type":"authorized_user"}`, fakeADCToken), nil))
		r.g.infoEmail = userEmail
		res, err := testConnection(t, r.a)
		if err != nil {
			t.Fatal(err)
		}
		if res.Identity != userEmail || res.Details["credential_source"] != "adc_authorized_user" {
			t.Errorf("result = %+v", res)
		}
		r.g.mu.Lock()
		defer r.g.mu.Unlock()
		if len(r.g.info) != 1 {
			t.Fatalf("tokeninfo calls = %d, want 1", len(r.g.info))
		}
		if strings.Contains(r.g.infoURLs[0], fakeADCToken) || r.g.info[0].Query != "" {
			t.Errorf("token reached the URL: %q", r.g.infoURLs[0])
		}
		form, _ := url.ParseQuery(string(r.g.info[0].Body))
		if form.Get("access_token") != fakeADCToken {
			t.Errorf("form body = %q", r.g.info[0].Body)
		}
	})

	t.Run("unknown", func(t *testing.T) {
		r := newRig(t, modeADC, testSettings, nil, adcLoaderOf(adcCreds(`{"type":"authorized_user"}`, fakeADCToken), nil))
		res, err := testConnection(t, r.a)
		if err != nil {
			t.Fatalf("a valid token must not fail: %v", err)
		}
		if res.Identity != "unknown" || res.Details["identity_resolution"] != "unavailable" {
			t.Errorf("result = %+v", res)
		}
	})

	t.Run("impersonated_adc_file", func(t *testing.T) {
		js := `{"type":"impersonated_service_account","service_account_impersonation_url":"https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/` + adcEmail + `:generateAccessToken"}`
		r := newRig(t, modeADC, testSettings, nil, adcLoaderOf(adcCreds(js, fakeADCToken), nil))
		res, err := testConnection(t, r.a)
		if err != nil {
			t.Fatal(err)
		}
		if res.Identity != adcEmail || res.Details["credential_source"] != "adc_other" {
			t.Errorf("result = %+v", res)
		}
	})
}

func TestTestConnectionErrors(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T) *rig
		kind  gwerr.Kind
		code  string
	}{
		{"no_default_credentials", func(t *testing.T) *rig {
			return newRig(t, modeADC, testSettings, nil, adcLoaderOf(nil, errors.New("not found")))
		}, gwerr.KindAuth, "gcp_credentials_unavailable"},
		{"token_400_invalid_grant", func(t *testing.T) *rig {
			r := newRig(t, modeKey, testSettings, nil)
			r.g.tokenStatus = 400
			return r
		}, gwerr.KindAuth, "gcp_credentials_rejected"},
		{"iam_403", func(t *testing.T) *rig {
			r := newRig(t, modeImpersonation, impersonateSet, nil)
			r.g.iamStatus = 403
			return r
		}, gwerr.KindAuth, "gcp_impersonation_denied"},
		{"iam_429", func(t *testing.T) *rig {
			r := newRig(t, modeImpersonation, impersonateSet, nil)
			r.g.iamStatus = 429
			return r
		}, gwerr.KindQuota, "gcp_token_throttled"},
		{"iam_503", func(t *testing.T) *rig {
			r := newRig(t, modeImpersonation, impersonateSet, nil)
			r.g.iamStatus = 503
			return r
		}, gwerr.KindRetryable, "gcp_token_unreachable"},
		{"token_500", func(t *testing.T) *rig {
			r := newRig(t, modeKey, testSettings, nil)
			r.g.tokenStatus = 500
			return r
		}, gwerr.KindRetryable, "gcp_token_unreachable"},
		{"token_network_error", func(t *testing.T) *rig {
			r := newRig(t, modeKey, testSettings, nil, WithTokenURL("http://127.0.0.1:1/token"))
			return r
		}, gwerr.KindRetryable, "gcp_token_unreachable"},
		{"invalid_key", func(t *testing.T) *rig {
			r := newRig(t, modeKey, testSettings, nil)
			r.pool.inner = keyPool(`{"type":"authorized_user"}`).inner
			return r
		}, gwerr.KindAuth, "invalid_credential"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.setup(t)
			_, err := testConnection(t, r.a)
			var ge *gwerr.Error
			if !errors.As(err, &ge) {
				t.Fatalf("err = %v, want *gwerr.Error", err)
			}
			if ge.Kind != tc.kind || ge.Code != tc.code {
				t.Errorf("kind=%q code=%q, want %q %q", ge.Kind, ge.Code, tc.kind, tc.code)
			}
			if strings.Contains(ge.Error(), "synthetic") || strings.Contains(ge.Error(), "127.0.0.1") {
				t.Errorf("error text leaks the cause: %q", ge.Error())
			}
		})
	}

	t.Run("cancelled_context", func(t *testing.T) {
		r := newRig(t, modeKey, testSettings, nil)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := provider.Provider(r.a).(provider.ConnectionTester).TestConnection(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		var ge *gwerr.Error
		if errors.As(err, &ge) {
			t.Errorf("a ctx error must stay unclassified, got %v", ge)
		}
	})
}
