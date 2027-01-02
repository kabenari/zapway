package clientaddr

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestForwardedHeadersCountOnlyFromTrustedProxies(t *testing.T) {
	p, err := Parse("10.0.0.0/8, ::1")
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		proxies *Proxies
		peer    string
		xff     []string
		want    string
	}{
		"none configured":           {nil, "10.0.0.1:5", []string{"192.0.2.1"}, "10.0.0.1"},
		"untrusted peer":            {p, "203.0.113.9:5", []string{"192.0.2.1"}, "203.0.113.9"},
		"trusted peer":              {p, "10.0.0.1:5", []string{"192.0.2.1"}, "192.0.2.1"},
		"forged entry left of real": {p, "10.0.0.1:5", []string{"127.0.0.1, 198.51.100.7"}, "198.51.100.7"},
		"two proxies, two headers":  {p, "10.0.0.1:5", []string{"198.51.100.7", "10.2.2.2"}, "198.51.100.7"},
		"garbage":                   {p, "10.0.0.1:5", []string{"198.51.100.7, unknown"}, "10.0.0.1"},
		"no header":                 {p, "[::1]:5", nil, "::1"},
		"mapped peer":               {p, "[::ffff:10.0.0.1]:5", []string{"192.0.2.1"}, "192.0.2.1"},
	} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		r.RemoteAddr = tc.peer
		r.Header["X-Forwarded-For"] = tc.xff
		if got := tc.proxies.IP(r); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
		r.Header.Set("X-Forwarded-Proto", "https")
		if got, want := tc.proxies.HTTPS(r), tc.proxies.trusts(peer(r)); got != want {
			t.Errorf("%s: HTTPS = %v, want %v", name, got, want)
		}
	}
	if _, err := Parse("10.0.0.0/8,nonsense"); err == nil {
		t.Error("a bad entry must be refused")
	}
}
