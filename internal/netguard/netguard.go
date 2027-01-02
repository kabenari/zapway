// Package netguard decides which addresses the gateway may connect to when it
// sends a provider credential (security audit 2026-12-25, finding 5).
//
// Metadata, link-local, unspecified, multicast and reserved addresses are always
// refused. Loopback, private and carrier-grade NAT addresses are refused unless
// the operator allows the host. The check runs on the resolved IP of every new
// connection, so a hostname cannot be used to get around it.
package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"
)

// ErrBlocked is wrapped by every refusal.
var ErrBlocked = errors.New("address not allowed")

// EnvAllowedHosts names the setting that allows private hosts, for messages.
const EnvAllowedHosts = "GW_ALLOWED_PRIVATE_HOSTS"

// metadataAddrs are cloud metadata and platform addresses that the link-local
// ranges do not cover, plus the well-known link-local ones for clarity.
var metadataAddrs = map[netip.Addr]bool{
	netip.MustParseAddr("169.254.169.254"): true,
	netip.MustParseAddr("169.254.170.2"):   true,
	netip.MustParseAddr("100.100.100.200"): true, // Alibaba Cloud
	netip.MustParseAddr("168.63.129.16"):   true, // Azure platform
	netip.MustParseAddr("fd00:ec2::254"):   true, // AWS IMDS over IPv6
	netip.MustParseAddr("fd00:ec2::23"):    true, // EKS pod identity over IPv6
	netip.MustParseAddr("fd20:ce::254"):    true, // GCP metadata over IPv6
}

var (
	alwaysBlocked = prefixes("0.0.0.0/8", "169.254.0.0/16", "224.0.0.0/4", "240.0.0.0/4",
		"::/96", "fe80::/10", "fec0::/10", "ff00::/8")
	privateRanges = prefixes("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "127.0.0.0/8",
		"100.64.0.0/10", "192.0.0.0/24", "198.18.0.0/15", "::1/128", "fc00::/7", "64:ff9b:1::/48")
	nat64     = netip.MustParsePrefix("64:ff9b::/96")
	sixToFour = netip.MustParsePrefix("2002::/16")
)

func prefixes(s ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(s))
	for i, p := range s {
		out[i] = netip.MustParsePrefix(p)
	}
	return out
}

func contains(ps []netip.Prefix, ip netip.Addr) bool {
	for _, p := range ps {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// Guard holds the operator's allow list. It is immutable and safe for
// concurrent use. The zero value allows no private host.
type Guard struct {
	// Resolver replaces net.DefaultResolver. Tests only.
	Resolver *net.Resolver

	names    map[string]bool
	nets     []netip.Prefix
	identity map[string]bool // see AllowIdentityHosts
}

// New returns a Guard that also permits the private and loopback hosts named in
// allowed: host names (matched exactly), IP addresses or CIDR ranges.
func New(allowed ...string) (*Guard, error) {
	g := &Guard{names: map[string]bool{}}
	for _, a := range allowed {
		a = normalise(a)
		switch {
		case a == "":
		case strings.Contains(a, "/"):
			p, err := netip.ParsePrefix(a)
			if err != nil {
				return nil, fmt.Errorf("allowed host %q: not a CIDR range", a)
			}
			g.nets = append(g.nets, p)
		default:
			if ip, err := netip.ParseAddr(a); err == nil {
				ip = ip.Unmap()
				g.nets = append(g.nets, netip.PrefixFrom(ip, ip.BitLen()))
			} else if strings.ContainsAny(a, " :*") {
				return nil, fmt.Errorf("allowed host %q: want a host name, IP or CIDR, without port or wildcard", a)
			} else {
				g.names[a] = true
			}
		}
	}
	return g, nil
}

func normalise(host string) string {
	return strings.ToLower(strings.TrimSuffix(strings.Trim(strings.TrimSpace(host), "[]"), "."))
}

// CheckHost checks what can be known about a URL host without resolving it: an
// IP literal, localhost, or a metadata name. Other names pass here and are
// checked by IP when the connection is made.
func (g *Guard) CheckHost(host string) error {
	h := normalise(host)
	if h == "metadata" || h == "metadata.google.internal" {
		return refuse(host, "cloud metadata addresses are always blocked")
	}
	if ip, err := netip.ParseAddr(h); err == nil {
		if ip.Is4In6() {
			return refuse(host, "IPv4-mapped IPv6 addresses are not accepted")
		}
		return g.checkIP(h, ip)
	}
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		if !g.names[h] {
			return refuse(host, "private and loopback hosts must be listed in "+EnvAllowedHosts)
		}
	}
	return nil
}

// Listed reports whether the operator named host, or its IP address, in the
// allow list.
func (g *Guard) Listed(host string) bool {
	h := normalise(host)
	if ip, err := netip.ParseAddr(h); err == nil {
		return contains(g.nets, ip.Unmap())
	}
	return g.names[h]
}

// checkIP checks an address that host resolved to.
func (g *Guard) checkIP(host string, ip netip.Addr) error {
	ip = ip.WithZone("").Unmap()
	// NAT64 and 6to4 addresses carry an IPv4 address that is what gets reached.
	b := ip.As16()
	switch {
	case nat64.Contains(ip):
		ip = netip.AddrFrom4([4]byte(b[12:16]))
	case sixToFour.Contains(ip):
		ip = netip.AddrFrom4([4]byte(b[2:6]))
	}
	switch {
	case ip == netip.IPv6Loopback(): // inside ::/96, but loopback
	case !ip.IsValid() || metadataAddrs[ip] || contains(alwaysBlocked, ip):
		return refuse(host, ip.String()+" is a metadata, link-local or reserved address")
	}
	if contains(privateRanges, ip) && !g.names[normalise(host)] && !contains(g.nets, ip) {
		return refuse(host, ip.String()+" is private or loopback; list the host in "+EnvAllowedHosts)
	}
	return nil
}

func refuse(host, why string) error {
	return fmt.Errorf("%w: %s: %s", ErrBlocked, host, why)
}

// DialContext dials like net.Dialer, refusing every resolved address the guard
// does not allow. The check is on the exact IP being connected to, so a DNS
// answer that changes after a check (rebinding) gains nothing.
func (g *Guard) DialContext(timeout time.Duration) func(ctx context.Context, network, addr string) (net.Conn, error) {
	// Proxies are the operator's own setting and usually private.
	proxies := proxyAddrs(os.Getenv)
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		d := net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second, Resolver: g.Resolver}
		if !proxies[addr] {
			host, _, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("dial %q: %w", addr, err)
			}
			if h := normalise(host); h == "metadata" || h == "metadata.google.internal" {
				return nil, refuse(host, "cloud metadata addresses are always blocked")
			}
			d.ControlContext = func(_ context.Context, _, address string, _ syscall.RawConn) error {
				ap, err := netip.ParseAddrPort(address)
				if err != nil {
					return refuse(host, "unreadable address")
				}
				return g.checkIP(host, ap.Addr())
			}
		}
		return d.DialContext(ctx, network, addr)
	}
}

// Transport returns a transport whose connections go through the guard. With an
// HTTP proxy the target is resolved and checked here, before the proxy is used.
func (g *Guard) Transport(timeout time.Duration) *http.Transport {
	return &http.Transport{
		Proxy:               g.proxy(http.ProxyFromEnvironment),
		DialContext:         g.DialContext(timeout),
		ForceAttemptHTTP2:   true,
		TLSHandshakeTimeout: timeout,
		IdleConnTimeout:     90 * time.Second,
	}
}

func (g *Guard) proxy(next func(*http.Request) (*url.URL, error)) func(*http.Request) (*url.URL, error) {
	return func(r *http.Request) (*url.URL, error) {
		u, err := next(r)
		if err != nil || u == nil {
			return u, err
		}
		if err := g.resolveAndCheck(r.Context(), r.URL.Hostname()); err != nil {
			return nil, err
		}
		return u, nil
	}
}

func (g *Guard) resolveAndCheck(ctx context.Context, host string) error {
	if err := g.CheckHost(host); err != nil {
		return err
	}
	if _, err := netip.ParseAddr(normalise(host)); err == nil {
		return nil
	}
	res := g.Resolver
	if res == nil {
		res = net.DefaultResolver
	}
	ips, err := res.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", host, err)
	}
	for _, ip := range ips {
		if err := g.checkIP(host, ip); err != nil {
			return err
		}
	}
	return nil
}

func proxyAddrs(getenv func(string) string) map[string]bool {
	out := map[string]bool{}
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
		v := getenv(k)
		if v == "" {
			continue
		}
		if !strings.Contains(v, "://") {
			v = "http://" + v
		}
		u, err := url.Parse(v)
		if err != nil || u.Host == "" {
			continue
		}
		port := u.Port()
		if port == "" {
			port = map[string]string{"https": "443", "socks5": "1080", "socks5h": "1080"}[u.Scheme]
		}
		if port == "" {
			port = "80"
		}
		out[net.JoinHostPort(u.Hostname(), port)] = true
	}
	return out
}

// AllowsPrivate reports whether any private or loopback provider host is
// permitted.
func (g *Guard) AllowsPrivate() bool { return len(g.names)+len(g.nets) > 0 }
