package main

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"cockpit/api/internal/alert"
	"cockpit/api/internal/config"
	"cockpit/api/internal/engine"
	"cockpit/api/internal/history"
)

const restartChecks = `
- {name: PULL, group: apps, tcp: "h:1"}
- {name: DISK, group: apps, from: box, fact: disk.pct, warn_above: 85, fault_above: 95}
- {name: BOX, group: machines, checks: [{name: reporting, pushes: box}]}
`

// run is one life of the cockpit on a database that outlives it.
type run struct {
	store  string // the maintenance store
	e      *engine.Engine
	hist   *history.History
	alerts *alert.Alerter

	// mu orders the engine's saves against closing the database: closed is set under it
	// before the close, so a save finishes first or doesn't happen.
	mu     sync.Mutex
	closed bool
}

// save runs a write of the engine's unless the database is closed.
func (r *run) save(t *testing.T, write func() error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	if err := write(); err != nil {
		t.Error(err)
	}
}

// close closes the database after any save under way.
func (r *run) close() {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.hist.Close()
}

// runEngine runs the engine's own loop until the test ends. Run returns on cancel without
// waiting for the checks its last cycle started, so the cleanup stops it and then closes the
// database through close: a check that answers after Run returned can't write to a closed one.
func (r *run) runEngine(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.e.Run(ctx); close(done) }()
	// Cleanups run last-in first-out: this one runs before start's.
	t.Cleanup(func() { cancel(); <-done; r.close() })
}

// start does what main does, up to the first cycle.
func start(t *testing.T, dir, checks string, now func() time.Time, probe engine.Prober, after func(*run), opts ...func(*engine.Options)) *run {
	t.Helper()
	path := filepath.Join(dir, "checks.yaml")
	if err := os.WriteFile(path, []byte(checks), 0o644); err != nil {
		t.Fatal(err)
	}
	hist, err := history.Open(filepath.Join(dir, "cockpit.db"))
	if err != nil {
		t.Fatal(err)
	}
	r := &run{store: maintenancePath(path), hist: hist}
	t.Cleanup(r.close)
	quiet := func(string, ...any) {}
	alerts, err := alert.New(hist.DB(), nil, "http://board", now, quiet)
	if err != nil {
		t.Fatal(err)
	}
	facts := engine.NewFactStore()
	if err := hist.RestorePushes(facts); err != nil {
		t.Fatal(err)
	}
	facts.OnReplace(func(from string, p engine.Push, f map[string]engine.Fact) {
		r.save(t, func() error { return hist.SavePush(from, p, f) })
	})
	r.alerts = alerts
	o := engine.Options{Path: path, Now: now, Probe: probe, Facts: facts, Logf: quiet,
		OnResult: func(s engine.Saved) {
			r.save(t, func() error { return hist.SaveResult(s) })
		},
		AfterCycle: func() {
			if after != nil {
				after(r)
			}
		}}
	for _, opt := range opts {
		opt(&o)
	}
	r.e, err = engine.New(o)
	if err != nil {
		t.Fatal(err)
	}
	restoreState(hist, r.e)
	return r
}

// observe is what main does after a cycle. It returns the board as the engine has it,
// without the windows.
func (r *run) observe(t *testing.T) engine.Board {
	t.Helper()
	observeCycle(r.e, r.hist, r.alerts, r.store)
	return r.e.Board()
}

func (r *run) served(t *testing.T) engine.Board {
	t.Helper()
	b := r.e.Board()
	if err := r.hist.Annotate(&b); err != nil {
		t.Fatal(err)
	}
	r.alerts.Annotate(&b)
	return b
}

func states(b engine.Board) map[string]engine.State {
	out := map[string]engine.State{}
	for _, g := range b.Groups {
		for _, r := range g.Rows {
			out[r.ID] = r.State
		}
	}
	return out
}

func rowOf(t *testing.T, b engine.Board, id string) engine.Row {
	t.Helper()
	r, ok := findRow(b, id)
	if !ok {
		t.Fatalf("no row %s", id)
	}
	return r
}

func answer(s engine.State) engine.Prober {
	return func(context.Context, config.Check) engine.Result { return engine.Result{State: s, Detail: "refused"} }
}

// blocked doesn't answer until release is closed (never, if it is nil) or its context ends.
func blocked(release <-chan struct{}, s engine.State) engine.Prober {
	return func(ctx context.Context, c config.Check) engine.Result {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return answer(s)(ctx, c)
	}
}

// firstRun is a life that ends with PULL down and dismissed, DISK on HOLD and box
// reporting.
func firstRun(t *testing.T, dir string, now func() time.Time) engine.Board {
	t.Helper()
	r := start(t, dir, restartChecks, now, answer(engine.FAULT), nil)
	if err := r.e.Facts().Replace("box", map[string]any{"disk.pct": 90.0}, nil, nil, now(), time.Minute); err != nil {
		t.Fatal(err)
	}
	r.e.Cycle(context.Background())
	waitFor(t, func() bool { saved, _ := r.hist.Results(); return len(saved) == 1 })
	b := r.observe(t)
	for _, p := range b.Problems {
		if p.Row == "apps/PULL" {
			if err := r.alerts.Dismiss(p); err != nil {
				t.Fatal(err)
			}
		}
	}
	served := r.served(t)
	r.close()
	return served
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
	}
}

// A restart shows the states the board had, and keeps the dismissals and "since", while
// the first pulls are still on their way.
func TestRestartKeepsStates(t *testing.T) {
	dir := t.TempDir()
	clock := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	before := firstRun(t, dir, now)

	clock = clock.Add(20 * time.Second)
	r := start(t, dir, restartChecks, now, blocked(nil, engine.FAULT), nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel() // a cancelled check records nothing

	atStart := r.served(t) // served before any cycle
	r.e.Cycle(ctx)
	r.observe(t)
	for _, b := range []engine.Board{atStart, r.served(t)} {
		for id, want := range states(before) {
			got := rowOf(t, b, id)
			if got.State != want || !got.Since.Equal(rowOf(t, before, id).Since) {
				t.Errorf("%s: %s since %s, before the restart %s since %s", id, got.State, got.Since, want, rowOf(t, before, id).Since)
			}
		}
		if len(b.Dismissed) != 1 || len(b.Problems) != 1 || b.Problems[0].Row != "apps/DISK" {
			t.Errorf("panels %+v, dismissed %+v", b.Problems, b.Dismissed)
		}
	}
}

// Down for longer than the staleness rules allow: a pulled check is not restored, and a
// machine that was reporting gets one push interval before its silence counts.
func TestRestartDropsWhatIsOverdue(t *testing.T) {
	dir := t.TempDir()
	clock := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	firstRun(t, dir, now)

	clock = clock.Add(4 * time.Minute)
	r := start(t, dir, restartChecks, now, answer(engine.GO), nil)
	b := r.served(t)
	for id, got := range states(b) {
		if got != engine.UNKNOWN {
			t.Errorf("%s: %s, want UNKNOWN", id, got)
		}
	}
	if len(b.Problems) != 0 {
		t.Errorf("panels before anything had time to answer: %+v", b.Problems)
	}

	// box stays silent for its interval: now it counts.
	clock = clock.Add(time.Minute)
	stopped, stop := context.WithCancel(context.Background())
	stop() // only the facts are judged; the pull must not outlive the test
	r.e.Cycle(stopped)
	b = r.served(t)
	if got := rowOf(t, b, "machines/BOX").State; got != engine.FAULT {
		t.Errorf("machines/BOX after the wait: %s", got)
	}
}

// After a long outage history and alerts wait for a held machine, and see nothing of the
// silence if it pushes in time.
func TestLongOutageWaitsForPushes(t *testing.T) {
	dir := t.TempDir()
	var clock atomic.Int64
	clock.Store(time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC).UnixNano())
	now := func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	firstRun(t, dir, now)

	clock.Add(int64(4 * time.Minute))
	observed := make(chan engine.Board, 100)
	r := start(t, dir, restartChecks, now, answer(engine.FAULT), func(r *run) { observed <- r.observe(t) },
		func(o *engine.Options) { o.Interval = 10 * time.Millisecond })
	r.runEngine(t)

	select {
	case b := <-observed:
		t.Fatalf("observed before box could push: %+v", b.Problems)
	case <-time.After(200 * time.Millisecond):
	}
	if err := r.e.Facts().Replace("box", map[string]any{"disk.pct": 90.0}, nil, nil, now(), time.Minute); err != nil {
		t.Fatal(err)
	}
	select {
	case b := <-observed:
		if got := rowOf(t, b, "machines/BOX").State; got != engine.GO {
			t.Errorf("machines/BOX: %s", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("never observed")
	}
	var n int
	if err := r.hist.DB().QueryRow(`SELECT count(*) FROM changes WHERE check_id = 'machines/BOX' AND to_state != 'GO'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d bad states recorded for machines/BOX (%v)", n, err)
	}
}

// A check whose definition changed with the deploy doesn't inherit the old answer.
func TestRestartForgetsChangedCheck(t *testing.T) {
	dir := t.TempDir()
	clock := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	firstRun(t, dir, now)

	changed := `[{name: PULL, group: apps, tcp: "h:2"}]`
	r := start(t, dir, changed, now, answer(engine.GO), nil)
	b := r.served(t)
	if got := rowOf(t, b, "apps/PULL"); got.State != engine.UNKNOWN || len(b.Problems) != 0 {
		t.Errorf("%s, panels %+v", got.State, b.Problems)
	}
}

// With nothing to restore (a long outage), history and alerts still wait for the first
// answers, so a dismissal survives and "since" doesn't restart.
func TestFirstCycleWaitsForAnswers(t *testing.T) {
	dir := t.TempDir()
	clock := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	before := firstRun(t, dir, now)

	clock = clock.Add(10 * time.Minute)
	release, observed := make(chan struct{}), make(chan struct{}, 1)
	r := start(t, dir, restartChecks, now, blocked(release, engine.FAULT), func(r *run) {
		r.observe(t)
		observed <- struct{}{}
	})
	// The push job reports again while the pull is still out.
	if err := r.e.Facts().Replace("box", map[string]any{"disk.pct": 90.0}, nil, nil, clock, time.Minute); err != nil {
		t.Fatal(err)
	}
	r.runEngine(t)

	select {
	case <-observed:
		t.Fatal("observed before the first answers")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case <-observed:
	case <-time.After(5 * time.Second):
		t.Fatal("never observed")
	}
	b := r.served(t)
	if len(b.Dismissed) != 1 || !rowOf(t, b, "apps/PULL").Since.Equal(rowOf(t, before, "apps/PULL").Since) {
		t.Errorf("dismissed %+v, since %s", b.Dismissed, rowOf(t, b, "apps/PULL").Since)
	}
}

// A sleeping laptop across a restart: its stopped pushes are not an outage.
func TestRestartWithMachineAsleep(t *testing.T) {
	const checks = `
- name: LAPTOP
  group: machines
  checks:
    - {name: ssh, tcp: "laptop:22", sleeps: true, on: laptop}
    - {name: reporting, pushes: laptop}
`
	for name, downtime := range map[string]time.Duration{"restored": 20 * time.Second, "long outage": time.Hour} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			clock := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
			now := func() time.Time { return clock }
			r := start(t, dir, checks, now, answer(engine.FAULT), nil)
			if err := r.e.Facts().Replace("laptop", nil, nil, nil, clock.Add(-time.Hour), time.Minute); err != nil {
				t.Fatal(err)
			}
			r.e.Cycle(context.Background())
			waitFor(t, func() bool { saved, _ := r.hist.Results(); return len(saved) == 1 })
			r.close()

			clock = clock.Add(downtime)
			observed := make(chan engine.Board, 1)
			r = start(t, dir, checks, now, answer(engine.FAULT), func(r *run) { observed <- r.observe(t) })
			r.runEngine(t)
			select {
			case b := <-observed:
				if got := rowOf(t, b, "machines/LAPTOP"); !got.Asleep || len(b.Problems) != 0 {
					t.Errorf("asleep %v, panels %+v", got.Asleep, b.Problems)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("never observed")
			}
			var n int
			if err := r.hist.DB().QueryRow(`SELECT count(*) FROM incidents`).Scan(&n); err != nil || n != 0 {
				t.Errorf("%d incidents opened (%v)", n, err)
			}
		})
	}
}
