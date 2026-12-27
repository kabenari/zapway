package bedrock

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

func userReq(model string) *canonical.ChatRequest {
	return &canonical.ChatRequest{Model: model, Messages: []canonical.Message{{Role: canonical.RoleUser, Content: canonical.TextContent("hi")}}}
}

func kindOf(t *testing.T, err error) gwerr.Kind {
	t.Helper()
	var ge *gwerr.Error
	if !errors.As(err, &ge) {
		t.Fatalf("want *gwerr.Error, got %T %v", err, err)
	}
	return ge.Kind
}

func codeOf(err error) string {
	var ge *gwerr.Error
	if errors.As(err, &ge) {
		return ge.Code
	}
	return ""
}

func TestManifestParses(t *testing.T) {
	m := New().Manifest()
	if m.ID != "bedrock" {
		t.Fatalf("id = %q", m.ID)
	}
	var ids []string
	for _, am := range m.AuthModes {
		ids = append(ids, am.ID)
	}
	if strings.Join(ids, ",") != "access_key,iam_role,assume_role" {
		t.Fatalf("modes = %v (access_key must be first)", ids)
	}
	ak, _ := m.Mode("access_key")
	secret := map[string]bool{}
	for _, f := range ak.Fields {
		secret[f.Name] = f.Secret
	}
	for name, want := range map[string]bool{"region": false, "access_key_id": true, "secret_access_key": true, "session_token": true} {
		if got, ok := secret[name]; !ok || got != want {
			t.Errorf("field %s: secret=%v present=%v, want secret=%v", name, got, ok, want)
		}
	}
	for _, id := range []string{"iam_role", "assume_role"} {
		am, _ := m.Mode(id)
		for _, f := range am.Fields {
			if f.Secret {
				t.Errorf("mode %s: field %s must not be secret", id, f.Name)
			}
		}
	}
}

func TestInitSettings(t *testing.T) {
	tests := []struct {
		name, mode, settings, base string
	}{
		{"missing region", "iam_role", `{}`, ""},
		{"malformed region", "iam_role", `{"region":"useast1"}`, ""},
		{"unknown setting", "iam_role", `{"region":"us-east-1","bogus":"x"}`, ""},
		{"secret field in settings", "access_key", `{"region":"us-east-1","secret_access_key":"x"}`, ""},
		{"role_arn on iam_role", "iam_role", `{"region":"us-east-1","role_arn":"arn:aws:iam::123456789012:role/x"}`, ""},
		{"assume_role without role_arn", "assume_role", `{"region":"us-east-1"}`, ""},
		{"bad role_arn", "assume_role", `{"region":"us-east-1","role_arn":"not-an-arn"}`, ""},
		{"bad session_name", "assume_role", `{"region":"us-east-1","role_arn":"arn:aws:iam::123456789012:role/x","session_name":"a b"}`, ""},
		{"non-string setting", "iam_role", `{"region":5}`, ""},
		{"settings not an object", "iam_role", `[]`, ""},
		{"http remote base_url", "iam_role", testSettings, "http://example.com"},
		{"ftp base_url", "iam_role", testSettings, "ftp://example.com"},
		{"base_url with query", "iam_role", testSettings, "https://example.com/?x=1"},
		{"unknown auth mode", "bearer", testSettings, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := New().Init(provider.Config{AuthMode: tc.mode, Settings: json.RawMessage(tc.settings), BaseURL: tc.base}, provider.StaticPool())
			if !errors.Is(err, provider.ErrInvalidConfig) {
				t.Fatalf("err = %v, want ErrInvalidConfig", err)
			}
		})
	}
	good := []struct{ name, mode, settings, base string }{
		{"commercial", "iam_role", `{"region":"eu-west-2"}`, ""},
		{"gov", "iam_role", `{"region":"us-gov-west-1"}`, ""},
		{"china", "iam_role", `{"region":"cn-north-1"}`, ""},
		{"loopback http", "iam_role", testSettings, "http://127.0.0.1:9"},
		{"vpc endpoint", "iam_role", testSettings, "https://vpce-1.bedrock-runtime.us-east-1.vpce.amazonaws.com"},
		{"assume_role", "assume_role", assumeSetting, ""},
		{"empty mode is the first manifest mode (access_key)", "", testSettings, ""},
	}
	for _, tc := range good {
		t.Run("ok/"+tc.name, func(t *testing.T) {
			if err := New().Init(provider.Config{AuthMode: tc.mode, Settings: json.RawMessage(tc.settings), BaseURL: tc.base}, provider.StaticPool()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestInitMakesNoNetworkCall(t *testing.T) {
	hermeticEnv(t)
	setChainKeys(t)
	sts := newFakeSTS(t)
	rt := newFakeRuntime(t, 200, nil, []byte(converseOKBody))
	for _, mode := range []string{modeAccessKey, modeIAMRole, modeAssumeRole} {
		settings := testSettings
		if mode == modeAssumeRole {
			settings = assumeSetting
		}
		initAdapter(t, mode, settings, rt.URL, keyPool(accessKeyBlob(false)), WithSTSEndpoint(sts.URL))
	}
	if n := len(sts.all()); n != 0 {
		t.Errorf("sts saw %d requests after Init", n)
	}
	if n := len(rt.all()); n != 0 {
		t.Errorf("runtime saw %d requests after Init", n)
	}
}

func TestAccessKeyBlobParsing(t *testing.T) {
	tests := []struct {
		name, blob string
		ok         bool
	}{
		{"id and secret", `{"access_key_id":"A","secret_access_key":"S"}`, true},
		{"with token", `{"access_key_id":"A","secret_access_key":"S","session_token":"T"}`, true},
		{"unknown key", `{"access_key_id":"A","secret_access_key":"S","extra":"x"}`, false},
		{"missing id", `{"secret_access_key":"S-TOPSECRET"}`, false},
		{"missing secret", `{"access_key_id":"A-TOPSECRET"}`, false},
		{"empty id", `{"access_key_id":"","secret_access_key":"S-TOPSECRET"}`, false},
		{"not json", `AKIA-TOPSECRET:S`, false},
		{"array", `["A","S"]`, false},
		{"trailing data", `{"access_key_id":"A","secret_access_key":"S"} {}`, false},
		{"empty", ``, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b, err := parseCredBlob(tc.blob)
			if tc.ok {
				if err != nil {
					t.Fatal(err)
				}
				if b.AccessKeyID == "" || b.SecretAccessKey == "" {
					t.Fatalf("blob not populated")
				}
				return
			}
			if err == nil {
				t.Fatal("want error")
			}
			if kindOf(t, err) != gwerr.KindAuth || codeOf(err) != "invalid_credential" {
				t.Errorf("err = %v", err)
			}
			if strings.Contains(err.Error(), "TOPSECRET") {
				t.Errorf("error echoes the credential: %v", err)
			}
		})
	}
	// Redaction in every formatter.
	b, _ := parseCredBlob(`{"access_key_id":"A-LEAK","secret_access_key":"S-LEAK","session_token":"T-LEAK"}`)
	if s := fmt.Sprintf("%v %+v %#v %s", b, b, b, b); strings.Contains(s, "LEAK") {
		t.Errorf("credBlob formatted a secret: %s", s)
	}
}

var (
	authRe   = regexp.MustCompile(`^AWS4-HMAC-SHA256 Credential=([^/]+)/(\d{8})/([a-z0-9-]+)/bedrock/aws4_request, SignedHeaders=[a-z0-9;-]+, Signature=[0-9a-f]{64}$`)
	amzDateR = regexp.MustCompile(`^\d{8}T\d{6}Z$`)
)

func TestSigV4HeadersPresent(t *testing.T) {
	for _, withToken := range []bool{false, true} {
		t.Run(fmt.Sprintf("token=%v", withToken), func(t *testing.T) {
			rt := newFakeRuntime(t, 200, nil, []byte(converseOKBody))
			a := initAdapter(t, modeAccessKey, testSettings, rt.URL, keyPool(accessKeyBlob(withToken)),
				WithClock(func() time.Time { return time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC) }))
			if _, err := a.Chat(context.Background(), userReq("anthropic.claude-test-v1:0")); err != nil {
				t.Fatal(err)
			}
			calls := rt.all()
			if len(calls) != 1 {
				t.Fatalf("calls = %d", len(calls))
			}
			h := calls[0].Header
			m := authRe.FindStringSubmatch(h.Get("Authorization"))
			if m == nil {
				t.Fatalf("Authorization = %q", h.Get("Authorization"))
			}
			if m[1] != testKeyID || m[2] != "20261201" || m[3] != "us-east-1" {
				t.Errorf("credential scope = %v", m[1:4])
			}
			if !amzDateR.MatchString(h.Get("X-Amz-Date")) {
				t.Errorf("X-Amz-Date = %q", h.Get("X-Amz-Date"))
			}
			got := h.Get("X-Amz-Security-Token")
			if withToken && got != testToken {
				t.Errorf("X-Amz-Security-Token = %q", got)
			}
			if !withToken && got != "" {
				t.Errorf("unexpected X-Amz-Security-Token %q", got)
			}
			if strings.Contains(h.Get("Authorization"), testSecretKey) {
				t.Error("secret key leaked into Authorization")
			}
		})
	}
}

func TestSigV4ModelIDEscaping(t *testing.T) {
	models := map[string]string{
		"anthropic.claude-3-5-sonnet-20241022-v2:0":                                    "/model/anthropic.claude-3-5-sonnet-20241022-v2%3A0/converse",
		"us.anthropic.claude-3-5-haiku-20241022-v1:0":                                  "/model/us.anthropic.claude-3-5-haiku-20241022-v1%3A0/converse",
		"arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.x-v1:0": "/model/arn%3Aaws%3Abedrock%3Aus-east-1%3A123456789012%3Ainference-profile%2Fus.anthropic.x-v1%3A0/converse",
	}
	for model, wantRaw := range models {
		t.Run(model, func(t *testing.T) {
			rt := newFakeRuntime(t, 200, nil, []byte(converseOKBody))
			a := initAdapter(t, modeAccessKey, testSettings, rt.URL, keyPool(accessKeyBlob(false)))
			if _, err := a.Chat(context.Background(), userReq(model)); err != nil {
				t.Fatal(err)
			}
			c := rt.all()[0]
			if c.RawPath != wantRaw {
				t.Errorf("sent raw path %q, want %q", c.RawPath, wantRaw)
			}
			if c.Path != "/model/"+model+"/converse" {
				t.Errorf("decoded path %q", c.Path)
			}
			if !authRe.MatchString(c.Header.Get("Authorization")) {
				t.Errorf("not signed: %q", c.Header.Get("Authorization"))
			}
		})
	}
}

func TestSignatureCoversSentPath(t *testing.T) {
	// The same id signed twice at the same instant gives the same signature, and
	// a different id a different one: the signature covers the path that is sent.
	fixed := WithClock(func() time.Time { return time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC) })
	rt := newFakeRuntime(t, 200, nil, []byte(converseOKBody))
	a := initAdapter(t, modeAccessKey, testSettings, rt.URL, keyPool(accessKeyBlob(false)), fixed)
	for _, model := range []string{"a.b:0", "a.b:0", "a.b:1"} {
		if _, err := a.Chat(context.Background(), userReq(model)); err != nil {
			t.Fatal(err)
		}
	}
	c := rt.all()
	sig := func(i int) string { return c[i].Header.Get("Authorization") }
	if sig(0) != sig(1) {
		t.Error("signature not deterministic")
	}
	if sig(0) == sig(2) {
		t.Error("signature does not cover the path")
	}
}

func TestTestConnection(t *testing.T) {
	t.Run("access_key", func(t *testing.T) {
		hermeticEnv(t)
		sts := newFakeSTS(t)
		pool := newRecordingPool(accessKeyBlob(true))
		a := initAdapter(t, modeAccessKey, testSettings, "", pool, WithSTSEndpoint(sts.URL))
		res, err := a.TestConnection(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("ConnectionResult: identity=%s details=%v", res.Identity, res.Details)
		if res.Identity != callerARN {
			t.Errorf("Identity = %q, want %q", res.Identity, callerARN)
		}
		d := res.Details
		wantMask := testKeyID[:4] + "…" + testKeyID[len(testKeyID)-4:]
		for k, want := range map[string]string{"account": testAccount, "user_id": "AIDASYNTHETIC0001", "region": testRegion, "auth_mode": "access_key", "access_key_id": wantMask} {
			if d[k] != want {
				t.Errorf("Details[%s] = %q, want %q", k, d[k], want)
			}
		}
		if _, ok := d["credential_source"]; !ok {
			t.Error("Details missing credential_source")
		}
		if _, ok := d["role_arn"]; ok {
			t.Error("access_key must not report role_arn")
		}
		dump := fmt.Sprint(res)
		for _, s := range []string{testSecretKey, testToken, testKeyID} {
			if strings.Contains(dump, s) {
				t.Errorf("result contains %q", s)
			}
		}
		if rs := pool.all(); len(rs) != 1 || rs[0].Err != nil {
			t.Errorf("pool reports = %+v", rs)
		}
		if c, _ := sts.last("GetCallerIdentity"); c.KeyID != testKeyID {
			t.Errorf("signed with %q", c.KeyID)
		}
	})
	t.Run("iam_role", func(t *testing.T) {
		hermeticEnv(t)
		setChainKeys(t)
		sts := newFakeSTS(t)
		a := initAdapter(t, modeIAMRole, testSettings, "", nil, WithSTSEndpoint(sts.URL))
		res, err := a.TestConnection(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("ConnectionResult: identity=%s details=%v", res.Identity, res.Details)
		if res.Identity != callerARN {
			t.Errorf("Identity = %q, want %q", res.Identity, callerARN)
		}
		if res.Details["auth_mode"] != "iam_role" || res.Details["credential_source"] == "" {
			t.Errorf("Details = %v", res.Details)
		}
		if _, ok := res.Details["access_key_id"]; ok {
			t.Error("iam_role must not report access_key_id")
		}
		if strings.Contains(fmt.Sprint(res), testSecretKey) {
			t.Error("secret in result")
		}
	})
	t.Run("assume_role", func(t *testing.T) {
		hermeticEnv(t)
		setChainKeys(t)
		sts := newFakeSTS(t)
		a := initAdapter(t, modeAssumeRole, assumeSetting, "", nil, WithSTSEndpoint(sts.URL))
		res, err := a.TestConnection(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("ConnectionResult: identity=%s details=%v", res.Identity, res.Details)
		if res.Identity != assumedARN {
			t.Errorf("Identity = %q, want %q", res.Identity, assumedARN)
		}
		if res.Details["role_arn"] != testRoleARN || res.Details["auth_mode"] != "assume_role" {
			t.Errorf("Details = %v", res.Details)
		}
		ar, ok := sts.last("AssumeRole")
		if !ok {
			t.Fatal("no AssumeRole call")
		}
		for k, want := range map[string]string{"RoleArn": testRoleARN, "ExternalId": "ext-synthetic-1", "RoleSessionName": "zapway"} {
			if ar.Form.Get(k) != want {
				t.Errorf("AssumeRole %s = %q, want %q", k, ar.Form.Get(k), want)
			}
		}
		if ar.KeyID != testKeyID {
			t.Errorf("AssumeRole signed with %q, want source key", ar.KeyID)
		}
		gci, ok := sts.last("GetCallerIdentity")
		if !ok {
			t.Fatal("no GetCallerIdentity call")
		}
		if gci.KeyID != tempKeyID || gci.Token != tempToken {
			t.Errorf("GetCallerIdentity signed with key %q token %q; want the temporary credentials", gci.KeyID, gci.Token)
		}
		if s := fmt.Sprint(res); strings.Contains(s, tempSecretKey) || strings.Contains(s, tempToken) {
			t.Error("temporary secret in result")
		}
	})
}

func TestTestConnectionErrors(t *testing.T) {
	t.Run("no chain credentials", func(t *testing.T) {
		hermeticEnv(t)
		sts := newFakeSTS(t)
		a := initAdapter(t, modeIAMRole, testSettings, "", nil, WithSTSEndpoint(sts.URL))
		_, err := a.TestConnection(context.Background())
		if err == nil || kindOf(t, err) != gwerr.KindAuth || codeOf(err) != "aws_credentials_unavailable" {
			t.Fatalf("err = %v", err)
		}
	})
	stsFail := []struct {
		name   string
		status int
		code   string
		kind   gwerr.Kind
	}{
		{"sts 403", 403, "AccessDenied", gwerr.KindAuth},
		{"sts 400 ExpiredToken", 400, "ExpiredToken", gwerr.KindAuth},
		{"sts 400 throttling", 400, "Throttling", gwerr.KindQuota},
		{"sts 500", 500, "InternalFailure", gwerr.KindRetryable},
		{"sts 503", 503, "ServiceUnavailable", gwerr.KindRetryable},
	}
	for _, tc := range stsFail {
		t.Run(tc.name, func(t *testing.T) {
			hermeticEnv(t)
			setChainKeys(t)
			sts := newFakeSTS(t)
			sts.setFail(tc.status, tc.code)
			a := initAdapter(t, modeIAMRole, testSettings, "", nil, WithSTSEndpoint(sts.URL))
			_, err := a.TestConnection(context.Background())
			if err == nil || kindOf(t, err) != tc.kind {
				t.Fatalf("err = %v, want kind %v", err, tc.kind)
			}
			if strings.Contains(err.Error(), "synthetic failure") || strings.Contains(err.Error(), testSecretKey) {
				t.Errorf("error leaks upstream text: %v", err)
			}
		})
	}
	t.Run("assume role denied", func(t *testing.T) {
		hermeticEnv(t)
		setChainKeys(t)
		sts := newFakeSTS(t)
		sts.setFail(403, "AccessDenied")
		a := initAdapter(t, modeAssumeRole, assumeSetting, "", nil, WithSTSEndpoint(sts.URL))
		_, err := a.TestConnection(context.Background())
		if err == nil || kindOf(t, err) != gwerr.KindAuth || codeOf(err) != "aws_credentials_rejected" {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("network error", func(t *testing.T) {
		hermeticEnv(t)
		setChainKeys(t)
		sts := newFakeSTS(t)
		url := sts.URL
		sts.Close()
		a := initAdapter(t, modeIAMRole, testSettings, "", nil, WithSTSEndpoint(url))
		_, err := a.TestConnection(context.Background())
		if err == nil || kindOf(t, err) != gwerr.KindRetryable {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("cancelled ctx", func(t *testing.T) {
		hermeticEnv(t)
		setChainKeys(t)
		sts := newFakeSTS(t)
		a := initAdapter(t, modeIAMRole, testSettings, "", nil, WithSTSEndpoint(sts.URL))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := a.TestConnection(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		var ge *gwerr.Error
		if errors.As(err, &ge) {
			t.Errorf("ctx error must not be classified, got %v", ge)
		}
	})
	t.Run("bad access key blob", func(t *testing.T) {
		hermeticEnv(t)
		a := initAdapter(t, modeAccessKey, testSettings, "", keyPool(`{"access_key_id":"x"}`))
		_, err := a.TestConnection(context.Background())
		if err == nil || codeOf(err) != "invalid_credential" {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestAssumeRoleRefreshesBeforeExpiry(t *testing.T) {
	hermeticEnv(t)
	setChainKeys(t)
	sts := newFakeSTS(t)
	// Credentials that live 2 minutes sit inside the 5 minute expiry window, so
	// the cache must refresh on every use; no sleeping needed.
	sts.setLife(2 * time.Minute)
	a := initAdapter(t, modeAssumeRole, assumeSetting, "", nil, WithSTSEndpoint(sts.URL))
	if _, err := a.TestConnection(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := sts.count("AssumeRole")
	if _, err := a.TestConnection(context.Background()); err != nil {
		t.Fatal(err)
	}
	if second := sts.count("AssumeRole"); second <= first {
		t.Errorf("AssumeRole calls = %d then %d, want a refresh inside the expiry window", first, second)
	}
	// Long-lived credentials are cached.
	sts2 := newFakeSTS(t)
	b := initAdapter(t, modeAssumeRole, assumeSetting, "", nil, WithSTSEndpoint(sts2.URL))
	for range 3 {
		if _, err := b.TestConnection(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if n := sts2.count("AssumeRole"); n != 1 {
		t.Errorf("AssumeRole calls = %d, want 1 (cached)", n)
	}
}

func TestIAMRoleLoadsLazilyAndRetries(t *testing.T) {
	hermeticEnv(t)
	rt := newFakeRuntime(t, 200, nil, []byte(converseOKBody))
	a := initAdapter(t, modeIAMRole, testSettings, rt.URL, nil)
	_, err := a.Chat(context.Background(), userReq("m"))
	if err == nil || kindOf(t, err) != gwerr.KindAuth || codeOf(err) != "aws_credentials_unavailable" {
		t.Fatalf("first Chat err = %v", err)
	}
	if n := len(rt.all()); n != 0 {
		t.Fatalf("runtime was called without credentials (%d)", n)
	}
	setChainKeys(t)
	if _, err := a.Chat(context.Background(), userReq("m")); err != nil {
		t.Fatalf("second Chat: %v", err)
	}
	if n := len(rt.all()); n != 1 {
		t.Errorf("runtime calls = %d", n)
	}
}

func TestPoolReportAndCredentialRotation(t *testing.T) {
	rt := newFakeRuntime(t, 200, nil, []byte(converseOKBody))
	pool := newRecordingPool(accessKeyBlob(false))
	a := initAdapter(t, modeAccessKey, testSettings, rt.URL, pool)
	for range 2 {
		if _, err := a.Chat(context.Background(), userReq("m")); err != nil {
			t.Fatal(err)
		}
	}
	if rs := pool.all(); len(rs) != 2 || rs[0].Err != nil || rs[1].Err != nil || rs[0].ID != "cred-1" {
		t.Errorf("reports = %+v", rs)
	}
	rt.set(429, map[string]string{"x-amzn-errortype": "ThrottlingException"}, []byte(`{"message":"slow"}`))
	if _, err := a.Chat(context.Background(), userReq("m")); err == nil {
		t.Fatal("want error")
	}
	if rs := pool.all(); len(rs) != 3 || rs[2].Err == nil {
		t.Errorf("failure not reported: %+v", rs)
	}

	// No-secret modes never touch the pool.
	hermeticEnv(t)
	setChainKeys(t)
	rt2 := newFakeRuntime(t, 200, nil, []byte(converseOKBody))
	pool2 := newRecordingPool(accessKeyBlob(false))
	b := initAdapter(t, modeIAMRole, testSettings, rt2.URL, pool2)
	if _, err := b.Chat(context.Background(), userReq("m")); err != nil {
		t.Fatal(err)
	}
	if rs := pool2.all(); len(rs) != 0 {
		t.Errorf("iam_role reported to the pool: %+v", rs)
	}

	// A changed blob under the same credential id replaces the cached provider.
	sp := &switchPool{blob: accessKeyBlob(false)}
	rt3 := newFakeRuntime(t, 200, nil, []byte(converseOKBody))
	c := initAdapter(t, modeAccessKey, testSettings, rt3.URL, sp)
	if _, err := c.Chat(context.Background(), userReq("m")); err != nil {
		t.Fatal(err)
	}
	other, _ := json.Marshal(map[string]string{"access_key_id": "AKIDROTATED0000000002", "secret_access_key": "rotated-secret"})
	sp.set(string(other))
	if _, err := c.Chat(context.Background(), userReq("m")); err != nil {
		t.Fatal(err)
	}
	calls := rt3.all()
	if len(calls) != 2 {
		t.Fatalf("calls = %d", len(calls))
	}
	if m := authRe.FindStringSubmatch(calls[0].Header.Get("Authorization")); m == nil || m[1] != testKeyID {
		t.Errorf("first call key = %v", m)
	}
	if m := authRe.FindStringSubmatch(calls[1].Header.Get("Authorization")); m == nil || m[1] != "AKIDROTATED0000000002" {
		t.Errorf("rotation not picked up: %v", m)
	}
}

// A custom base URL has no known control plane, so nothing is sent to it.
func TestListModelsNotSupportedOnCustomHost(t *testing.T) {
	a := initAdapter(t, modeIAMRole, testSettings, "https://runtime.example.com", nil)
	if _, err := a.ListModels(context.Background()); !errors.Is(err, provider.ErrNotSupported) {
		t.Errorf("err = %v", err)
	}
}

func TestListModelsReadsLifecycle(t *testing.T) {
	rt := newFakeRuntime(t, 200, nil, []byte(`{"modelSummaries":[
		{"modelId":"b.old-v1:0","modelName":"Old","modelLifecycle":{"status":"LEGACY","endOfLifeTime":"2027-03-01T00:00:00Z"}},
		{"modelId":"a.new-v1:0","modelLifecycle":{"status":"ACTIVE","endOfLifeTime":1798761600}}]}`))
	a := initAdapter(t, modeAccessKey, testSettings, rt.URL, keyPool(accessKeyBlob(false)))
	got, err := a.ListModels(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "a.new-v1:0" || got[0].Deprecated || got[0].ShutdownAt.Year() != 2027 ||
		!got[1].Deprecated || got[1].DisplayName != "Old" || got[1].ShutdownAt.Month() != 3 {
		t.Errorf("models = %+v", got)
	}
}

func TestMessagesNativeDetected(t *testing.T) {
	p := New()
	if _, ok := p.(provider.MessagesNative); !ok {
		t.Error("*Adapter must implement provider.MessagesNative")
	}
	if _, ok := p.(provider.ConnectionTester); !ok {
		t.Error("*Adapter must implement provider.ConnectionTester")
	}
	if !New().Manifest().Supports("messages") {
		t.Error("manifest must declare the messages capability")
	}
}

func TestRedirectsNotFollowed(t *testing.T) {
	other := newFakeRuntime(t, 200, nil, []byte(converseOKBody))
	rt := newFakeRuntime(t, 307, map[string]string{"Location": other.URL + "/x"}, nil)
	a := initAdapter(t, modeAccessKey, testSettings, rt.URL, keyPool(accessKeyBlob(false)))
	if _, err := a.Chat(context.Background(), userReq("m")); err == nil {
		t.Fatal("want error on redirect")
	}
	if n := len(other.all()); n != 0 {
		t.Errorf("signed request followed a redirect (%d calls)", n)
	}
}

// capHandler is a slog handler recording every rendered record.
type capHandler struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func newCapLogger() (*slog.Logger, *capHandler) {
	h := &capHandler{mu: &sync.Mutex{}, buf: &bytes.Buffer{}}
	return slog.New(h), h
}
func (h *capHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *capHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	fmt.Fprintf(h.buf, "%s %s", r.Level, r.Message)
	r.Attrs(func(a slog.Attr) bool { fmt.Fprintf(h.buf, " %s=%v", a.Key, a.Value.Resolve()); return true })
	h.buf.WriteByte('\n')
	return nil
}
func (h *capHandler) WithAttrs(as []slog.Attr) slog.Handler {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, a := range as {
		fmt.Fprintf(h.buf, "attr %s=%v\n", a.Key, a.Value)
	}
	return h
}
func (h *capHandler) WithGroup(string) slog.Handler { return h }
func (h *capHandler) String() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.buf.String()
}

func TestNoSecretInLogs(t *testing.T) {
	hermeticEnv(t)
	sts := newFakeSTS(t)
	logger, capt := newCapLogger()
	sentinels := []string{testSecretKey, testToken, tempSecretKey, tempToken, "PROMPT-SENTINEL-TEXT"}

	run := func(mode, settings string, pool provider.CredentialPool, status int, hdr map[string]string, body []byte) {
		rt := newFakeRuntime(t, status, hdr, body)
		a := New(WithSTSEndpoint(sts.URL)).(*Adapter)
		if pool == nil {
			pool = provider.StaticPool()
		}
		cfg := provider.Config{AuthMode: mode, Settings: json.RawMessage(settings), BaseURL: rt.URL, Logger: logger, Slug: "bedrock-test"}
		if err := a.Init(cfg, pool); err != nil {
			t.Fatal(err)
		}
		req := userReq("anthropic.claude-x-v1:0")
		req.Messages[0].Content = canonical.TextContent("PROMPT-SENTINEL-TEXT")
		var errs []error
		_, err := a.Chat(context.Background(), req)
		errs = append(errs, err)
		if st, err := a.ChatStream(context.Background(), req); err == nil {
			_ = st.Close()
		} else {
			errs = append(errs, err)
		}
		_, err = a.TestConnection(context.Background())
		errs = append(errs, err)
		_, err = a.Messages(context.Background(), &provider.NativeRequest{Model: "anthropic.claude-x-v1:0", Body: []byte(`{"max_tokens":1,"messages":[{"role":"user","content":"PROMPT-SENTINEL-TEXT"}]}`)})
		errs = append(errs, err)
		for _, e := range errs {
			if e == nil {
				continue
			}
			for _, s := range sentinels {
				if strings.Contains(e.Error(), s) || strings.Contains(fmt.Sprintf("%+v", e), s) {
					t.Errorf("error leaks %q: %v", s, e)
				}
			}
		}
	}
	failBody := []byte(`{"message":"PROMPT-SENTINEL-TEXT echoed"}`)
	for _, st := range []struct {
		status int
		hdr    map[string]string
		body   []byte
	}{
		{200, nil, []byte(converseOKBody)},
		{403, map[string]string{"x-amzn-errortype": "AccessDeniedException"}, failBody},
		{500, nil, []byte("<html>PROMPT-SENTINEL-TEXT</html>")},
	} {
		run(modeAccessKey, testSettings, keyPool(accessKeyBlob(true)), st.status, st.hdr, st.body)
		hermeticEnv(t)
		setChainKeys(t)
		run(modeIAMRole, testSettings, nil, st.status, st.hdr, st.body)
		run(modeAssumeRole, assumeSetting, nil, st.status, st.hdr, st.body)
		hermeticEnv(t)
	}
	// A malformed blob must not be echoed either.
	run(modeAccessKey, testSettings, keyPool(`{"access_key_id":"`+testKeyID+`","secret_access_key":"`+testSecretKey+`","bogus":1}`), 200, nil, []byte(converseOKBody))
	// Logging the parsed blob directly is redacted.
	b, _ := parseCredBlob(accessKeyBlob(true))
	logger.Info("blob", "b", b)
	out := capt.String()
	for _, s := range sentinels {
		if strings.Contains(out, s) {
			t.Errorf("log output contains %q", s)
		}
	}
	if strings.Contains(out, testKeyID) {
		t.Errorf("log output contains the access key id")
	}
}
