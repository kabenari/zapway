package netguard

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// fakeDNS answers every query from records (name without the trailing dot).
func fakeDNS(t *testing.T, records map[string]string) *net.Resolver {
	t.Helper()
	pc, err := (&net.ListenConfig{}).ListenPacket(t.Context(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			var m dnsmessage.Message
			if m.Unpack(buf[:n]) != nil || len(m.Questions) == 0 {
				continue
			}
			q := m.Questions[0]
			m.Response, m.Additionals = true, nil
			name := q.Name.String()
			ip, err := netip.ParseAddr(records[name[:len(name)-1]])
			h := dnsmessage.ResourceHeader{Name: q.Name, Class: q.Class, TTL: 1}
			switch {
			case err != nil:
				m.RCode = dnsmessage.RCodeNameError
			case q.Type == dnsmessage.TypeA && ip.Is4():
				m.Answers = []dnsmessage.Resource{{Header: h, Body: &dnsmessage.AResource{A: ip.As4()}}}
			case q.Type == dnsmessage.TypeAAAA && !ip.Is4():
				m.Answers = []dnsmessage.Resource{{Header: h, Body: &dnsmessage.AAAAResource{AAAA: ip.As16()}}}
			}
			out, err := m.Pack()
			if err == nil {
				_, _ = pc.WriteTo(out, from)
			}
		}
	}()
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "udp", pc.LocalAddr().String())
	}}
}

var refused = []string{
	"169.254.169.254", "169.254.170.2", "169.254.1.1", "100.100.100.200", "168.63.129.16",
	"fd00:ec2::254", "fe80::1", "0.0.0.0", "0.1.2.3", "::", "224.0.0.1", "255.255.255.255",
	"100.64.0.1", "100.127.255.254", "::ffff:169.254.169.254", "::ffff:10.0.0.1", "::ffff:127.0.0.1",
	"64:ff9b::a9fe:a9fe", "2002:a9fe:a9fe::1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "127.0.0.1", "::1", "fd12::1",
}

func TestCheckHost(t *testing.T) {
	g, err := New()
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range append([]string{"::ffff:8.8.8.8", "localhost", "LOCALHOST.", "metadata.google.internal"}, refused...) {
		if err := g.CheckHost(h); !errors.Is(err, ErrBlocked) {
			t.Errorf("CheckHost(%q) = %v, want blocked", h, err)
		}
	}
	for _, h := range []string{"api.openai.com", "8.8.8.8", "2606:4700::1111"} {
		if err := g.CheckHost(h); err != nil {
			t.Errorf("CheckHost(%q) = %v", h, err)
		}
	}
}

func TestAlwaysBlockedEvenWhenAllowed(t *testing.T) {
	g, err := New("0.0.0.0/0", "::/0", "metadata.google.internal", "evil.test")
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"169.254.169.254", "0.0.0.0", "fe80::1", "fd00:ec2::254", "100.100.100.200", "metadata.google.internal"} {
		if err := g.CheckHost(h); !errors.Is(err, ErrBlocked) {
			t.Errorf("CheckHost(%q) = %v, want blocked", h, err)
		}
	}
	if err := g.checkIP("evil.test", netip.MustParseAddr("169.254.169.254")); !errors.Is(err, ErrBlocked) {
		t.Errorf("allowed name resolving to metadata = %v, want blocked", err)
	}
}

func TestDialRefusesResolvedAddresses(t *testing.T) {
	records := map[string]string{}
	for i, ip := range refused {
		records[string(rune('a'+i))+".test"] = ip
	}
	g, err := New()
	if err != nil {
		t.Fatal(err)
	}
	g.Resolver = fakeDNS(t, records)
	dial := g.DialContext(2 * time.Second)
	for name, ip := range records {
		c, err := dial(t.Context(), "tcp", name+":80")
		if err == nil {
			_ = c.Close()
		}
		// Go dials a mapped answer as plain IPv4; it is refused either way.
		if !errors.Is(err, ErrBlocked) {
			t.Errorf("dial %s (%s) = %v, want blocked", name, ip, err)
		}
	}
}

func get(t *testing.T, c *http.Client, target string) (*http.Response, error) {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c.Do(r)
}

func TestAllowedPrivateHostWorks(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	t.Cleanup(up.Close)
	u, _ := url.Parse(up.URL)
	for _, tt := range []struct{ allow, host string }{
		{"127.0.0.1", "127.0.0.1"}, {"127.0.0.0/8", "127.0.0.1"}, {"ollama", "ollama"},
	} {
		g, err := New(tt.allow)
		if err != nil {
			t.Fatal(err)
		}
		g.Resolver = fakeDNS(t, map[string]string{"ollama": "127.0.0.1"})
		c := &http.Client{Transport: g.Transport(2 * time.Second)}
		resp, err := get(t, c, "http://"+net.JoinHostPort(tt.host, u.Port()))
		if err != nil {
			t.Fatalf("allow %q: %v", tt.allow, err)
		}
		_ = resp.Body.Close()
	}
	strict, _ := New()
	c := &http.Client{Transport: strict.Transport(2 * time.Second)}
	if resp, err := get(t, c, up.URL); !errors.Is(err, ErrBlocked) {
		if err == nil {
			_ = resp.Body.Close()
		}
		t.Fatalf("strict guard reached loopback: %v", err)
	}
}

func TestProxyTargetsAreChecked(t *testing.T) {
	g, _ := New()
	proxy := func(*http.Request) (*url.URL, error) { return &url.URL{Scheme: "http", Host: "10.0.0.1:3128"}, nil }
	r, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://169.254.169.254/x", nil)
	if _, err := g.proxy(proxy)(r); !errors.Is(err, ErrBlocked) {
		t.Fatalf("proxy = %v, want blocked", err)
	}
	env := map[string]string{"HTTPS_PROXY": "10.0.0.1:3128"}
	if !proxyAddrs(func(k string) string { return env[k] })["10.0.0.1:3128"] {
		t.Fatal("proxy address not exempted")
	}
}

func TestNewRejectsBadEntries(t *testing.T) {
	for _, bad := range []string{"ollama:11434", "*.internal", "10.0.0.0/99"} {
		if _, err := New(bad); err == nil {
			t.Errorf("New(%q) accepted", bad)
		}
	}
}
