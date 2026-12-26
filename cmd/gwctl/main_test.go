package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func envOf(m map[string]string) lookup {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

const bundle = `
providers:
  - slug: openai
    type: openai
    credentials:
      - {label: main, secret_env: MY_KEY}
`

func TestApplySendsSecretFromEnv(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, r.URL.RequestURI()+" "+r.Header.Get("Authorization")+" "+string(b))
		switch r.URL.Path {
		case "/api/v1/auth/login":
			_, _ = io.WriteString(w, `{"token":"zws_test"}`)
		case "/api/v1/apply":
			_, _ = io.WriteString(w, `{"dry_run":true,"changes":[{"kind":"provider","name":"openai","action":"create"}]}`)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()

	var out bytes.Buffer
	env := envOf(map[string]string{"GWCTL_EMAIL": "a@example.com", "GWCTL_PASSWORD": "pw", "MY_KEY": "sk-test-value"})
	err := run(t.Context(), []string{"apply", "-f", "-", "-server", srv.URL, "-dry-run"}, env, strings.NewReader(bundle), &out)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || !strings.HasPrefix(got[1], "/api/v1/apply?dry_run=true Bearer zws_test ") ||
		!strings.Contains(got[1], `"secret":"sk-test-value"`) || strings.Contains(got[1], "secret_env") ||
		!strings.HasPrefix(got[2], "/api/v1/auth/logout") {
		t.Fatalf("requests = %q", got)
	}
	if s := out.String(); !strings.Contains(s, "create provider openai") || strings.Contains(s, "sk-test") {
		t.Fatalf("output = %q", s)
	}
}

func TestPrepareRefusals(t *testing.T) {
	for name, in := range map[string]string{ //nolint:gosec // made-up values that must be refused
		"literal secret": "providers: [{credentials: [{label: a, secret: sk-literal}]}]",
		"unset variable": "providers: [{credentials: [{label: a, secret_env: NOPE}]}]",
		"two documents":  "teams: []\n---\nteams: []\n",
		"not an object":  "- a",
	} {
		_, err := prepare(strings.NewReader(in), envOf(nil))
		if err == nil || strings.Contains(err.Error(), "sk-literal") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestCheckServer(t *testing.T) {
	for server, ok := range map[string]bool{
		"http://127.0.0.1:8081": true, "http://localhost:8081": true, "https://gw.example.com": true,
		"http://gw.example.com": false, "ftp://x": false, "https://u:p@x": false,
	} {
		if _, err := checkServer(server, false); (err == nil) != ok {
			t.Errorf("checkServer(%q) = %v, want ok=%v", server, err, ok)
		}
	}
}
