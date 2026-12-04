package main

import (
	"context"
	"crypto/subtle"
	"errors"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"cockpit/api/internal/tailnet"
)

// Strict mode (-socket): the cockpit trusts only Caddy (docs/design.md, "Auth").

// isPush is the one thing the cockpit host's own address may do through Caddy: post its own facts.
func isPush(r *http.Request) bool { return r.Method == http.MethodPost && r.URL.Path == "/api/push" }

// PushSecretHeader carries the cockpit host's push secret.
const PushSecretHeader = "X-Cockpit-Push-Secret"

// selfPush says whether a request from the cockpit host's own address may go on: only its own push, and only with the
// push secret. Every process on the cockpit host's network arrives with that address; only cockpit-push.service gets
// the secret (a root 0600 credential), so another process on that host can't file facts as the cockpit's host.
func (s *server) selfPush(r *http.Request) bool {
	if !isPush(r) || s.pushSecret == "" {
		return false
	}
	got := r.Header.Get(PushSecretHeader)
	return subtle.ConstantTimeCompare([]byte(got), []byte(s.pushSecret)) == 1
}

// isOwnerRoute is what only the owner may do, so a TCP listener never serves it: DISMISS and
// RESTORE, the briefs, and what an extension registered with ownerRoute.
func (s *server) isOwnerRoute(r *http.Request) bool {
	p := r.URL.Path
	return strings.HasPrefix(p, "/api/dismiss/") || strings.HasPrefix(p, "/api/restore/") ||
		strings.HasPrefix(p, "/api/brief/") || s.ownerExtra(p)
}

// strictHandlers is the handler for Caddy's socket, where X-Forwarded-For is believed and
// the cockpit host's own addresses may only push, and the one for any loopback TCP listener, where it is
// refused along with the owner-only routes.
func (s *server) strictHandlers(whois tailnet.WhoIs, allow string, self tailnet.Self) (caddy, loopback http.Handler) {
	s.strict = true
	inner := s.handler(whois, allow)
	return tailnet.FromCaddy(self, s.selfPush, inner), tailnet.OnLoopback(s.isOwnerRoute, inner)
}

// serveStrict runs the cockpit on Caddy's socket and, if there is one, a loopback port.
func serveStrict(ctx context.Context, s *server, whois tailnet.WhoIs, allow, socket, selfList, addr string, addrGiven bool, interval time.Duration, checks string) {
	self, err := tailnet.ParseSelf(selfList, true)
	if err != nil {
		log.Fatalf("-self: %v", err)
	}
	ls, err := systemdListeners()
	if err != nil {
		log.Fatalf("socket activation: %v", err)
	}
	if len(ls) == 0 { // no systemd: bind them here
		u, err := bindSocket(socket)
		if err != nil {
			log.Fatalf("-socket: %v", err)
		}
		ls = append(ls, u)
		if addrGiven {
			t, err := net.Listen("tcp", addr)
			if err != nil {
				log.Fatal(err)
			}
			ls = append(ls, t)
		}
	}
	caddyL, loopL, err := strictListeners(ls, socket)
	if err != nil {
		log.Fatalf("listeners: %v", err)
	}
	caddyH, loopH := s.strictHandlers(whois, allow, self)

	var srvs []*http.Server
	run := func(l net.Listener, h http.Handler) {
		srv := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second}
		srvs = append(srvs, srv)
		go func() {
			if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Fatal(err)
			}
		}()
	}
	run(caddyL, caddyH)
	for _, l := range loopL {
		run(l, loopH)
	}
	log.Printf("cockpit: strict mode, Caddy on %s, %d loopback listener(s), checks every %s from %s", socket, len(loopL), interval, checks)
	<-ctx.Done()
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, srv := range srvs {
		srv.Shutdown(shutdown)
	}
}
