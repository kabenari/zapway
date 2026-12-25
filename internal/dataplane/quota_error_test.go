package dataplane

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/store"
)

// TestQuotaErrorPerSurface pins the native quota error of every API surface:
// status, envelope, type, code and the headers. The Anthropic type for budgets
// is unverified (plan Risks 8); this table is the single place to change it.
func TestQuotaErrorPerSurface(t *testing.T) {
	kinds := []struct {
		name string
		err  *policy.QuotaError
		// Expected per envelope family.
		openAIType, openAICode string
		retryAfter             string
		budgetHeader           string
		wantInMessage          string
	}{
		{"rpm", &policy.QuotaError{Kind: policy.QuotaRPM, RetryAfter: 7 * time.Second}, "requests", "rate_limit_exceeded", "7", "", "requests per minute"},
		{"tpm", &policy.QuotaError{Kind: policy.QuotaTPM, RetryAfter: 1500 * time.Millisecond}, "tokens", "rate_limit_exceeded", "2", "", "tokens per minute"},
		{"budget key", &policy.QuotaError{Kind: policy.QuotaBudget, Scope: store.ScopeKey, Period: store.PeriodMonthly}, "insufficient_quota", "insufficient_quota", "", "key", "monthly budget for this API key"},
		{"budget team", &policy.QuotaError{Kind: policy.QuotaBudget, Scope: store.ScopeTeam, Period: store.PeriodDaily}, "insufficient_quota", "insufficient_quota", "", "team", "daily budget for this team"},
		{"budget org", &policy.QuotaError{Kind: policy.QuotaBudget, Scope: store.ScopeOrg, Period: store.PeriodTotal}, "insufficient_quota", "insufficient_quota", "", "org", "total budget for this organization"},
		{"strict too small", &policy.QuotaError{Kind: policy.QuotaBudget, Scope: store.ScopeKey, Period: store.PeriodMonthly, Strict: true, MaxOutput: 199}, "insufficient_quota", "insufficient_quota", "", "key", "allows only 199 output tokens; the minimum is 256"},
	}
	surfaces := []canonical.Surface{canonical.SurfaceChatCompletions, canonical.SurfaceResponses, canonical.SurfaceMessages}

	for _, s := range surfaces {
		for _, k := range kinds {
			t.Run(string(s)+"/"+k.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				writeErrorFor(rec, s, quotaError(s, k.err))

				if rec.Code != http.StatusTooManyRequests {
					t.Errorf("status = %d, want 429", rec.Code)
				}
				if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
					t.Errorf("Content-Type = %q", ct)
				}
				if got := rec.Header().Get("Retry-After"); got != k.retryAfter {
					t.Errorf("Retry-After = %q, want %q", got, k.retryAfter)
				}
				if got := rec.Header().Get("x-gw-budget-exhausted"); got != k.budgetHeader {
					t.Errorf("x-gw-budget-exhausted = %q, want %q", got, k.budgetHeader)
				}

				var msg string
				if s == canonical.SurfaceMessages {
					var b struct {
						Type  string `json:"type"`
						Error struct {
							Type    string `json:"type"`
							Message string `json:"message"`
						} `json:"error"`
					}
					must(t, json.Unmarshal(rec.Body.Bytes(), &b))
					if b.Type != "error" || b.Error.Type != "rate_limit_error" {
						t.Errorf("anthropic envelope = %+v, want type error / rate_limit_error", b)
					}
					if strings.Contains(rec.Body.String(), `"code"`) || strings.Contains(rec.Body.String(), `"param"`) {
						t.Errorf("anthropic body carries OpenAI fields: %s", rec.Body.String())
					}
					msg = b.Error.Message
				} else {
					var b errEnvelope
					must(t, json.Unmarshal(rec.Body.Bytes(), &b))
					if b.Error.Type != k.openAIType || b.Error.Code != k.openAICode {
						t.Errorf("openai error = %+v, want type %s code %s", b.Error, k.openAIType, k.openAICode)
					}
					if !strings.Contains(rec.Body.String(), `"param":null`) {
						t.Errorf("openai envelope lost its param field: %s", rec.Body.String())
					}
					msg = b.Error.Message
				}
				if !strings.Contains(msg, k.wantInMessage) {
					t.Errorf("message = %q, want it to contain %q", msg, k.wantInMessage)
				}
				// Messages name kinds, scopes and periods, never amounts or ids.
				for _, bad := range []string{"nano", "$", "USD", "key_", "org_", "team_"} {
					if strings.Contains(msg, bad) {
						t.Errorf("message %q contains %q", msg, bad)
					}
				}
			})
		}
	}
}

func TestQuotaErrorFromUnknownErrorIsGeneric(t *testing.T) {
	e := quotaError(canonical.SurfaceChatCompletions, http.ErrAbortHandler)
	if e.Status != 500 || e.Code != "admission_error" {
		t.Errorf("error = %+v", e)
	}
}

// TestChatCompletionsErrorShapeUnchanged pins the bytes of the existing OpenAI
// error output, so the surface-aware writer cannot regress it.
func TestChatCompletionsErrorShapeUnchanged(t *testing.T) {
	for _, tc := range []struct {
		e    apiError
		want string
	}{
		{errInvalidRequest("bad"), `{"error":{"message":"bad","type":"invalid_request_error","param":null,"code":"invalid_request"}}`},
		{errUnauthorized, `{"error":{"message":"Incorrect API key provided.","type":"authentication_error","param":null,"code":"invalid_api_key"}}`},
	} {
		old, per := httptest.NewRecorder(), httptest.NewRecorder()
		writeError(old, tc.e)
		writeErrorFor(per, canonical.SurfaceChatCompletions, tc.e)
		if old.Body.String() != tc.want || per.Body.String() != tc.want {
			t.Errorf("bodies = %q / %q, want %q", old.Body.String(), per.Body.String(), tc.want)
		}
		if old.Code != per.Code || old.Header().Get("Content-Type") != per.Header().Get("Content-Type") {
			t.Error("status or content type differ between writeError and writeErrorFor")
		}
	}
}
