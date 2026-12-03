package main

import (
	"context"
	"net/http"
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
