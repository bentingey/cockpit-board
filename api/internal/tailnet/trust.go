package tailnet

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// Strict mode: the cockpit trusts only Caddy (docs/design.md, "Auth").
// Processes on the cockpit host's network (any other service there) can connect to any loopback
// port and write any X-Forwarded-For, so on a TCP listener the header means nothing. Caddy reaches
// the cockpit over a Unix socket in a root-only folder, and only requests that arrive there carry
// an address the cockpit believes.

// Self is the addresses of the machine the cockpit runs on. A request Caddy forwards from one of
// them was made by a process on this machine, not by the owner's device.
type Self map[netip.Addr]bool

// ParseSelf reads a comma-separated list of addresses, and adds every address of this machine's
// own interfaces when local is true.
func ParseSelf(list string, local bool) (Self, error) {
	s := Self{}
	addrs, err := parseAddrs(list)
	if err != nil {
		return nil, err
	}
	for _, a := range addrs {
		s[a] = true
	}
	if local {
		ifaces, err := net.InterfaceAddrs()
		if err != nil {
			return nil, err
		}
		for _, ia := range ifaces {
			if p, err := netip.ParsePrefix(ia.String()); err == nil {
				s[p.Addr().Unmap()] = true
			}
		}
	}
	return s, nil
}

// parseAddrs reads a comma-separated list of addresses; blanks are skipped.
func parseAddrs(list string) ([]netip.Addr, error) {
	var out []netip.Addr
	for _, s := range strings.Split(list, ",") {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		a, err := netip.ParseAddr(s)
		if err != nil {
			return nil, fmt.Errorf("address %q: %w", s, err)
		}
		out = append(out, a.Unmap())
	}
	return out, nil
}

// Has says whether a is one of this machine's addresses (loopback always is).
func (s Self) Has(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsLoopback() || a.IsUnspecified() || s[a]
}

type viaCaddyKey struct{}

// ViaCaddy says whether the request came in through FromCaddy, that is, on Caddy's socket with an
// address Caddy vouched for. The owner-only writes check it, so a path that skipped FromCaddy
// (a wiring mistake, a new listener) can't make an owner write such as dismissing a panel.
func ViaCaddy(r *http.Request) bool {
	v, _ := r.Context().Value(viaCaddyKey{}).(bool)
	return v
}

// FromCaddy wraps the handler for the Unix socket Caddy connects to. The request's address
// becomes the one X-Forwarded-For names; Caddy sets it to the peer it saw and replaces anything
// the client sent, so there must be exactly one header holding exactly one address. Anything
// else did not come from Caddy and is refused. A request from one of self's addresses is let
// through only when selfOK says so (the pushes the cockpit's host sends about itself).
func FromCaddy(self Self, selfOK func(*http.Request) bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		xff := r.Header.Values("X-Forwarded-For")
		if len(xff) != 1 || strings.Contains(xff[0], ",") {
			deny(w, "Caddy sets exactly one X-Forwarded-For address")
			return
		}
		a, err := netip.ParseAddr(strings.TrimSpace(xff[0]))
		if err != nil {
			deny(w, "X-Forwarded-For is not an address")
			return
		}
		a = a.Unmap()
		r = r.WithContext(context.WithValue(r.Context(), viaCaddyKey{}, true))
		r.RemoteAddr = net.JoinHostPort(a.String(), "0")
		if self.Has(a) && !selfOK(r) {
			deny(w, "This machine itself is not the owner. Use the board from your own device.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// OnLoopback wraps a TCP listener's handler in strict mode. A header that names a client is
// refused whatever it says, and so is any route owner says is the owner's alone (such as
// DISMISS and RESTORE, the briefs): a process here could otherwise talk its way in.
func OnLoopback(owner func(*http.Request) bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, h := range []string{"X-Forwarded-For", "Forwarded", "X-Real-Ip"} {
			if len(r.Header.Values(h)) > 0 {
				deny(w, fmt.Sprintf("%s is not believed on this listener", h))
				return
			}
		}
		if owner(r) {
			deny(w, "This route is reachable only through Caddy")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func deny(w http.ResponseWriter, why string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusForbidden)
	fmt.Fprintln(w, why)
}
