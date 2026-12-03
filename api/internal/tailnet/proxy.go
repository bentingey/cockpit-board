package tailnet

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// ParseProxies reads a comma-separated list of addresses a reverse proxy connects from.
func ParseProxies(list string) ([]netip.Addr, error) {
	var out []netip.Addr
	for _, s := range strings.Split(list, ",") {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		a, err := netip.ParseAddr(s)
		if err != nil {
			return nil, fmt.Errorf("proxy %q: %w", s, err)
		}
		out = append(out, a.Unmap())
	}
	return out, nil
}

// BehindProxy lets the cockpit sit behind a reverse proxy (Caddy on the same host) and
// still identify the real device. When the peer is one of proxies and it sent
// X-Forwarded-For, the request's RemoteAddr becomes the last address in that header,
// the one the proxy itself saw connect; everything a client put before it is ignored.
// From any other peer the header means nothing, so a device talking to the cockpit
// directly can't claim to be someone else. A header that doesn't parse leaves an
// address WhoIs can't place, so the request is refused, not waved through as the proxy.
func BehindProxy(proxies []netip.Addr, next http.Handler) http.Handler {
	if len(proxies) == 0 {
		return next
	}
	trusted := make(map[netip.Addr]bool, len(proxies))
	for _, p := range proxies {
		trusted[p] = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if peer, err := netip.ParseAddrPort(r.RemoteAddr); err == nil && trusted[peer.Addr().Unmap()] {
			if xff := r.Header.Values("X-Forwarded-For"); len(xff) > 0 {
				parts := strings.Split(xff[len(xff)-1], ",")
				last := strings.TrimSpace(parts[len(parts)-1])
				if a, err := netip.ParseAddr(last); err == nil {
					last = a.Unmap().String()
				} else {
					last = "invalid"
				}
				r.RemoteAddr = net.JoinHostPort(last, "0")
			}
		}
		next.ServeHTTP(w, r)
	})
}
