package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cockpit/api/internal/alert"
	"cockpit/api/internal/config"
	"cockpit/api/internal/engine"
	"cockpit/api/internal/history"
	"cockpit/api/internal/tailnet"
)

func TestBoardEndpoint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "checks.yaml")
	os.WriteFile(path, []byte(`
- {name: GAME, group: games, tcp: "h:25565"}
- {name: CERT, group: certs, from: oldbox, fact: cert.expires_in, warn_below: 3d}
`), 0o644)
	e, err := engine.New(engine.Options{Path: path, Logf: func(string, ...any) {},
		Probe: func(context.Context, config.Check) engine.Result { return engine.Result{State: engine.GO} }})
	if err != nil {
		t.Fatal(err)
	}
	hist, err := history.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer((&server{e: e, hist: hist}).routes())
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/board")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	var b engine.Board
	if err := json.NewDecoder(resp.Body).Decode(&b); err != nil {
		t.Fatal(err)
	}
	if len(b.Groups) != 2 || b.Groups[0].Name != "games" || b.Groups[1].Rows[0].Where != "oldbox" {
		t.Errorf("shape: %+v", b.Groups)
	}
	if b.State != engine.UNKNOWN {
		t.Errorf("nothing has run yet, board reads %s", b.State)
	}

	if len(b.Groups[0].Rows[0].Strip) != 24 {
		t.Errorf("strip: %v", b.Groups[0].Rows[0].Strip)
	}
	det, err := http.Get(srv.URL + "/api/rows/certs/CERT")
	if err != nil || det.StatusCode != 200 {
		t.Fatalf("detail: %v %v", det.StatusCode, err)
	}
	var d struct {
		Row     engine.Row     `json:"row"`
		History history.Detail `json:"history"`
	}
	json.NewDecoder(det.Body).Decode(&d)
	if d.Row.ID != "certs/CERT" || len(d.History.Days) != 90 {
		t.Errorf("detail: %+v", d)
	}
	if missing, _ := http.Get(srv.URL + "/api/rows/certs/NOPE"); missing.StatusCode != 404 {
		t.Errorf("unknown check: %d", missing.StatusCode)
	}

	post, _ := http.Post(srv.URL+"/api/board", "application/json", nil)
	if post.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d, want 405 (read-only)", post.StatusCode)
	}
}

// With the gate on, the board is shut to devices not on the list, but machines still
// push: pushes are let in by machine name, not by the reader allowlist.
func TestGateLeavesPushOpen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "checks.yaml")
	os.WriteFile(path, []byte(`[{name: DISK, group: backup, from: gamebox, fact: disk.root.used_pct, warn_above: 85}, {name: REPORTING, group: backup, pushes: gamebox, node: nGAMEBOX001CNTRL}]`), 0o644)
	e, err := engine.New(engine.Options{Path: path, Logf: func(string, ...any) {}})
	if err != nil {
		t.Fatal(err)
	}
	hist, _ := history.Open(":memory:")
	whois := func(_ context.Context, addr string) (*tailnet.Who, error) {
		return &tailnet.Who{StableID: "nGAMEBOX001CNTRL", Name: "gamebox", User: 1, ProfileID: 1}, nil
	}
	srv := httptest.NewServer((&server{e: e, hist: hist}).handler(whois, filepath.Join(dir, "missing-allow.conf")))
	defer srv.Close()

	if r, _ := http.Get(srv.URL + "/api/board"); r.StatusCode != 403 {
		t.Errorf("board with no allowlist: %d, want 403", r.StatusCode)
	}
	r, _ := http.Post(srv.URL+"/api/push", "application/json",
		strings.NewReader(`{"interval": "1m", "facts": {"disk.root.used_pct": "19%"}}`))
	if r.StatusCode != 200 {
		t.Errorf("push from gamebox: %d", r.StatusCode)
	}
	if f, ok := e.Facts().Get("gamebox", "disk.root.used_pct"); !ok || f.Value != "19%" {
		t.Errorf("fact not stored: %+v", f)
	}
}

func TestHeartbeat(t *testing.T) {
	var pings atomic.Int32
	hc := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { pings.Add(1) }))
	defer hc.Close()
	url := filepath.Join(t.TempDir(), "url")
	os.WriteFile(url, []byte(hc.URL+"/ping/abc\n"), 0o600)

	h := newHeartbeat(url)
	h.client = hc.Client()
	h.ping()
	deadline := time.Now().Add(2 * time.Second)
	for h.state() != "OK" && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if h.state() != "OK" || pings.Load() != 1 {
		t.Errorf("state %s after %d pings", h.state(), pings.Load())
	}

	if off := newHeartbeat(filepath.Join(t.TempDir(), "none")); off.state() != "OFF" {
		t.Errorf("no URL: %s", off.state())
	}
	empty := filepath.Join(t.TempDir(), "empty")
	os.WriteFile(empty, nil, 0o600)
	if off := newHeartbeat(empty); off.state() != "OFF" {
		t.Errorf("empty file: %s", off.state())
	}
}

func TestAckBriefServices(t *testing.T) {
	path := filepath.Join(t.TempDir(), "checks.yaml")
	os.WriteFile(path, []byte(`
- name: APP
  group: apps
  checks:
    - {name: page, tcp: "h:1", on: server, about: the web app, units: [app]}
    - {name: sync, from: server, fact: app.sync, expect: ok, about: the sync job}
`), 0o644)
	e, err := engine.New(engine.Options{Path: path, Logf: func(string, ...any) {},
		Probe: func(context.Context, config.Check) engine.Result { return engine.Result{State: engine.GO} }})
	if err != nil {
		t.Fatal(err)
	}
	hist, _ := history.Open(":memory:")
	e.Facts().Replace("server", map[string]any{"app.sync": "broken", "units": "2"}, nil,
		map[string][]string{"units": {"app\tup\t", "stray\tup\t"}}, time.Now(), time.Minute)
	e.Cycle(context.Background())
	time.Sleep(50 * time.Millisecond)
	alerts, err := alert.New(hist.DB(), nil, "https://cockpit.example", time.Now, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	alerts.Observe(e.Board()) // opens the incident
	srv := httptest.NewServer((&server{e: e, hist: hist, alerts: alerts}).routes())
	defer srv.Close()

	brief, _ := http.Get(srv.URL + "/api/brief/apps/APP")
	body, _ := io.ReadAll(brief.Body)
	for _, want := range []string{"# Cockpit row apps/APP: FAULT", "The sync job has stopped (broken).",
		"[FAULT] sync (fact app.sync from server)", "- stray: up", "(no row)", "\n## Where to look\n"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("brief lacks %q:\n%s", want, body)
		}
	}

	var svc engine.Services
	r, _ := http.Get(srv.URL + "/api/services")
	json.NewDecoder(r.Body).Decode(&svc)
	if svc.NoRow != 1 || svc.Machines[0].Units[0].Row != "APP" {
		t.Errorf("services: %+v", svc)
	}

	ack := func(h map[string]string) int {
		req, _ := http.NewRequest("POST", srv.URL+"/api/dismiss/apps/APP", nil)
		for k, v := range h {
			req.Header.Set(k, strings.ReplaceAll(v, "SELF", "http://"+req.Host))
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode
	}
	if c := ack(nil); c != 403 {
		t.Errorf("ack without the header: %d", c)
	}
	if c := ack(map[string]string{"X-Cockpit": "1", "Sec-Fetch-Site": "cross-site"}); c != 403 {
		t.Errorf("cross-site ack: %d", c)
	}
	if c := ack(map[string]string{"X-Cockpit": "1", "Origin": "https://evil.example"}); c != 403 {
		t.Errorf("foreign origin: %d", c)
	}
	// A script on this machine sends neither of the browser's own headers; both are required.
	if c := ack(map[string]string{"X-Cockpit": "1"}); c != 403 {
		t.Errorf("no Origin, no Sec-Fetch-Site: %d", c)
	}
	if c := ack(map[string]string{"X-Cockpit": "1", "Origin": "SELF"}); c != 403 {
		t.Errorf("no Sec-Fetch-Site: %d", c)
	}
	if c := ack(map[string]string{"X-Cockpit": "1", "Sec-Fetch-Site": "same-origin"}); c != 403 {
		t.Errorf("no Origin: %d", c)
	}
	if c := ack(map[string]string{"X-Cockpit": "1", "Sec-Fetch-Site": "same-origin", "Origin": "SELF"}); c != 200 {
		t.Errorf("dismiss from the page: %d", c)
	}
	var board struct {
		State     string           `json:"state"`
		Problems  []engine.Problem `json:"problems"`
		Dismissed []engine.Problem `json:"dismissed"`
	}
	r, _ = http.Get(srv.URL + "/api/board")
	json.NewDecoder(r.Body).Decode(&board)
	if len(board.Problems) != 0 || len(board.Dismissed) != 1 || !board.Dismissed[0].Acked {
		t.Errorf("after the dismiss: %+v", board)
	}
	brief, _ = http.Get(srv.URL + "/api/brief/apps/APP")
	body, _ = io.ReadAll(brief.Body)
	if !strings.Contains(string(body), "(This panel was dismissed;") || !strings.Contains(string(body), "The sync job has stopped") {
		t.Errorf("dismissed brief:\n%s", body)
	}
	req, _ := http.NewRequest("POST", srv.URL+"/api/restore/apps/APP", nil)
	req.Header.Set("X-Cockpit", "1")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Origin", "http://"+req.Host)
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != 200 {
		t.Errorf("restore: %d", resp.StatusCode)
	}
	r, _ = http.Get(srv.URL + "/api/board")
	json.NewDecoder(r.Body).Decode(&board)
	if len(board.Problems) != 1 {
		t.Errorf("after the restore: %+v", board)
	}
}

func TestCombinedBrief(t *testing.T) {
	path := filepath.Join(t.TempDir(), "checks.yaml")
	os.WriteFile(path, []byte(`
- {name: APP, group: apps, tcp: "h:1", about: the web app}
- {name: SITE, group: apps, tcp: "h:2", about: the website}
- {name: SENSORS, group: apps, tcp: "h:3", about: the sensors}
`), 0o644)
	e, err := engine.New(engine.Options{Path: path, Logf: func(string, ...any) {},
		Probe: func(_ context.Context, c config.Check) engine.Result {
			if c.Target == "h:3" {
				return engine.Result{State: engine.GO}
			}
			return engine.Result{State: engine.FAULT, Detail: "refused"}
		}})
	if err != nil {
		t.Fatal(err)
	}
	hist, _ := history.Open(":memory:")
	e.Cycle(context.Background())
	time.Sleep(50 * time.Millisecond)
	srv := httptest.NewServer((&server{e: e, hist: hist}).routes())
	defer srv.Close()

	resp, _ := http.Get(srv.URL + "/api/brief/all")
	b, _ := io.ReadAll(resp.Body)
	body := string(b)
	for _, want := range []string{"# Cockpit: 2 current problems", "## Problem 1 of 2", "## Problem 2 of 2",
		"# Cockpit row apps/SITE: FAULT", "# Cockpit row apps/APP: FAULT", "GET /api/brief/all on the board"} {
		if !strings.Contains(body, want) {
			t.Errorf("combined brief lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "SENSORS") || strings.Count(body, "## Where to look") != 1 {
		t.Errorf("combined brief has the healthy row or repeats the footer:\n%s", body)
	}
}
