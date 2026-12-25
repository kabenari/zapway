package vertex

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2/google"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
)

const geminiOK = `{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1,"totalTokenCount":4}}`

func userReq(model string) *canonical.ChatRequest {
	return &canonical.ChatRequest{
		Model:    model,
		Messages: []canonical.Message{{Role: canonical.RoleUser, Content: canonical.TextContent("Say hi.")}},
	}
}

func TestBearerTokenSentAndCached(t *testing.T) {
	up := newUpstream(t, jsonReply(200, geminiOK))
	r := newRig(t, modeKey, testSettings, up)
	ctx := t.Context()
	for range 2 {
		if _, err := r.a.Chat(ctx, userReq("gemini-test")); err != nil {
			t.Fatalf("Chat: %v", err)
		}
	}
	if n, _, _, _ := r.g.counts(); n != 1 {
		t.Fatalf("token exchanges = %d, want 1 inside the window", n)
	}
	reqs := up.requests()
	if got := reqs[0].Header.Get("Authorization"); got != "Bearer "+fakeAccessTok+"-1" {
		t.Errorf("Authorization = %q", got)
	}
	if reqs[0].Header.Get("X-Goog-Api-Key") != "" {
		t.Error("x-goog-api-key must not be sent")
	}
	// Past expiry - 5m on the fake clock: a second exchange, with no real sleep.
	r.clock.advance(time.Hour - 4*time.Minute)
	if _, err := r.a.Chat(ctx, userReq("gemini-test")); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if n, _, _, _ := r.g.counts(); n != 2 {
		t.Fatalf("token exchanges = %d, want 2 after the window", n)
	}
	if got := up.requests()[2].Header.Get("Authorization"); got != "Bearer "+fakeAccessTok+"-2" {
		t.Errorf("refreshed Authorization = %q", got)
	}
}

func TestBearerTokenCachedImpersonation(t *testing.T) {
	up := newUpstream(t, jsonReply(200, geminiOK))
	r := newRig(t, modeImpersonation, impersonateSet, up)
	for range 2 {
		if _, err := r.a.Chat(t.Context(), userReq("gemini-test")); err != nil {
			t.Fatalf("Chat: %v", err)
		}
	}
	if _, iam, _, _ := r.g.counts(); iam != 1 {
		t.Fatalf("generateAccessToken calls = %d, want 1", iam)
	}
	r.clock.advance(time.Hour - 4*time.Minute)
	if _, err := r.a.Chat(t.Context(), userReq("gemini-test")); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if _, iam, _, _ := r.g.counts(); iam != 2 {
		t.Fatalf("generateAccessToken calls = %d, want 2", iam)
	}
}

func TestTokenRefreshAfterAuthReply(t *testing.T) {
	up := newUpstream(t, jsonReply(401, `{"error":{"code":401,"message":"expired","status":"UNAUTHENTICATED"}}`))
	r := newRig(t, modeKey, testSettings, up)
	_, err := r.a.Chat(t.Context(), userReq("gemini-test"))
	var ge *gwerr.Error
	if !errors.As(err, &ge) || ge.Kind != gwerr.KindAuth {
		t.Fatalf("err = %v, want auth", err)
	}
	up.set(jsonReply(200, geminiOK))
	if _, err := r.a.Chat(t.Context(), userReq("gemini-test")); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if n, _, _, _ := r.g.counts(); n != 2 {
		t.Fatalf("token exchanges = %d, want 2 (the 401 must drop the cached token)", n)
	}
	if got := up.requests()[1].Header.Get("Authorization"); got != "Bearer "+fakeAccessTok+"-2" {
		t.Errorf("second Authorization = %q", got)
	}
}

func TestADCLoadsLazilyAndRetries(t *testing.T) {
	up := newUpstream(t, jsonReply(200, geminiOK))
	calls := 0
	loader := WithADCLoader(func(context.Context, ...string) (*google.Credentials, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("could not find default credentials")
		}
		return adcCreds(adcSAJSON(), fakeADCToken), nil
	})
	r := newRig(t, modeADC, testSettings, up, loader)
	if calls != 0 {
		t.Fatalf("loader called %d times during Init, want 0", calls)
	}
	_, err := r.a.Chat(t.Context(), userReq("gemini-test"))
	var ge *gwerr.Error
	if !errors.As(err, &ge) || ge.Code != "gcp_credentials_unavailable" || ge.Kind != gwerr.KindAuth {
		t.Fatalf("first err = %v, want auth gcp_credentials_unavailable", err)
	}
	if _, err := r.a.Chat(t.Context(), userReq("gemini-test")); err != nil {
		t.Fatalf("second Chat: %v", err)
	}
	if got := up.requests()[0].Header.Get("Authorization"); got != "Bearer "+fakeADCToken {
		t.Errorf("Authorization = %q", got)
	}
	if picks, reports := r.pool.counts(); picks != 0 || reports != 0 {
		t.Errorf("adc used the pool: picks=%d reports=%d", picks, reports)
	}
}

func TestPoolReportAndCredentialRotation(t *testing.T) {
	up := newUpstream(t, jsonReply(200, geminiOK))
	r := newRig(t, modeKey, testSettings, up)
	if _, err := r.a.Chat(t.Context(), userReq("gemini-test")); err != nil {
		t.Fatal(err)
	}
	if picks, reports := r.pool.counts(); picks != 1 || reports != 1 {
		t.Errorf("key mode picks=%d reports=%d, want 1/1", picks, reports)
	}
	// A changed blob under the same credential id replaces the cached source.
	r.pool.inner = keyPool(strings.Replace(keyJSON(), keyEmail, "other@zw-test-project.iam.gserviceaccount.com", 1)).inner
	if _, err := r.a.Chat(t.Context(), userReq("gemini-test")); err != nil {
		t.Fatal(err)
	}
	if n, _, _, _ := r.g.counts(); n != 2 {
		t.Errorf("token exchanges = %d, want 2 after the blob changed", n)
	}
	for _, mode := range []struct{ id, set string }{{modeADC, testSettings}, {modeImpersonation, impersonateSet}} {
		rr := newRig(t, mode.id, mode.set, up)
		if _, err := rr.a.Chat(t.Context(), userReq("gemini-test")); err != nil {
			t.Fatal(err)
		}
		if picks, reports := rr.pool.counts(); picks != 0 || reports != 0 {
			t.Errorf("%s picks=%d reports=%d, want 0/0", mode.id, picks, reports)
		}
	}
}

func TestChatCancelledContext(t *testing.T) {
	up := newUpstream(t, jsonReply(200, geminiOK))
	r := newRig(t, modeKey, testSettings, up)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := r.a.Chat(ctx, userReq("gemini-test"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestInvalidKeyIsAuthError(t *testing.T) {
	up := newUpstream(t, jsonReply(200, geminiOK))
	r := newRig(t, modeKey, testSettings, up)
	r.pool.inner = keyPool(`{"type":"external_account","credential_source":{"file":"/etc/passwd"}}`).inner
	_, err := r.a.Chat(t.Context(), userReq("gemini-test"))
	var ge *gwerr.Error
	if !errors.As(err, &ge) || ge.Code != "invalid_credential" {
		t.Fatalf("err = %v, want invalid_credential", err)
	}
	if len(up.requests()) != 0 {
		t.Error("upstream called with an invalid key")
	}
}
