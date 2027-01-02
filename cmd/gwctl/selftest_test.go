package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSelfTestShowsCostAndSpendsOnlyWithYes(t *testing.T) {
	var spent int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/security/self-test":
			_, _ = io.WriteString(w, `{"passed":1,"failed":0,"checks":[{"title":"Keys","status":"pass","detail":"ok"}],"not_checked":["the network"]}`)
		case r.Method == http.MethodGet:
			_, _ = io.WriteString(w, `{"key_name":"payer","prompts":8,"estimated_cost_usd":0.002,"guardrails":[]}`)
		default:
			spent++
			_, _ = io.WriteString(w, `{"passed":7,"ran":8,"pass_rate":0.875,"results":[],"not_checked":[]}`)
		}
	}))
	defer srv.Close()
	env := func(k string) (string, bool) {
		v, ok := map[string]string{"GWCTL_SERVER": srv.URL, "GWCTL_TOKEN": "t"}[k]
		return v, ok
	}
	var out strings.Builder
	args := []string{"selftest", "-key", "key_1", "-model", "p/m"}
	if err := run(t.Context(), args, env, nil, &out); err != nil {
		t.Fatal(err)
	}
	if spent != 0 || !strings.Contains(out.String(), `paid by key "payer", about $0.002000`) {
		t.Errorf("without -yes: spent %d\n%s", spent, out.String())
	}
	out.Reset()
	// A prompt that got through fails the command.
	if err := run(t.Context(), append(args, "-yes"), env, nil, &out); err == nil || spent != 1 || !strings.Contains(out.String(), "pass rate 88%") {
		t.Errorf("with -yes = %v, spent %d\n%s", err, spent, out.String())
	}
}
