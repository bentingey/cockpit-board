package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cockpit/api/internal/alert"
	"cockpit/api/internal/config"
	"cockpit/api/internal/engine"
	"cockpit/api/internal/history"
	"cockpit/api/internal/tailnet"
)

const (
	laptopAddr    = "100.64.0.1"
	serverTS      = "100.64.0.3"
	rigPushSecret = "push-secret-for-tests"
	forgedHost    = "100.64.0.5" // some other device of the owner's
)

// strictRig is the cockpit as server runs it: Caddy's Unix socket and a loopback port. whois knows
// two devices: laptop (on the allowlist) and server. APP is down, so its panel is there to dismiss.
type strictRig struct {
	s        *server
	e        *engine.Engine
	caddy    *http.Client // dials the socket, and sets X-Forwarded-For as the test says
	loopback string       // http://127.0.0.1:port
}

func newStrictRig(t *testing.T) *strictRig {
	t.Helper()
	dir := t.TempDir()
	checks := filepath.Join(dir, "checks.yaml")
	os.WriteFile(checks, []byte(`
- {name: APP, group: apps, tcp: "h:1"}
- {name: SERVER, group: machines, from: server, fact: up}
- {name: SERVER PUSHES, group: machines, pushes: server, node: nSERVER0001CNTRL}
`), 0o644)
	allow := filepath.Join(dir, "allow.conf")
	os.WriteFile(allow, []byte("person=owner 7\nallow=nLAPTOP owner laptop\n"), 0o644)
	e, err := engine.New(engine.Options{Path: checks, Logf: func(string, ...any) {},
		Probe: func(context.Context, config.Check) engine.Result {
			return engine.Result{State: engine.FAULT, Detail: "down"}
		}})
	if err != nil {
		t.Fatal(err)
	}
	e.Cycle(context.Background())
	hist, _ := history.Open(":memory:")

	s := &server{e: e, hist: hist, pushSecret: rigPushSecret}
	s.alerts, err = alert.New(hist.DB(), func(context.Context, alert.Message) error { return nil }, "http://board", time.Now, t.Logf)
	if err != nil {
		t.Fatal(err)
	}

	whois := func(_ context.Context, addr string) (*tailnet.Who, error) {
		host, _, _ := net.SplitHostPort(addr)
		switch host {
		case laptopAddr:
			return &tailnet.Who{StableID: "nLAPTOP", Name: "laptop", User: 7, ProfileID: 7}, nil
		case serverTS: // server's own node. It is not on the allowlist, and must not be the owner whatever it says.
			return &tailnet.Who{StableID: "nSERVER0001CNTRL", Name: "server", User: 7, ProfileID: 7}, nil
		}
		return nil, errors.New(addr + " is not on the tailnet")
	}
	self, err := tailnet.ParseSelf(serverTS, false)
	if err != nil {
		t.Fatal(err)
	}
	caddyH, loopH := s.strictHandlers(whois, allow, self)

	// Caddy's socket, bound the way the cockpit binds it without systemd.
	sockDir, err := os.MkdirTemp("", "cockpit")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "cockpit.sock")
	ul, err := bindSocket(sock)
	if err != nil {
		t.Fatal(err)
	}
	tl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	caddyL, loopL, err := strictListeners([]net.Listener{ul, tl}, sock)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		l net.Listener
		h http.Handler
	}{{caddyL, caddyH}, {loopL[0], loopH}} {
		srv := &http.Server{Handler: c.h}
		go srv.Serve(c.l)
		t.Cleanup(func() { srv.Close() })
	}
	return &strictRig{s: s, e: e, loopback: "http://" + tl.Addr().String(),
		caddy: &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		}}}}
}

// dismissed says whether APP's panel is off the board, that is whether an owner write got through.
func (r *strictRig) dismissed() bool {
	for _, p := range r.s.board().Problems {
		if p.Row == "apps/APP" {
			return false
		}
	}
	return true
}

// do sends a request; xff are the X-Forwarded-For header values (none for nil); page marks the
// board's own scripts (X-Cockpit).
func do(t *testing.T, c *http.Client, method, url, body string, xff []string, page bool) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	for _, v := range xff {
		req.Header.Add("X-Forwarded-For", v)
	}
	if page {
		req.Header.Set("X-Cockpit", "1")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("Origin", "http://"+req.Host)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out)
}

// A process on server's host network can reach 127.0.0.1 and write any X-Forwarded-For. On the
// loopback listener the header is refused, so it can't pose as one of the owner's devices.
func TestStrictLoopbackRefusesForwardedFor(t *testing.T) {
	r := newStrictRig(t)
	for _, h := range []string{"X-Forwarded-For", "Forwarded", "X-Real-Ip"} {
		req, _ := http.NewRequest("GET", r.loopback+"/api/board", nil)
		req.Header.Set(h, laptopAddr)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 403 || !strings.Contains(string(body), "not believed") {
			t.Errorf("%s on loopback: %d %q, want 403 \"not believed\"", h, resp.StatusCode, body)
		}
	}
	// Without the header the peer is 127.0.0.1, whom tailscaled doesn't know: still no board.
	if c, _ := do(t, http.DefaultClient, "GET", r.loopback+"/api/board", "", nil, false); c != 403 {
		t.Errorf("board on loopback: %d, want 403", c)
	}
}

func TestStrictLoopbackNeverWrites(t *testing.T) {
	r := newStrictRig(t)
	forged := []string{laptopAddr}
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/api/dismiss/apps/APP", ""},
		{"POST", "/api/restore/apps/APP", ""},
		{"GET", "/api/brief/apps/APP", ""},
		{"GET", "/api/brief/all", ""},
	} {
		for _, xff := range [][]string{forged, nil} {
			want := "only through Caddy"
			if xff != nil {
				want = "not believed"
			}
			if code, body := do(t, http.DefaultClient, c.method, r.loopback+c.path, c.body, xff, true); code != 403 || !strings.Contains(body, want) {
				t.Errorf("%s %s on loopback (xff %v): %d %q, want 403 %q", c.method, c.path, xff, code, body, want)
			}
		}
	}
	if r.dismissed() {
		t.Error("a write from the loopback listener got through")
	}
}

// Through Caddy's socket the forwarded address counts, and the owner's writes work.
func TestStrictSocketBelievesCaddy(t *testing.T) {
	r := newStrictRig(t)
	base := "http://cockpit"
	if c, _ := do(t, r.caddy, "GET", base+"/api/board", "", []string{laptopAddr}, false); c != 200 {
		t.Errorf("laptop through Caddy: %d, want 200", c)
	}
	if c, _ := do(t, r.caddy, "GET", base+"/api/board", "", []string{forgedHost}, false); c != 403 {
		t.Errorf("an unknown tailnet address: %d, want 403", c)
	}
	// The page's own checks still hold on the socket.
	if c, _ := do(t, r.caddy, "POST", base+"/api/dismiss/apps/APP", "", []string{laptopAddr}, false); c != 403 || r.dismissed() {
		t.Errorf("dismiss without the page's header: %d, want 403", c)
	}
	if c, body := do(t, r.caddy, "POST", base+"/api/dismiss/apps/APP", "", []string{laptopAddr}, true); c != 200 || !r.dismissed() {
		t.Fatalf("dismiss through Caddy: %d %s", c, body)
	}
}

// Caddy always sets exactly one address. Anything else on the socket did not come from Caddy.
func TestStrictSocketWantsExactlyOneAddress(t *testing.T) {
	r := newStrictRig(t)
	for _, c := range []struct {
		why string
		xff []string
	}{
		{"no header", nil},
		{"two headers, the laptop one first", []string{laptopAddr, forgedHost}},
		{"a list, the laptop one last", []string{forgedHost + ", " + laptopAddr}},
		{"a name", []string{"laptop"}},
		{"empty", []string{""}},
	} {
		if code, _ := do(t, r.caddy, "POST", "http://cockpit/api/dismiss/apps/APP", "", c.xff, true); code != 403 {
			t.Errorf("%s: %d, want 403", c.why, code)
		}
	}
	if r.dismissed() {
		t.Error("a write got through")
	}
}

// server's own address, forwarded by Caddy, is a process on server. Even a WhoIs answer that
// matches the allowlist (here it would: same person) doesn't make it the owner; its only business is
// its own push.
func TestStrictServerIsNotOwner(t *testing.T) {
	r := newStrictRig(t)
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/board"}, {"GET", "/"}, {"GET", "/api/services"}, {"GET", "/api/brief/all"},
		{"POST", "/api/dismiss/apps/APP"}, {"POST", "/api/restore/apps/APP"},
	} {
		if code, _ := do(t, r.caddy, c.method, "http://cockpit"+c.path, `{}`, []string{serverTS}, true); code != 403 {
			t.Errorf("server's address, %s %s: %d, want 403", c.method, c.path, code)
		}
	}
	for _, loop := range []string{"127.0.0.1", "::1", "::ffff:127.0.0.1"} {
		if code, _ := do(t, r.caddy, "GET", "http://cockpit/api/board", "", []string{loop}, false); code != 403 {
			t.Errorf("loopback address %s forwarded: %d, want 403", loop, code)
		}
	}
	push := func(secret string) (int, string) {
		req, _ := http.NewRequest("POST", "http://cockpit/api/push", strings.NewReader(`{"interval": "1m", "facts": {"up": "yes"}}`))
		req.Header.Set("X-Forwarded-For", serverTS)
		if secret != "" {
			req.Header.Set(PushSecretHeader, secret)
		}
		resp, err := r.caddy.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	// server's address is every process on its host network; only the push job holds the secret.
	for _, bad := range []string{"", "wrong", rigPushSecret + "x"} {
		if code, _ := push(bad); code != 403 {
			t.Errorf("server's push with secret %q: %d, want 403", bad, code)
		}
	}
	if _, ok := r.e.Facts().Get("server", "up"); ok {
		t.Error("a push without the secret was stored")
	}
	if code, body := push(rigPushSecret); code != 200 {
		t.Errorf("server's own push: %d %s", code, body)
	}
	if f, ok := r.e.Facts().Get("server", "up"); !ok || f.Value != "yes" {
		t.Errorf("push not stored: %+v", f)
	}
	if r.dismissed() {
		t.Error("a write from server's address got through")
	}
}

// With server's node on the allowlist the board would open to it; Self closes that even then.
func TestStrictSelfBeatsAllowlist(t *testing.T) {
	dir := t.TempDir()
	allow := filepath.Join(dir, "allow.conf")
	os.WriteFile(allow, []byte("person=owner 7\nallow=nSERVER owner server\n"), 0o644)
	e, _ := engine.New(engine.Options{Path: writeChecks(t, dir), Logf: func(string, ...any) {}})
	hist, _ := history.Open(":memory:")
	s := &server{e: e, hist: hist}
	whois := func(context.Context, string) (*tailnet.Who, error) {
		return &tailnet.Who{StableID: "nSERVER", Name: "server", User: 7, ProfileID: 7}, nil
	}
	self, _ := tailnet.ParseSelf(serverTS, false)
	caddyH, _ := s.strictHandlers(whois, allow, self)
	for _, addr := range []string{serverTS, forgedHost} {
		req := httptest.NewRequest("GET", "/api/board", nil)
		req.Header.Set("X-Forwarded-For", addr)
		rec := httptest.NewRecorder()
		caddyH.ServeHTTP(rec, req)
		want := 200
		if addr == serverTS {
			want = 403
		}
		if rec.Code != want {
			t.Errorf("%s: %d, want %d", addr, rec.Code, want)
		}
	}
}

func writeChecks(t *testing.T, dir string) string {
	p := filepath.Join(dir, "checks.yaml")
	os.WriteFile(p, []byte(`[{name: APP, group: apps, tcp: "h:1"}]`), 0o644)
	return p
}

func TestStrictListeners(t *testing.T) {
	dir, _ := os.MkdirTemp("", "cockpit")
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "a.sock")
	u, err := bindSocket(sock)
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()
	if fi, _ := os.Stat(sock); fi.Mode().Perm() != 0o600 {
		t.Errorf("socket mode %o, want 600", fi.Mode().Perm())
	}
	loop, _ := net.Listen("tcp", "127.0.0.1:0")
	defer loop.Close()
	if c, ls, err := strictListeners([]net.Listener{u, loop}, sock); err != nil || c != u || len(ls) != 1 {
		t.Errorf("socket and loopback: %v", err)
	}
	if _, _, err := strictListeners([]net.Listener{loop}, sock); err == nil {
		t.Error("no Unix socket must be refused")
	}
	if _, _, err := strictListeners([]net.Listener{u}, filepath.Join(dir, "other.sock")); err == nil {
		t.Error("a Unix socket at the wrong path must be refused")
	}
	// A listener on a non-loopback address would believe nothing but would serve the tailnet: refuse it.
	if any, err := net.Listen("tcp", "0.0.0.0:0"); err == nil {
		defer any.Close()
		if _, _, err := strictListeners([]net.Listener{u, any}, sock); err == nil {
			t.Error("a listener on every address must be refused")
		}
	}

	// A folder others can open is refused, as is a path that is not a socket.
	loose, _ := os.MkdirTemp("", "cockpit")
	defer os.RemoveAll(loose)
	os.Chmod(loose, 0o755)
	if _, err := bindSocket(filepath.Join(loose, "x.sock")); err == nil {
		t.Error("a folder open to others must be refused")
	}
	file := filepath.Join(dir, "plain")
	os.WriteFile(file, nil, 0o600)
	if _, err := bindSocket(file); err == nil {
		t.Error("a regular file in the socket's place must be refused")
	}
	// A stale socket from an earlier run is replaced.
	u.Close()
	if u2, err := bindSocket(sock); err != nil {
		t.Errorf("rebinding: %v", err)
	} else {
		u2.Close()
	}
}

func TestSystemdListenersIgnoredForOtherPID(t *testing.T) {
	t.Setenv("LISTEN_PID", "1")
	t.Setenv("LISTEN_FDS", "2")
	if ls, err := systemdListeners(); err != nil || ls != nil {
		t.Errorf("sockets meant for another process: %v %v", ls, err)
	}
	if os.Getenv("LISTEN_FDS") != "" {
		t.Error("LISTEN_FDS must be cleared")
	}
}
