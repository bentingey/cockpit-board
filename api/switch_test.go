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

// A cockpit with no ping URL says so in a FAULT panel: on the served board, under a window,
// in the brief, and dismissible. With a URL there is none.
func TestNoSwitchIsAPanel(t *testing.T) {
	const checks = `[{name: A, group: g, tcp: "h:1"}]`
	clock := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	run := func(off bool) (*run, *server) {
		r := start(t, t.TempDir(), checks, now, answer(engine.GO), nil, func(o *engine.Options) { o.NoSwitch = off })
		r.e.Cycle(context.Background())
		waitFor(t, func() bool { return r.e.Board().Groups[0].Rows[0].CheckedAt != nil })
		return r, &server{e: r.e, hist: r.hist, alerts: r.alerts, maintenance: r.store}
	}

	_, on := run(false)
	if b := on.board(); len(b.Problems) != 0 || b.State != engine.GO {
		t.Errorf("with the switch: %s %+v", b.State, b.Problems)
	}

	r, s := run(true)
	b := s.board()
	if len(b.Problems) != 1 || b.Problems[0].Row != engine.SwitchRow || b.State != engine.FAULT || b.Counts["FAULT"] != 1 || b.Counts["HOLD"] != 0 || b.Counts["GO"] != 1 {
		t.Fatalf("%s %v %+v", b.State, b.Counts, b.Problems)
	}

	for path, want := range map[string]string{
		"/api/brief/" + engine.SwitchRow: "healthchecks_url",
		"/api/brief/all":                 "## Problem 1 of 1",
	} {
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s %d:\n%s", path, w.Code, w.Body.String())
		}
	}

	// A window over some row rebuilds the panels; this one stays.
	covered := r.e.Board()
	covered.Maintain(engine.Maintenance{"g/A": clock.Add(time.Hour)})
	if len(covered.Problems) != 1 || covered.State != engine.FAULT {
		t.Errorf("under maintenance: %s %+v", covered.State, covered.Problems)
	}

	if err := r.alerts.Dismiss(b.Problems[0]); err != nil {
		t.Fatal(err)
	}
	r.observe(t)
	b = s.board()
	if len(b.Problems) != 0 || len(b.Dismissed) != 1 || b.State != engine.GO || b.Counts["FAULT"] != 0 {
		t.Errorf("dismissed: %s %v %+v", b.State, b.Counts, b.Problems)
	}
}

// No ping URL pages the phone once the panel has lasted; a URL on file, with no ping yet
// (every restart), never does.
func TestNoSwitchPagesButBootDoesNot(t *testing.T) {
	const checks = `[{name: A, group: g, tcp: "h:1"}]`
	for _, tc := range []struct {
		name     string
		urlFile  string // contents of the Healthchecks URL file
		messages int
	}{
		{"no URL on file", "", 1},
		{"URL on file, no ping yet", "https://hc-ping.example/abc\n", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			clock := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
			now := func() time.Time { return clock }
			urlFile := filepath.Join(dir, "healthchecks_url")
			if err := os.WriteFile(urlFile, []byte(tc.urlFile), 0o600); err != nil {
				t.Fatal(err)
			}
			hb := newHeartbeat(urlFile) // as main wires it: NoSwitch is hb.off()
			r := start(t, dir, checks, now, answer(engine.GO), nil, func(o *engine.Options) { o.NoSwitch = hb.off() })
			var sent []string
			var err error
			r.alerts, err = alert.New(r.hist.DB(), func(_ context.Context, m alert.Message) error {
				sent = append(sent, m.Title+": "+m.Body)
				return nil
			}, "http://board", now, t.Logf)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range []time.Duration{0, alert.Wait} {
				clock = clock.Add(d)
				r.e.Cycle(context.Background())
				waitFor(t, func() bool {
					c := r.e.Board().Groups[0].Rows[0].CheckedAt
					return c != nil && c.Equal(clock)
				})
				r.observe(t)
				r.alerts.Wait()
			}
			if len(sent) != tc.messages || tc.messages == 1 && !strings.HasPrefix(sent[0], "Cockpit: HEARTBEAT") {
				t.Errorf("messages %q, want %d", sent, tc.messages)
			}
		})
	}
}
