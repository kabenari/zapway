package dataplane

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAuth(t *testing.T) {
	e, up := newChatEnv(t, okChat, envOpts{})

	tests := []struct {
		name   string
		header string // full Authorization value; "-" means no header
		accept bool
	}{
		{name: "no header", header: "-"},
		{name: "non-bearer scheme", header: "Basic " + e.token},
		{name: "empty token", header: "Bearer "},
		{name: "oversize token", header: "Bearer gw-" + strings.Repeat("a", 300)},
		{name: "unknown key", header: "Bearer gw-this-key-does-not-exist"},
		{name: "disabled key", header: "Bearer " + e.disabledToken},
		{name: "expired key", header: "Bearer " + e.expiredToken},
		{name: "valid key", header: "Bearer " + e.token, accept: true},
		{name: "lowercase bearer scheme", header: "bearer " + e.token, accept: true},
	}

	var rejectedBody string
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions",
				strings.NewReader(chatBody("mock/gpt-test", "")))
			if tt.header != "-" {
				req.Header.Set("Authorization", tt.header)
			}
			rec := httptest.NewRecorder()
			e.handler.ServeHTTP(rec, req)

			if tt.accept {
				if rec.Code != 200 {
					t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
				}
				return
			}
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", rec.Code)
			}
			if got := errCode(t, rec.Body.String()); got != "invalid_api_key" {
				t.Errorf("code = %q, want invalid_api_key", got)
			}
			if rec.Header().Get("WWW-Authenticate") != "Bearer" {
				t.Errorf("WWW-Authenticate = %q, want Bearer", rec.Header().Get("WWW-Authenticate"))
			}
			if !traceRE.MatchString(rec.Header().Get("x-gw-trace-id")) {
				t.Errorf("401 has no x-gw-trace-id")
			}
			// Every rejection reason must look identical to the caller.
			if rejectedBody == "" {
				rejectedBody = rec.Body.String()
			} else if rec.Body.String() != rejectedBody {
				t.Errorf("body = %s, differs from other rejections %s", rec.Body, rejectedBody)
			}
		})
	}
	// Only the two accepted cases reached the upstream.
	if n := up.calls.Load(); n != 2 {
		t.Errorf("upstream saw %d requests, want 2 (rejected keys must not reach it)", n)
	}
}

func TestAuthIgnoresInboundTraceID(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", strings.NewReader("{}"))
	req.Header.Set("x-gw-trace-id", "caller-chosen")
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	if got := rec.Header().Get("x-gw-trace-id"); got == "caller-chosen" || !traceRE.MatchString(got) {
		t.Errorf("x-gw-trace-id = %q, want a fresh generated id", got)
	}
}

func TestRecoverPanic(t *testing.T) {
	reg := newRegistry(t, providerHooks{chat: func() { panic("boom") }})
	e, _ := newChatEnv(t, okChat, envOpts{registry: reg})
	srv := e.server()
	resp := e.do(srv, chatBody("mock/gpt-test", ""))
	defer func() { _ = resp.Body.Close() }()
	body := readAll(t, resp.Body)
	if resp.StatusCode != 500 || errCode(t, body) != "internal_error" {
		t.Errorf("status = %d body = %s, want 500 internal_error", resp.StatusCode, body)
	}
	if !traceRE.MatchString(resp.Header.Get("x-gw-trace-id")) {
		t.Error("panic response has no x-gw-trace-id")
	}
	if strings.Contains(body, sentinelPrompt) {
		t.Error("panic response leaks the prompt")
	}
	ev := e.events.next(t)
	if ev.Outcome != "error" {
		t.Errorf("event = %+v, want one event with outcome error", ev)
	}
	// The panic value is logged without request data, with the trace id.
	logs := e.logs.String()
	if !strings.Contains(logs, "handler panic") || !strings.Contains(logs, resp.Header.Get("x-gw-trace-id")) {
		t.Errorf("panic not logged with trace id:\n%s", logs)
	}
	for _, s := range []string{e.token, providerSecret} {
		if strings.Contains(logs, s) {
			t.Errorf("panic log leaks %q", s)
		}
	}
}
