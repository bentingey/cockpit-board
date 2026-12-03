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

	"cockpit/api/internal/alert"
	"cockpit/api/internal/engine"
)

// A checks.yaml that fails to reload is a FAULT panel: on the served board, in the brief,
// on the phone once it has lasted, silent once dismissed until the error changes, and over
// when the file loads.
func TestConfigErrorFromReloadToPhone(t *testing.T) {
	const checks = `[{name: A, group: g, tcp: "h:1"}]`
	dir := t.TempDir()
	clock := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	r := start(t, dir, checks, now, answer(engine.GO), nil)
	var sent []string
	var err error
	r.alerts, err = alert.New(r.hist.DB(), func(_ context.Context, m alert.Message) error {
		sent = append(sent, m.Title+": "+m.Body)
		return nil
	}, "http://board", now, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	s := &server{e: r.e, hist: r.hist, alerts: r.alerts, maintenance: r.store}

	mtime := time.Now()
	write := func(yaml string) {
		t.Helper()
		path := filepath.Join(dir, "checks.yaml")
		if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
			t.Fatal(err)
		}
		mtime = mtime.Add(time.Minute)
		os.Chtimes(path, mtime, mtime)
	}
	step := func(d time.Duration, messages int) engine.Board {
		t.Helper()
		clock = clock.Add(d)
		r.e.Cycle(context.Background())
		waitFor(t, func() bool {
			c := r.e.Board().Groups[0].Rows[0].CheckedAt
			return c != nil && c.Equal(clock)
		})
		r.observe(t)
		r.alerts.Wait()
		if len(sent) != messages {
			t.Fatalf("%d messages, want %d: %q", len(sent), messages, sent)
		}
		return s.board()
	}

	step(0, 0)
	write(`[{name: A, group: g, warn_bellow: 3}]`)
	failedAt := clock.Add(30 * time.Second)
	b := step(30*time.Second, 0)
	if len(b.Problems) != 1 || b.State != engine.FAULT || b.Counts["FAULT"] != 1 || b.Counts["GO"] != 1 {
		t.Fatalf("%s %v %+v", b.State, b.Counts, b.Problems)
	}
	p := b.Problems[0]
	if p.Row != engine.ConfigRow || !strings.Contains(p.Body, "warn_bellow") || !p.Since.Equal(failedAt) {
		t.Errorf("panel %+v", p)
	}

	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/brief/"+engine.ConfigRow, nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "warn_bellow") || !strings.Contains(w.Body.String(), "journalctl -u cockpit") {
		t.Errorf("brief %d:\n%s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	s.routes().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/brief/all", nil))
	if !strings.Contains(w.Body.String(), "## Problem 1 of 1") {
		t.Errorf("brief all:\n%s", w.Body.String())
	}

	step(alert.Wait, 1)
	if !strings.HasPrefix(sent[0], "Cockpit: CONFIG") {
		t.Errorf("alert %q", sent[0])
	}

	// A window over some row rebuilds the panels; this one stays.
	covered := r.e.Board()
	covered.Maintain(engine.Maintenance{"g/A": clock.Add(time.Hour), "server": clock.Add(time.Hour)})
	if len(covered.Problems) != 1 || covered.State != engine.FAULT {
		t.Errorf("under maintenance: %s %+v", covered.State, covered.Problems)
	}

	if err := r.alerts.Dismiss(p); err != nil {
		t.Fatal(err)
	}
	b = step(time.Minute, 1)
	if len(b.Problems) != 0 || len(b.Dismissed) != 1 || b.State != engine.GO || b.Counts["FAULT"] != 0 {
		t.Errorf("dismissed: %s %v %+v", b.State, b.Counts, b.Problems)
	}

	write(`[{name: A, group: g, nonsense: 1}]`)
	b = step(time.Minute, 1)
	if len(b.Problems) != 1 || !b.Problems[0].Since.Equal(failedAt) {
		t.Errorf("a different error brings the panel back, as old as the first: %+v", b.Problems)
	}

	write(checks)
	b = step(time.Minute, 2)
	if len(b.Problems) != 0 || len(b.Dismissed) != 0 || b.State != engine.GO || !strings.Contains(sent[1], "Back after") {
		t.Errorf("fixed: %s %+v, %q", b.State, b.Problems, sent)
	}
}
