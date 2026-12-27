package mcp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/netguard"
)

// The dial itself refuses a private address the operator did not allow, so a
// name that resolves to one is caught too.
func TestClientRefusesPrivateAddressesAndRedirects(t *testing.T) {
	var reached int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached++
		w.Header().Set("Location", "http://example.com/")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)

	_, err := newClient(&netguard.Guard{}).tools(t.Context(), target{url: srv.URL, header: "Authorization", secret: "Bearer s3cret"})
	if err == nil || !strings.Contains(err.Error(), "not allowed") || strings.Contains(err.Error(), "s3cret") || reached != 0 {
		t.Errorf("private address: err %v, reached %d", err, reached)
	}
	guard, err := netguard.New("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := newClient(guard).tools(t.Context(), target{url: srv.URL}); err == nil || reached != 1 {
		t.Errorf("redirect: err %v, reached %d", err, reached)
	}
}

func TestScrubAndHeaderValues(t *testing.T) {
	out := scrubJSON(json.RawMessage(`{"Bearer abcdef":["x abcdef y",1]}`), "Bearer abcdef")
	if string(out) != `{"[redacted]":["x [redacted] y",1]}` {
		t.Errorf("scrubbed = %s", out)
	}
	for _, v := range []string{"plain", " padded ", "héllo", "=?base64?x?="} {
		if got := decodeHeader(encodeHeader(v)); got != v {
			t.Errorf("round trip of %q = %q", v, got)
		}
	}
}
