package main

import (
	"context"
	"io"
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
)

const maintChecks = `
- name: GAME
  group: games
  checks:
    - name: server
      tcp: 127.0.0.1:1
      on: gamebox
    - name: bridge
      tcp: 127.0.0.1:2
      on: gamebox
`

func TestMaintenanceCommand(t *testing.T) {
	dir := t.TempDir()
	checks := filepath.Join(dir, "checks.yaml")
	if err := os.WriteFile(checks, []byte(maintChecks), 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 6, 13, 0, 0, 0, time.UTC)
	run := func(at time.Time, args ...string) (string, error) {
		var out strings.Builder
		err := maintenance(append([]string{"-checks", checks}, args...), &out, at)
		return out.String(), err
	}
	for _, bad := range [][]string{
		{"start", "25h", "gamebox"},
		{"start", "2d", "gamebox"},
		{"start", "0s", "gamebox"},
		{"start", "soon", "gamebox"},
		{"start", "15m"},
		{"start", "15m", "gamebox", "games/NOPE"},
		{"end", "gamebox"},
		{"stop"},
	} {
		if _, err := run(now, bad...); err == nil {
			t.Errorf("%v: accepted", bad)
		}
	}
	if out, err := run(now, "list"); err != nil || out != "no open windows\n" {
		t.Fatalf("list after refusals: %q, %v", out, err)
	}
	if _, err := run(now, "start", "24h", "gamebox"); err != nil {
		t.Fatalf("24h: %v", err)
	}
	if _, err := run(now, "start", "15m", "games/GAME"); err != nil {
		t.Fatal(err)
	}
	out, err := run(now, "list")
	if err != nil || !strings.Contains(out, "gamebox: maintenance until Mon Dec 7 1:00 PM UTC") ||
		!strings.Contains(out, "games/GAME: maintenance until Sun Dec 6 1:15 PM UTC") {
		t.Fatalf("list: %q, %v", out, err)
	}
	// Expired windows are not listed.
	if out, _ := run(now.Add(15*time.Minute), "list"); strings.Contains(out, "games/GAME") {
		t.Fatalf("expired window listed: %q", out)
	}
	if _, err := run(now, "end", "gamebox"); err != nil {
		t.Fatal(err)
	}
	m, err := readMaintenance(maintenancePath(checks), now)
	if err != nil || len(m) != 1 || m["games/GAME"].IsZero() {
		t.Fatalf("after end gamebox: %v, %v", m, err)
	}
	if _, err := run(now, "end"); err != nil {
		t.Fatal(err)
	}
	if out, _ := run(now, "list"); out != "no open windows\n" {
		t.Fatalf("after end: %q", out)
	}
	if info, err := os.Stat(maintenancePath(checks)); err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("store mode: %v, %v", info.Mode(), err)
	}
}

// The command's store reaches the served board and the brief.
func TestMaintenanceOnTheServedBoard(t *testing.T) {
	dir := t.TempDir()
	checks := filepath.Join(dir, "checks.yaml")
	if err := os.WriteFile(checks, []byte(maintChecks), 0o644); err != nil {
		t.Fatal(err)
	}
	e, err := engine.New(engine.Options{Path: checks, Interval: time.Hour, Logf: func(string, ...any) {},
		Probe: func(context.Context, config.Check) engine.Result { return engine.Result{State: engine.FAULT} }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	go e.Run(ctx)
	for deadline := time.Now().Add(5 * time.Second); e.Board().State != engine.FAULT; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no first cycle")
		}
	}
	hist, err := history.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer hist.Close()
	s := &server{e: e, hist: hist, maintenance: maintenancePath(checks)}
	if b := s.board(); len(b.Problems) != 1 || len(b.Maintenance) != 0 {
		t.Fatalf("before: %+v", b.Problems)
	}
	if err := maintenance([]string{"-checks", checks, "start", "15m", "gamebox"}, io.Discard, time.Now()); err != nil {
		t.Fatal(err)
	}
	b := s.board()
	if len(b.Problems) != 0 || len(b.Maintenance) != 1 || b.State != engine.GO || b.Counts["MAINT"] != 1 {
		t.Fatalf("during: %s %v %+v", b.State, b.Counts, b.Maintenance)
	}
	row := b.Groups[0].Rows[0]
	text := brief(b, row, history.Detail{}, engine.Services{}, time.Now())
	if !strings.Contains(text, "Planned maintenance covers") || !strings.Contains(text, "[MAINT] server") {
		t.Fatalf("brief:\n%s", text)
	}
	if err := maintenance([]string{"-checks", checks, "end"}, io.Discard, time.Now()); err != nil {
		t.Fatal(err)
	}
	if b := s.board(); len(b.Problems) != 1 || b.State != engine.FAULT {
		t.Fatalf("after: %s %+v", b.State, b.Problems)
	}
}

const halfChecks = `
- name: GAME
  group: games
  checks:
    - {name: server, tcp: "h:1", on: gamebox}
    - {name: disk, from: laptop, fact: disk.pct, warn_above: 85, fault_above: 95, on: laptop}
`

// DISMISS on a half-covered row dismisses the panel the owner saw, not the FAULT behind the
// window: that one still has its panel and pages once the window is over.
func TestDismissDuringMaintenance(t *testing.T) {
	checks := filepath.Join(t.TempDir(), "checks.yaml")
	if err := os.WriteFile(checks, []byte(halfChecks), 0o644); err != nil {
		t.Fatal(err)
	}
	e, err := engine.New(engine.Options{Path: checks, Logf: func(string, ...any) {},
		Probe: func(context.Context, config.Check) engine.Result { return engine.Result{State: engine.FAULT} }})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Facts().Replace("laptop", map[string]any{"disk.pct": 90.0}, nil, nil, time.Now(), time.Minute); err != nil {
		t.Fatal(err)
	}
	e.Cycle(context.Background())
	waitFor(t, func() bool { return e.Board().State == engine.FAULT })
	hist, err := history.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer hist.Close()
	clock := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) // outside quiet hours
	sent := 0
	alerts, err := alert.New(hist.DB(), func(context.Context, alert.Message) error { sent++; return nil },
		"http://board", func() time.Time { return clock }, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	s := &server{e: e, hist: hist, alerts: alerts, maintenance: maintenancePath(checks)}
	srv := httptest.NewServer(s.routes())
	defer srv.Close()
	command := func(args ...string) {
		t.Helper()
		if err := maintenance(append([]string{"-checks", checks}, args...), io.Discard, time.Now()); err != nil {
			t.Fatal(err)
		}
	}

	command("start", "15m", "gamebox")
	if b := s.board(); len(b.Problems) != 1 || b.Problems[0].State != engine.HOLD {
		t.Fatalf("during: %+v", b.Problems)
	}
	req, _ := http.NewRequest("POST", srv.URL+"/api/dismiss/games/GAME", nil)
	req.Header.Set("X-Cockpit", "1")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Origin", srv.URL)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("dismiss: %v %v", resp, err)
	}
	b := s.board()
	if len(b.Problems) != 0 || len(b.Dismissed) != 1 || b.Dismissed[0].State != engine.HOLD {
		t.Fatalf("after the dismiss: panels %+v, dismissed %+v", b.Problems, b.Dismissed)
	}

	command("end")
	for range 2 {
		alerts.Observe(s.board())
		alerts.Wait()
		clock = clock.Add(alert.Wait)
	}
	b = s.board()
	if len(b.Problems) != 1 || b.Problems[0].State != engine.FAULT || len(b.Dismissed) != 0 {
		t.Errorf("after the window: panels %+v, dismissed %+v", b.Problems, b.Dismissed)
	}
	if sent != 1 {
		t.Errorf("%d alerts after the window, want 1", sent)
	}
}

// The cap holds where windows are read, whatever wrote the store, and across renewals.
func TestMaintenanceCapOnRead(t *testing.T) {
	dir := t.TempDir()
	checks := filepath.Join(dir, "checks.yaml")
	if err := os.WriteFile(checks, []byte(maintChecks), 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 6, 13, 0, 0, 0, time.UTC)
	run := func(at time.Time, args ...string) (string, error) {
		var out strings.Builder
		err := maintenance(append([]string{"-checks", checks}, args...), &out, at)
		return out.String(), err
	}
	for name, store := range map[string]string{
		"end far off": `{"gamebox": {"since": "2026-12-06T13:00:00Z", "until": "2099-01-01T00:00:00Z"}}`,
		"old start":   `{"gamebox": {"since": "2026-12-01T13:00:00Z", "until": "2026-12-06T14:00:00Z"}}`,
		"far ahead":   `{"gamebox": {"since": "2098-12-31T00:00:00Z", "until": "2099-01-01T00:00:00Z"}}`,
		"no start":    `{"gamebox": {"until": "2026-12-06T14:00:00Z"}}`,
	} {
		if err := os.WriteFile(maintenancePath(checks), []byte(store), 0o644); err != nil {
			t.Fatal(err)
		}
		m, err := readMaintenance(maintenancePath(checks), now)
		if len(m) != 0 || err == nil || !strings.Contains(err.Error(), "gamebox") {
			t.Errorf("%s: covers %v, error %v", name, m, err)
		}
		if out, err := run(now, "list"); err != nil || !strings.Contains(out, "gamebox: ignored") {
			t.Errorf("%s: list %q, %v", name, out, err)
		}
		if _, err := run(now, "end", "gamebox"); err != nil {
			t.Errorf("%s: end: %v", name, err)
		}
	}

	// A renewal keeps the start: 24h of cover in all, then it ends.
	if _, err := run(now, "start", "20h", "gamebox"); err != nil {
		t.Fatal(err)
	}
	if _, err := run(now.Add(10*time.Hour), "start", "14h", "gamebox"); err != nil {
		t.Fatalf("renewal up to 24h: %v", err)
	}
	if _, err := run(now.Add(20*time.Hour), "start", "5h", "gamebox", "games/GAME"); err == nil {
		t.Error("renewed past 24h of cover")
	}
	later := now.Add(20 * time.Hour)
	m, err := readMaintenance(maintenancePath(checks), later)
	if err != nil || len(m) != 1 || !m["gamebox"].Equal(now.Add(24*time.Hour)) {
		t.Errorf("after the refusal: %v, %v", m, err)
	}
	// Once it is over, the next window is a new one.
	if _, err := run(now.Add(24*time.Hour), "start", "24h", "gamebox"); err != nil {
		t.Errorf("after the window: %v", err)
	}
}

// The path main wires, from the command's store to the phone: a window holds back what it
// covers, an uncovered FAULT on the same row still pages, and what is still down when the
// window ends pages after the usual wait, folded rows under their machine.
func TestMaintenanceFromStoreToPhone(t *testing.T) {
	const checks = `
- name: GAME
  group: games
  checks:
    - {name: server, tcp: "h:1", on: gamebox}
    - {name: disk, from: laptop, fact: disk.pct, warn_above: 85, fault_above: 95, on: laptop}
- {name: LOBBY, group: games, tcp: "h:2", on: gamebox}
- {name: GAMEBOX, group: machines, checks: [{name: ssh, tcp: "gamebox:22", reach: true, on: gamebox}]}
`
	dir := t.TempDir()
	clock := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	r := start(t, dir, checks, now, answer(engine.FAULT), nil)
	var sent []string
	var err error
	r.alerts, err = alert.New(r.hist.DB(), func(_ context.Context, m alert.Message) error {
		sent = append(sent, m.Title+": "+m.Body)
		return nil
	}, "http://board", now, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	if err := maintenance([]string{"-checks", filepath.Join(dir, "checks.yaml"), "start", "15m", "gamebox"}, io.Discard, clock); err != nil {
		t.Fatal(err)
	}

	// step moves the clock on, gets a fresh answer to everything and observes it.
	step := func(d time.Duration, messages int) {
		t.Helper()
		clock = clock.Add(d)
		if err := r.e.Facts().Replace("laptop", map[string]any{"disk.pct": 99.0}, nil, nil, clock, time.Minute); err != nil {
			t.Fatal(err)
		}
		r.e.Cycle(context.Background())
		waitFor(t, func() bool {
			saved, err := r.hist.Results()
			fresh := 0
			for _, s := range saved {
				if s.Result.CheckedAt.Equal(clock) {
					fresh++
				}
			}
			return err == nil && fresh == 3
		})
		r.observe(t)
		r.alerts.Wait()
		if len(sent) != messages {
			t.Fatalf("%s: %d messages, want %d: %q", clock.Format("15:04:05"), len(sent), messages, sent)
		}
	}
	step(0, 0)
	step(alert.Wait, 1) // the disk, which no window covers
	if !strings.HasPrefix(sent[0], "Cockpit: GAME") {
		t.Errorf("during the window: %q", sent[0])
	}
	step(10*time.Minute-time.Second, 1)
	step(time.Second, 1) // the window is over: the wait starts here
	step(alert.Wait-time.Second, 1)
	step(time.Second, 2)
	if !strings.HasPrefix(sent[1], "Cockpit: GAMEBOX") || !strings.Contains(sent[1], "Also affected: LOBBY") {
		t.Errorf("after the window: %q", sent[1])
	}
	var n int
	if err := r.hist.DB().QueryRow(`SELECT count(*) FROM changes WHERE check_id = 'games/LOBBY' AND to_state = 'MAINT'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("LOBBY recorded under maintenance %d times (%v)", n, err)
	}
}
