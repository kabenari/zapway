// Package clientaddr says which address a request came from. Forwarding
// headers count only when the connection is from a proxy the operator named
// (GW_TRUSTED_PROXIES); anyone else could write what they like in them.
package clientaddr

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
)

// Proxies is the set of trusted proxies. The zero value and nil trust none.
type Proxies struct{ nets []netip.Prefix }

// Parse reads a comma separated list of IPs and CIDRs; empty gives nil.
func Parse(list string) (*Proxies, error) {
	nets, err := ParsePrefixes(strings.Split(list, ","))
	if err != nil || len(nets) == 0 {
		return nil, err
	}
	return &Proxies{nets: nets}, nil
}

// ParsePrefixes reads IPs and CIDRs, skipping empty entries. An IPv4 address
// written in IPv6 form is read as IPv4.
func ParsePrefixes(list []string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, s := range list {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		p, err := netip.ParsePrefix(s)
		if err != nil {
			ip, ierr := netip.ParseAddr(s)
			if ierr != nil || ip.Zone() != "" {
				return nil, errors.New("not an IP address or CIDR: " + strings.ToValidUTF8(s[:min(len(s), 64)], ""))
			}
			ip = ip.Unmap()
			p = netip.PrefixFrom(ip, ip.BitLen())
		}
		if p.Addr().Is4In6() {
			return nil, errors.New("write an IPv4 range in IPv4 form")
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

// Contains reports whether ip, an address as IP returns it, is in one of nets.
func Contains(nets []netip.Prefix, ip string) bool {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	a = a.WithZone("").Unmap()
	return slices.ContainsFunc(nets, func(p netip.Prefix) bool { return p.Contains(a) })
}

func (p *Proxies) trusts(ip string) bool { return p != nil && Contains(p.nets, ip) }

func peer(r *http.Request) string {
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return ip
}

// IP is the caller's address: the peer, or, when the peer is a trusted proxy,
// the last X-Forwarded-For entry that is not one.
func (p *Proxies) IP(r *http.Request) string {
	ip := peer(r)
	if !p.trusts(ip) {
		return ip
	}
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(hops) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break // nothing left of a bad entry can be relied on
		}
		ip = a.WithZone("").Unmap().String()
		if !p.trusts(ip) {
			break
		}
	}
	return ip
}

// HTTPS reports whether the caller used HTTPS: to the gateway itself, or to a
// trusted proxy that says so.
func (p *Proxies) HTTPS(r *http.Request) bool {
	return r.TLS != nil || (p.trusts(peer(r)) && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https"))
}
