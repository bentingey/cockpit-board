package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPingErrorHidesTheURL(t *testing.T) {
	const secret = "https://hc-ping.example/0b5e3c1e-secret"
	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, secret, nil)
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		t.Fatal("the request should have timed out")
	}
	if !strings.Contains(err.Error(), "0b5e3c1e-secret") {
		t.Fatalf("net/http no longer quotes the URL (%q); this test proves nothing", err)
	}
	if got := pingError(resp, err); strings.Contains(got, "0b5e3c1e") || got == "" {
		t.Errorf("pingError: %q", got)
	}
	if got := pingError(&http.Response{Status: "404 Not Found"}, nil); got != "404 Not Found" {
		t.Errorf("a bad status: %q", got)
	}
}

// A URL on file means the switch is on before the first ping: the board must not show the
// "switch is off" panel after every restart.
func TestSwitchIsOnBeforeTheFirstPing(t *testing.T) {
	dir := t.TempDir()
	on := filepath.Join(dir, "url")
	if err := os.WriteFile(on, []byte("https://hc-ping.example/abc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if h := newHeartbeat(on); h.off() {
		t.Fatalf("off() with a URL on file; state %q", h.state())
	}
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if h := newHeartbeat(empty); !h.off() {
		t.Fatal("on with an empty URL file")
	}
}

// An OK from a ping long ago is not an OK: once the cycles stop, no ping goes out and the
// footer must not keep saying HC OK while the mast says Stalled (review finding 9).
func TestHeartbeatGoesStale(t *testing.T) {
	hc := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer hc.Close()
	url := filepath.Join(t.TempDir(), "url")
	if err := os.WriteFile(url, []byte(hc.URL+"/ping/abc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	h := newHeartbeat(url)
	h.client = hc.Client()
	h.every = 30 * time.Second
	h.now = func() time.Time { return clock }

	h.ping()
	deadline := time.Now().Add(2 * time.Second)
	for h.status.Load() != "OK" && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := h.state(); got != "OK" {
		t.Fatalf("after a good ping: %s", got)
	}
	clock = clock.Add(90 * time.Second)
	if got := h.state(); got != "OK" {
		t.Errorf("three intervals on: %s, want OK", got)
	}
	clock = clock.Add(time.Second)
	if got := h.state(); got != "STALE" {
		t.Errorf("over three intervals on: %s, want STALE", got)
	}

	// The next good ping makes it OK again (once the first has let go of busy).
	deadline = time.Now().Add(2 * time.Second)
	for h.busy.Load() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	h.ping()
	for h.state() != "OK" && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := h.state(); got != "OK" {
		t.Errorf("after the next ping: %s, want OK", got)
	}

	// A failing ping stays FAILING however old, and no URL stays OFF.
	h.status.Store("FAILING")
	clock = clock.Add(time.Hour)
	if got := h.state(); got != "FAILING" {
		t.Errorf("failing: %s", got)
	}
	off := newHeartbeat("")
	off.every = 30 * time.Second
	if got := off.state(); got != "OFF" {
		t.Errorf("no URL: %s", got)
	}
}
