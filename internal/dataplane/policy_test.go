package dataplane

import (
	"net/http"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/store"
)

// polReq posts one chat request for model with the valid key and returns the
// status, the decoded error code ("" on success) and the body.
func polReq(t *testing.T, e *env, model string, hdr ...string) (status int, code, body string) {
	t.Helper()
	srv := e.server()
	resp := e.do(srv, chatBody(model, ""), hdr...)
	status = resp.StatusCode
	body = readAll(t, resp.Body)
	if status >= 400 {
		code = errCode(t, body)
	}
	return status, code, body
}

func TestChatPolicyNoPolicyIsOpen(t *testing.T) {
	e, up := newChatEnv(t, okChat, envOpts{})
	status, code, body := polReq(t, e, "mock/gpt-test")
	if status != http.StatusOK {
		t.Fatalf("status = %d code = %q body = %s, want 200", status, code, body)
	}
	if up.calls.Load() != 1 {
		t.Errorf("upstream calls = %d, want 1", up.calls.Load())
	}
}

func TestChatPolicyRequiredMetadataMissingIs400(t *testing.T) {
	e, up := newChatEnv(t, okChat, envOpts{})
	e.setPolicy(store.ScopeKey, e.keyID, `{"required_metadata":["feature"]}`)

	status, code, body := polReq(t, e, "mock/gpt-test")
	if status != http.StatusBadRequest || code != "missing_metadata" {
		t.Fatalf("status = %d code = %q body = %s, want 400 missing_metadata", status, code, body)
	}
	if !strings.Contains(body, "feature") || !strings.Contains(body, "invalid_request_error") {
		t.Errorf("body = %s, want the key name and the invalid_request_error type", body)
	}
	if ev := e.events.next(t); ev.ErrorKind != "missing_metadata" {
		t.Errorf("ErrorKind = %q, want missing_metadata", ev.ErrorKind)
	}
	if up.calls.Load() != 0 {
		t.Error("upstream was contacted for a request missing required metadata")
	}

	status, code, body = polReq(t, e, "mock/gpt-test", "x-gw-metadata", `{"feature":"x"}`)
	if status != http.StatusOK {
		t.Fatalf("with metadata: status = %d code = %q body = %s, want 200", status, code, body)
	}
	if up.calls.Load() != 1 {
		t.Errorf("upstream calls = %d, want 1", up.calls.Load())
	}
}

func TestChatPolicyRequiredMetadataEmptyValueIsMissing(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.setPolicy(store.ScopeKey, e.keyID, `{"required_metadata":["feature"]}`)
	status, code, body := polReq(t, e, "mock/gpt-test", "x-gw-metadata", `{"feature":""}`)
	if status != http.StatusBadRequest || code != "missing_metadata" {
		t.Errorf("status = %d code = %q body = %s, want 400 missing_metadata", status, code, body)
	}
}

func TestChatPolicyRequiredMetadataFromOrgAndTeamAndKey(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.setPolicy(store.ScopeOrg, e.orgID, `{"required_metadata":["env"]}`)
	e.setPolicy(store.ScopeTeam, e.teamID, `{"required_metadata":["feature"]}`)
	e.setPolicy(store.ScopeKey, e.keyID, `{"required_metadata":["user_id"]}`)

	tests := []struct {
		name    string
		meta    string
		wantMsg string // "" = success
	}{
		{"none sent lists all three sorted", `{}`, "env, feature, user_id"},
		{"org key missing", `{"feature":"a","user_id":"u"}`, "env"},
		{"team key missing", `{"env":"a","user_id":"u"}`, "feature"},
		{"key key missing", `{"env":"a","feature":"b"}`, "user_id"},
		{"all present", `{"env":"a","feature":"b","user_id":"u"}`, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			status, code, body := polReq(t, e, "mock/gpt-test", "x-gw-metadata", tc.meta)
			if tc.wantMsg == "" {
				if status != http.StatusOK {
					t.Fatalf("status = %d body = %s, want 200", status, body)
				}
				return
			}
			if status != http.StatusBadRequest || code != "missing_metadata" {
				t.Fatalf("status = %d code = %q, want 400 missing_metadata", status, code)
			}
			if !strings.Contains(body, "Missing required metadata: "+tc.wantMsg+".") {
				t.Errorf("body = %s, want the list %q", body, tc.wantMsg)
			}
		})
	}
}

func TestChatPolicyAllowlist(t *testing.T) {
	e, up := newChatEnv(t, okChat, envOpts{})
	e.setPolicy(store.ScopeKey, e.keyID, `{"allow":["mock/*"]}`)

	if status, code, body := polReq(t, e, "mock/gpt-test"); status != http.StatusOK {
		t.Fatalf("allowed model: %d %q %s", status, code, body)
	}
	calls := up.calls.Load()

	status, code, body := polReq(t, e, "local/llama")
	if status != http.StatusForbidden || code != "model_not_allowed" {
		t.Fatalf("status = %d code = %q body = %s, want 403 model_not_allowed", status, code, body)
	}
	if !strings.Contains(body, "permission_error") || !strings.Contains(body, "local/llama") {
		t.Errorf("body = %s, want permission_error naming the model", body)
	}
	if up.calls.Load() != calls {
		t.Error("upstream was contacted for a disallowed model")
	}
	_ = e.events.next(t) // the allowed request
	if ev := e.events.next(t); ev.ErrorKind != "model_not_allowed" {
		t.Errorf("ErrorKind = %q, want model_not_allowed", ev.ErrorKind)
	}
}

func TestChatPolicyDisallowedModelDoesNotRevealExistence(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.setPolicy(store.ScopeKey, e.keyID, `{"allow":["mock/*"]}`)
	for _, model := range []string{"local/llama", "nonexistent/model", "other/theirs"} {
		status, code, body := polReq(t, e, model)
		if status != http.StatusForbidden || code != "model_not_allowed" {
			t.Errorf("%s: status = %d code = %q body = %s, want 403 model_not_allowed", model, status, code, body)
		}
	}
}

func TestChatPolicyDenyBeatsAllow(t *testing.T) {
	e, up := newChatEnv(t, okChat, envOpts{})
	e.setPolicy(store.ScopeKey, e.keyID, `{"allow":["*"],"deny":["mock/gpt-test"]}`)
	status, code, body := polReq(t, e, "mock/gpt-test")
	if status != http.StatusForbidden || code != "model_denied" {
		t.Fatalf("status = %d code = %q body = %s, want 403 model_denied", status, code, body)
	}
	if !strings.Contains(body, "blocked by policy") {
		t.Errorf("body = %s", body)
	}
	if up.calls.Load() != 0 {
		t.Error("upstream was contacted for a denied model")
	}
	if status, _, body := polReq(t, e, "local/llama"); status != http.StatusOK {
		t.Errorf("an allowed, not-denied model: %d %s", status, body)
	}
}

func TestChatPolicyDenyNestedSlug(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.setPolicy(store.ScopeKey, e.keyID, `{"deny":["huggingface/*"]}`)
	status, code, body := polReq(t, e, "huggingface/meta-llama/Llama-3.1-8B")
	if status != http.StatusForbidden || code != "model_denied" {
		t.Errorf("status = %d code = %q body = %s, want 403 model_denied", status, code, body)
	}
}

func TestChatPolicyKeyAllowOverridesOrgAllow(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.setPolicy(store.ScopeOrg, e.orgID, `{"allow":["local/*"]}`)

	if status, code, _ := polReq(t, e, "mock/gpt-test"); status != http.StatusForbidden || code != "model_not_allowed" {
		t.Fatalf("org allow only: status = %d code = %q, want 403 model_not_allowed", status, code)
	}
	e.setPolicy(store.ScopeKey, e.keyID, `{"allow":["mock/*"]}`)
	if status, code, body := polReq(t, e, "mock/gpt-test"); status != http.StatusOK {
		t.Errorf("key allow: status = %d code = %q body = %s, want 200 (most specific wins)", status, code, body)
	}
	if status, code, _ := polReq(t, e, "local/llama"); status != http.StatusForbidden || code != "model_not_allowed" {
		t.Errorf("org-allowed model under key allow: status = %d code = %q, want 403 model_not_allowed", status, code)
	}
}

func TestChatPolicyOrgDenyCannotBeLiftedByKey(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.setPolicy(store.ScopeOrg, e.orgID, `{"deny":["mock/gpt-test"]}`)
	e.setPolicy(store.ScopeKey, e.keyID, `{"allow":["mock/gpt-test"]}`)
	status, code, body := polReq(t, e, "mock/gpt-test")
	if status != http.StatusForbidden || code != "model_denied" {
		t.Errorf("status = %d code = %q body = %s, want 403 model_denied", status, code, body)
	}
}

func TestChatPolicyInvalidBodyFailsClosed(t *testing.T) {
	e, up := newChatEnv(t, okChat, envOpts{})
	e.setPolicy(store.ScopeTeam, e.teamID, `{"deny":"SENTINEL-POLICY-BODY"}`)

	status, code, body := polReq(t, e, "mock/gpt-test")
	if status != http.StatusInternalServerError || code != "policy_invalid" {
		t.Fatalf("status = %d code = %q body = %s, want 500 policy_invalid", status, code, body)
	}
	if strings.Contains(body, "SENTINEL-POLICY-BODY") {
		t.Errorf("response echoes the policy body: %s", body)
	}
	if up.calls.Load() != 0 {
		t.Error("upstream was contacted although the policy is invalid")
	}
	if ev := e.events.next(t); ev.ErrorKind != "policy_invalid" {
		t.Errorf("ErrorKind = %q, want policy_invalid", ev.ErrorKind)
	}
	logs := e.logs.String()
	if !strings.Contains(logs, "policy resolution failed") || !strings.Contains(logs, e.keyID) {
		t.Errorf("logs do not record the failure with the key id: %s", logs)
	}
	if strings.Contains(logs, "SENTINEL-POLICY-BODY") {
		t.Errorf("logs echo the policy body: %s", logs)
	}
}

func TestChatPolicyChangeAppliesAfterRebuild(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	if status, _, body := polReq(t, e, "mock/gpt-test"); status != http.StatusOK {
		t.Fatalf("before policy: %d %s", status, body)
	}
	e.setPolicy(store.ScopeKey, e.keyID, `{"deny":["mock/*"]}`)
	if status, code, _ := polReq(t, e, "mock/gpt-test"); status != http.StatusForbidden || code != "model_denied" {
		t.Fatalf("after deny: status = %d code = %q, want 403 model_denied", status, code)
	}
	e.setPolicy(store.ScopeKey, e.keyID, `{}`)
	if status, _, body := polReq(t, e, "mock/gpt-test"); status != http.StatusOK {
		t.Errorf("after clearing policy: %d %s", status, body)
	}
}

func TestChatPolicyHotPathNoStoreAccess(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.setPolicy(store.ScopeKey, e.keyID, `{"allow":["mock/*"],"required_metadata":["feature"]}`)
	srv := e.server()

	must(t, e.st.Close())

	resp := e.do(srv, chatBody("mock/gpt-test", ""), "x-gw-metadata", `{"feature":"x"}`)
	if body := readAll(t, resp.Body); resp.StatusCode != http.StatusOK {
		t.Fatalf("allowed request after store close: %d %s", resp.StatusCode, body)
	}
	resp = e.do(srv, chatBody("local/llama", ""), "x-gw-metadata", `{"feature":"x"}`)
	if body := readAll(t, resp.Body); resp.StatusCode != http.StatusForbidden || errCode(t, body) != "model_not_allowed" {
		t.Fatalf("disallowed request after store close: %d %s", resp.StatusCode, body)
	}
	resp = e.do(srv, chatBody("mock/gpt-test", ""))
	if body := readAll(t, resp.Body); resp.StatusCode != http.StatusBadRequest || errCode(t, body) != "missing_metadata" {
		t.Fatalf("missing metadata after store close: %d %s", resp.StatusCode, body)
	}
}

func TestChatPolicyAuthRunsBeforePolicy(t *testing.T) {
	e, up := newChatEnv(t, okChat, envOpts{})
	e.setPolicy(store.ScopeOrg, e.orgID, `{"allow":[],"required_metadata":["feature"]}`)
	srv := e.server()

	tests := []struct{ name, token string }{
		{"no key", ""},
		{"unknown key", "gw-not-a-real-key"},
		{"disabled key", e.disabledToken},
		{"expired key", e.expiredToken},
	}
	var first string
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp := e.doCtx(t.Context(), srv, tc.token, chatBody("mock/gpt-test", ""))
			body := readAll(t, resp.Body)
			if resp.StatusCode != http.StatusUnauthorized || errCode(t, body) != "invalid_api_key" {
				t.Fatalf("status = %d body = %s, want 401 invalid_api_key", resp.StatusCode, body)
			}
			if first == "" {
				first = body
			} else if body != first {
				t.Errorf("401 body differs between failure modes:\n%s\n%s", first, body)
			}
		})
	}
	if up.calls.Load() != 0 {
		t.Error("upstream was contacted for an unauthenticated request")
	}
}
