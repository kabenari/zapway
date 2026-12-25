package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zapway/zapway/pkg/provider"
	"github.com/zapway/zapway/pkg/provider/conformance"
	"github.com/zapway/zapway/pkg/provider/providertest"
)

const testSecret = "zw-record-test-credential-1234" //nolint:gosec // G101 false positive: a fixed test marker

// upstream answers like a real provider would, including things that must be scrubbed.
func upstream(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testSecret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "session=abc")
		w.Header().Set("X-Request-Id", "req-123")
		_, _ = w.Write([]byte(`{"id":"resp-9","object":"chat.completion","created":1,"model":"fake-1",` +
			`"choices":[{"index":0,"message":{"role":"assistant","content":"echo ` + testSecret + `"},"finish_reason":"stop"}],` +
			`"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func testRegistry(t *testing.T) *provider.Registry {
	t.Helper()
	reg := provider.NewRegistry()
	if err := reg.Register(providertest.New); err != nil {
		t.Fatal(err)
	}
	return reg
}

func requestFile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "req.json")
	if err := os.WriteFile(p, []byte(`{"model":"fake-1","messages":[{"role":"user","content":"Say hello."}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func recordArgs(t *testing.T, srv *httptest.Server, out string, extra ...string) []string {
	return append([]string{
		"-provider", "fake", "-kind", "chat", "-name", "recorded_chat",
		"-request", requestFile(t), "-base-url", srv.URL, "-out", out,
	}, extra...)
}

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestRecordScrubsCredentialAndHeaders(t *testing.T) {
	srv := upstream(t)
	out := t.TempDir()
	var stdout, stderr bytes.Buffer
	err := run(recordArgs(t, srv, out), env(map[string]string{secretEnv: testSecret}), &stdout, &stderr, testRegistry(t))
	if err != nil {
		t.Fatalf("run: %v\n%s", err, stderr.String())
	}
	raw, err := os.ReadFile(filepath.Join(out, "recorded_chat.json")) //nolint:gosec // G304: path inside t.TempDir()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(testSecret)) {
		t.Fatal("the recorded fixture contains the credential")
	}
	if !bytes.Contains(raw, []byte("echo scrubbed")) {
		t.Fatal("the credential must be replaced with \"scrubbed\"")
	}
	for _, banned := range []string{"Set-Cookie", "X-Request-Id", "session=abc", "req-123"} {
		if bytes.Contains(raw, []byte(banned)) {
			t.Errorf("fixture keeps non-allowlisted header data %q", banned)
		}
	}
	if !bytes.Contains(raw, []byte(`"Content-Type"`)) {
		t.Error("Content-Type is allowlisted and must be kept")
	}
	if !strings.Contains(stderr.String(), "id") {
		t.Errorf("want a warning about the suspect \"id\" key, got %q", stderr.String())
	}
}

func TestRecordedFixturePassesConformance(t *testing.T) {
	srv := upstream(t)
	out := t.TempDir()
	var stdout, stderr bytes.Buffer
	if err := run(recordArgs(t, srv, out), env(map[string]string{secretEnv: testSecret}), &stdout, &stderr, testRegistry(t)); err != nil {
		t.Fatalf("run: %v", err)
	}
	rep := conformance.Verify(context.Background(), conformance.Suite{Factory: providertest.New, FixturesDir: out})
	for _, name := range []string{"fixture/recorded_chat", "fixture_scrub/recorded_chat", "credential_used/recorded_chat"} {
		res, ok := rep.Result(name)
		if !ok || res.Err != nil {
			t.Errorf("%s = %+v (found %v)", name, res, ok)
		}
	}
}

func TestRecordRefusesOverwriteWithoutForce(t *testing.T) {
	srv := upstream(t)
	out := t.TempDir()
	e := env(map[string]string{secretEnv: testSecret})
	var stdout, stderr bytes.Buffer
	if err := run(recordArgs(t, srv, out), e, &stdout, &stderr, testRegistry(t)); err != nil {
		t.Fatal(err)
	}
	err := run(recordArgs(t, srv, out), e, &stdout, &stderr, testRegistry(t))
	if err == nil || !strings.Contains(err.Error(), "-force") {
		t.Fatalf("second run = %v, want a refusal mentioning -force", err)
	}
	if err := run(recordArgs(t, srv, out, "-force"), e, &stdout, &stderr, testRegistry(t)); err != nil {
		t.Fatalf("-force run: %v", err)
	}
}

func TestRecordRejectsSecretFlag(t *testing.T) {
	srv := upstream(t)
	var stdout, stderr bytes.Buffer
	err := run(recordArgs(t, srv, t.TempDir(), "-secret", testSecret), env(nil), &stdout, &stderr, testRegistry(t))
	if err == nil || !strings.Contains(stderr.String(), "flag provided but not defined: -secret") {
		t.Fatalf("a -secret flag must not exist; err=%v stderr=%q", err, stderr.String())
	}
	err = run(recordArgs(t, srv, t.TempDir()), env(nil), &stdout, &stderr, testRegistry(t))
	if err == nil || !strings.Contains(err.Error(), secretEnv) {
		t.Fatalf("without %s the run must fail and name it, got %v", secretEnv, err)
	}
}

func TestRecordValidatesFlags(t *testing.T) {
	srv := upstream(t)
	e := env(map[string]string{secretEnv: testSecret})
	tests := []struct {
		name string
		args []string
	}{
		{"missing required flags", []string{"-provider", "fake"}},
		{"unknown kind", recordArgs(t, srv, t.TempDir(), "-kind", "weird")},
		{"path in name", recordArgs(t, srv, t.TempDir(), "-name", "a/b")},
		{"unknown provider", recordArgs(t, srv, t.TempDir(), "-provider", "nope")},
		{"unknown auth mode", recordArgs(t, srv, t.TempDir(), "-auth-mode", "nope")},
		{"bad call", recordArgs(t, srv, t.TempDir(), "-call", "both")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			// later duplicate flags override earlier ones, which is how the cases above mutate recordArgs.
			if err := run(tc.args, e, &stdout, &stderr, testRegistry(t)); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func TestScrubHelpers(t *testing.T) {
	h := http.Header{}
	h.Set("Content-Type", "text/event-stream")
	h.Set("Retry-After", "3")
	h.Set("Set-Cookie", "x")
	got := allowHeaders(h)
	if len(got) != 2 || got["Content-Type"] == "" || got["Retry-After"] != "3" {
		t.Fatalf("allowHeaders = %v", got)
	}
	if allowHeaders(http.Header{"X-Other": {"1"}}) != nil {
		t.Fatal("no allowlisted header must give nil")
	}
	keys := suspectKeys([]byte(`{"id":"a","request_id":"b","accountId":"c","safe":1} data: {\"system_fingerprint\":\"d\"}`))
	if strings.Join(keys, ",") != "accountid,id,request_id,system_fingerprint" {
		t.Fatalf("suspectKeys = %v", keys)
	}
}
