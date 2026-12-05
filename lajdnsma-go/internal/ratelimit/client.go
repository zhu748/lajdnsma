package ratelimit

import (
	"net/http"
	"net/netip"
	"slices"
	"strings"
)

// ParseTrustedProxies accepts individual IP addresses and CIDR prefixes.
func ParseTrustedProxies(values []string) (prefixes []netip.Prefix, invalid []string) {
	for _, value := range values {
		if prefix, err := netip.ParsePrefix(value); err == nil {
			prefixes = append(prefixes, prefix.Masked())
		} else if addr, err := netip.ParseAddr(value); err == nil && addr.Zone() == "" {
			addr = addr.Unmap()
			prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
		} else {
			invalid = append(invalid, value)
		}
	}
	return prefixes, invalid
}

// ClientIP walks X-Forwarded-For from the connected peer through trusted
// proxies. An untrusted peer cannot change its identity through request headers.
func ClientIP(r *http.Request, trusted []netip.Prefix) string {
	addr, err := netip.ParseAddr(r.RemoteAddr)
	if err != nil {
		peer, err := netip.ParseAddrPort(r.RemoteAddr)
		if err != nil {
			return "unknown"
		}
		addr = peer.Addr()
	}
	addr = addr.Unmap().WithZone("")
	headers := r.Header.Values("X-Forwarded-For")
	for i := len(headers) - 1; i >= 0; i-- {
		part := headers[i]
		for {
			if !slices.ContainsFunc(trusted, func(prefix netip.Prefix) bool { return prefix.Contains(addr) }) {
				return addr.String()
			}
			comma := strings.LastIndexByte(part, ',')
			next, err := netip.ParseAddr(strings.TrimSpace(part[comma+1:]))
			if err != nil || next.Zone() != "" {
				return addr.String()
			}
			addr = next.Unmap()
			if comma < 0 {
				break
			}
			part = part[:comma]
		}
	}
	return addr.String()
}
