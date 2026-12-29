package fetch

import (
	"fmt"
	"net"
	"net/netip"
	"strings"
)

// blockedRanges are refused besides what netip already classifies.
var blockedRanges = prefixes(
	"0.0.0.0/8",
	"100.64.0.0/10", // carrier NAT, and some clouds' metadata
	"192.0.0.0/24",  // protocol assignments, and some clouds' metadata
	"192.0.2.0/24",  // documentation
	"192.88.99.0/24",
	"198.18.0.0/15", // benchmarks
	"198.51.100.0/24",
	"203.0.113.0/24",
	"240.0.0.0/4",
	"168.63.129.16/32", // Azure's host services, a public-looking address
	"::/96",            // IPv4-compatible
	"::ffff:0:0:0/96",  // IPv4-translated
	"64:ff9b::/96",     // NAT64; allow it by hand on an IPv6-only network
	"64:ff9b:1::/48",
	"100::/64",  // discard
	"2001::/32", // Teredo
	"2001:db8::/32",
	"2002::/16", // 6to4
	"3fff::/20",
	"5f00::/16",
	"fec0::/10", // old site-local
)

func prefixes(all ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(all))
	for i, s := range all {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

// Allowed reports whether an address is on the public internet. Loopback,
// private, link-local (with the usual metadata address) and multicast are not.
func Allowed(a netip.Addr) bool {
	a = a.Unmap().WithZone("") // a zone would hide the address from Contains
	if !a.IsGlobalUnicast() || a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsMulticast() {
		return false
	}
	for _, p := range blockedRanges {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// allowList is what the user opened besides the public internet. Nil is empty.
type allowList struct {
	names     map[string]bool // "host" or "host:port"
	addrPorts map[netip.AddrPort]bool
	nets      []netip.Prefix
}

func parseAllowList(entries []string) (*allowList, error) {
	l := &allowList{names: map[string]bool{}, addrPorts: map[netip.AddrPort]bool{}}
	for _, entry := range entries {
		e := strings.TrimSpace(entry)
		if e == "" {
			continue
		}
		if p, err := netip.ParsePrefix(e); err == nil {
			l.nets = append(l.nets, p.Masked())
		} else if a, err := netip.ParseAddr(e); err == nil {
			a = a.Unmap().WithZone("")
			l.nets = append(l.nets, netip.PrefixFrom(a, a.BitLen()))
		} else if ap, err := netip.ParseAddrPort(e); err == nil {
			l.addrPorts[netip.AddrPortFrom(ap.Addr().Unmap().WithZone(""), ap.Port())] = true
		} else if strings.ContainsAny(e, "/ \t@?#[]") {
			return nil, fmt.Errorf("not a host or a network: %q", entry)
		} else if host, port, err := net.SplitHostPort(e); err == nil && host != "" && port != "" {
			l.names[net.JoinHostPort(hostName(host), port)] = true
		} else if !strings.Contains(e, ":") {
			l.names[hostName(e)] = true
		} else {
			return nil, fmt.Errorf("not a host or a network: %q", entry)
		}
	}
	return l, nil
}

// name reports whether the host as written in the address is on the list.
func (l *allowList) name(host, port string) bool {
	if l == nil {
		return false
	}
	host = hostName(host)
	return l.names[host] || l.names[net.JoinHostPort(host, port)]
}

// permits reports whether a resolved "address:port" may be dialled.
func (l *allowList) permits(resolved string) bool {
	ap, err := netip.ParseAddrPort(resolved)
	if err != nil {
		return false
	}
	a := ap.Addr().Unmap().WithZone("")
	if Allowed(a) {
		return true
	}
	if l == nil {
		return false
	}
	if l.addrPorts[netip.AddrPortFrom(a, ap.Port())] {
		return true
	}
	for _, p := range l.nets {
		if p.Contains(a) {
			return true
		}
	}
	return false
}
