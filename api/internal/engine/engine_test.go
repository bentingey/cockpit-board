package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"cockpit/api/internal/config"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func writeChecks(t *testing.T, path, yaml string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newEngine(t *testing.T, yaml string, probe Prober) (*Engine, *clock, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "checks.yaml")
	writeChecks(t, path, yaml)
	clk := &clock{t: time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)}
	e, err := New(Options{Path: path, Interval: 30 * time.Second, Probe: probe, Now: clk.now,
		Logf: func(string, ...any) {}})
	if err != nil {
		t.Fatal(err)
	}
	return e, clk, path
}

// settle waits until every pull check has answered once.
func settle(t *testing.T, e *Engine, ids ...string) Board {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		b := e.Board()
		done := true
		for _, id := range ids {
			if rowOf(b, id).CheckedAt == nil {
				done = false
			}
		}
		if done {
			return b
		}
		if time.Now().After(deadline) {
			t.Fatalf("checks never answered: %v", ids)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// answeredAt waits until each check has a result from time at.
func answeredAt(t *testing.T, e *Engine, at time.Time, ids ...string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		b := e.Board()
		done := true
		for _, id := range ids {
			if r := rowOf(b, id); r.CheckedAt == nil || !r.CheckedAt.Equal(at) {
				done = false
			}
		}
		if done {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no result at %v from %v", at, ids)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func rowOf(b Board, id string) Row {
	for _, g := range b.Groups {
		for _, r := range g.Rows {
			if r.ID == id {
				return r
			}
			for _, p := range r.Parts {
				if p.ID == id {
					return p
				}
			}
		}
	}
	return Row{}
}

func group(b Board, name string) Group {
	for _, g := range b.Groups {
		if g.Name == name {
			return g
		}
	}
	return Group{}
}

// probeBy answers by check name: "GO", "FAULT", "HOLD" or "HANG".
func probeBy(hang <-chan struct{}, calls *atomic.Int32) Prober {
	return func(ctx context.Context, c config.Check) Result {
		if calls != nil {
			calls.Add(1)
		}
		switch {
		case strings.HasPrefix(c.Name, "HANG"):
			<-hang // ignores ctx on purpose: a check that won't honour its timeout
			return Result{State: GO}
		case strings.HasPrefix(c.Name, "FAULT"):
			return Result{State: FAULT, Detail: "connection refused"}
		case strings.HasPrefix(c.Name, "HOLD"):
			return Result{State: HOLD}
		}
		return Result{State: GO, Detail: "ok", Latency: 3 * time.Millisecond}
	}
}

// With no pushers, every fact in the sample checks.example.yaml
// reads UNKNOWN, and nothing that wasn't actually probed reads GO.
func TestSeedFactsAreUnknown(t *testing.T) {
	data, err := os.ReadFile("../../../checks.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	e, _, _ := newEngine(t, string(data), probeBy(nil, nil))
	e.Cycle(context.Background())
	var pulls []string
	for _, c := range e.checks {
		if c.Kind != config.Fact && c.Kind != config.Pushes {
			pulls = append(pulls, c.ID)
		}
	}
	b := settle(t, e, pulls...)

	facts, rows := 0, 0
	for _, g := range b.Groups {
		for _, r := range g.Rows {
			parts := r.Parts
			if parts == nil {
				parts = []Row{r}
			}
			hasFact := false
			for _, p := range parts {
				if p.Kind != "fact" && p.Kind != "pushes" {
					continue
				}
				hasFact = true
				facts++
				if p.State != UNKNOWN || !strings.HasPrefix(p.Detail, "no push from ") {
					t.Errorf("%s: %s %q, want UNKNOWN with no push", p.ID, p.State, p.Detail)
				}
			}
			if hasFact {
				rows++
				if r.State == GO {
					t.Errorf("row %s reads GO with an UNKNOWN fact in it", r.ID)
				}
			}
		}
	}
	if facts == 0 {
		t.Fatal("no fact checks in checks.yaml")
	}
	if b.State != UNKNOWN || b.Counts["UNKNOWN"] != rows {
		t.Errorf("board %s, counts %v, want UNKNOWN with %d unknown rows", b.State, b.Counts, rows)
	}
}

func TestHungCheckDoesNotStallTheCycle(t *testing.T) {
	hang := make(chan struct{})
	defer close(hang)
	var calls atomic.Int32
	e, clk, _ := newEngine(t, `
- {name: HANG, group: g, tcp: "h:1", timeout: 1s}
- {name: A, group: g, tcp: "h:2"}
- {name: B, group: g, http: "http://h/"}
`, probeBy(hang, &calls))

	start := time.Now()
	e.Cycle(context.Background())
	if time.Since(start) > 100*time.Millisecond {
		t.Fatalf("Cycle blocked for %s", time.Since(start))
	}
	b := settle(t, e, "g/A", "g/B")
	if rowOf(b, "g/A").State != GO || rowOf(b, "g/B").State != GO {
		t.Errorf("healthy checks didn't report: %+v", b.Groups)
	}
	if r := rowOf(b, "g/HANG"); r.State != UNKNOWN || r.CheckedAt != nil {
		t.Errorf("hung check: %+v", r)
	}

	// Next cycles: A and B run again, HANG is not started a second time.
	for i := 0; i < 3; i++ {
		clk.add(30 * time.Second)
		e.Cycle(context.Background())
		answeredAt(t, e, clk.now(), "g/A", "g/B")
	}
	if got := calls.Load(); got != 1+2*4 {
		t.Errorf("probe calls = %d, want 9 (HANG once, A and B four times each)", got)
	}
	b = e.Board()
	if r := rowOf(b, "g/HANG"); r.State != UNKNOWN || !strings.Contains(r.Detail, "hung") {
		t.Errorf("hung check after 90s: %s %q, want UNKNOWN naming the hang", r.State, r.Detail)
	}
	if b.State != UNKNOWN {
		t.Errorf("board %s with a hung check, want UNKNOWN", b.State)
	}
}

func TestStaleResultIsUnknown(t *testing.T) {
	e, clk, _ := newEngine(t, `[{name: A, group: g, tcp: "h:1"}]`, probeBy(nil, nil))
	e.Cycle(context.Background())
	settle(t, e, "g/A")
	if r := rowOf(e.Board(), "g/A"); r.State != GO {
		t.Fatalf("got %+v", r)
	}
	// The engine stops cycling. Within 3 cycles + timeout the GO stands; past it, not.
	clk.add(3*30*time.Second + 5*time.Second)
	if r := rowOf(e.Board(), "g/A"); r.State != GO {
		t.Errorf("at the edge: %s", r.State)
	}
	clk.add(time.Second)
	r := rowOf(e.Board(), "g/A")
	if r.State != UNKNOWN || !strings.Contains(r.Detail, "stale") {
		t.Errorf("a check that stopped running must not read GO: %s %q", r.State, r.Detail)
	}
}

func TestFactsGoStaleBetweenCycles(t *testing.T) {
	e, clk, _ := newEngine(t, `[{name: U, group: g, from: m, fact: k, expect: active}]`, probeBy(nil, nil))
	e.Facts().Put("m", "k", Fact{Value: "active", At: clk.now(), Interval: time.Minute})
	e.Cycle(context.Background())
	if r := rowOf(e.Board(), "g/U"); r.State != GO {
		t.Fatalf("got %+v", r)
	}
	clk.add(4 * time.Minute)
	e.Cycle(context.Background())
	if r := rowOf(e.Board(), "g/U"); r.State != UNKNOWN {
		t.Errorf("pusher went quiet 4m ago at a 1m interval: %s %q", r.State, r.Detail)
	}
}

func TestOptionalOffLeavesRollup(t *testing.T) {
	e, _, _ := newEngine(t, `
- {name: A, group: machines, tcp: "h:1"}
- {name: FAULT-LAPTOP, group: machines, tcp: "h:2", optional: true}
- {name: FAULT-NAS, group: spare, tcp: "h:3", optional: true}
`, probeBy(nil, nil))
	e.Cycle(context.Background())
	b := settle(t, e, "machines/A", "machines/FAULT-LAPTOP", "spare/FAULT-NAS")
	laptop := rowOf(b, "machines/FAULT-LAPTOP")
	if laptop.State != UNKNOWN || !laptop.Off || !strings.HasPrefix(laptop.Detail, "off: ") {
		t.Errorf("optional and down: %+v", laptop)
	}
	if g := group(b, "machines"); g.State != GO {
		t.Errorf("an off optional check should not pull its group down: %s", g.State)
	}
	if g := group(b, "spare"); g.State != UNKNOWN {
		t.Errorf("a group with nothing but off checks is not GO: %s", g.State)
	}
	if b.Counts["OFF"] != 2 || b.Counts["GO"] != 1 || len(b.Problems) != 0 {
		t.Errorf("counts %v, problems %d", b.Counts, len(b.Problems))
	}
	if b.State != GO {
		t.Errorf("board %s", b.State)
	}
}

func TestRollupAndAttention(t *testing.T) {
	e, _, _ := newEngine(t, `
- {name: HOLD-A, group: one, tcp: "h:1"}
- {name: OK, group: one, tcp: "h:2"}
- {name: FAULT-B, group: two, tcp: "h:3"}
- {name: U, group: two, from: m, fact: k}
- {name: OK, group: three, http: "http://h/"}
`, probeBy(nil, nil))
	e.Cycle(context.Background())
	b := settle(t, e, "one/HOLD-A", "one/OK", "two/FAULT-B", "three/OK")

	var order []string
	for _, g := range b.Groups {
		order = append(order, g.Name+"="+string(g.State))
	}
	if got := strings.Join(order, " "); got != "one=HOLD two=FAULT three=GO" {
		t.Errorf("groups: %s", got)
	}
	var att []string
	for _, p := range b.Problems {
		att = append(att, p.Row)
	}
	if got := strings.Join(att, " "); got != "two/FAULT-B two/U one/HOLD-A" {
		t.Errorf("problems, worst first: %s", got)
	}
	if b.State != FAULT || b.Checks != 5 {
		t.Errorf("board %s, %d checks", b.State, b.Checks)
	}
}

func TestSinceTracksStateChanges(t *testing.T) {
	var state atomic.Value
	state.Store(GO)
	e, clk, _ := newEngine(t, `[{name: A, group: g, tcp: "h:1"}]`,
		func(context.Context, config.Check) Result { return Result{State: state.Load().(State)} })
	first := clk.now()
	cycleAndWait := func() Row {
		e.Cycle(context.Background())
		answeredAt(t, e, clk.now(), "g/A")
		return rowOf(e.Board(), "g/A")
	}
	cycleAndWait()
	clk.add(30 * time.Second)
	if r := cycleAndWait(); !r.Since.Equal(first) {
		t.Errorf("GO then GO: since moved to %v", r.Since)
	}
	clk.add(30 * time.Second)
	state.Store(FAULT)
	if r := cycleAndWait(); r.State != FAULT || !r.Since.Equal(clk.now()) {
		t.Errorf("GO then FAULT: %s since %v", r.State, r.Since)
	}
}

func TestReload(t *testing.T) {
	e, clk, path := newEngine(t, `[{name: A, group: g, tcp: "h:1"}]`, probeBy(nil, nil))
	e.Cycle(context.Background())
	settle(t, e, "g/A")

	mtime := time.Now()
	bump := func(yaml string) {
		writeChecks(t, path, yaml)
		mtime = mtime.Add(time.Minute) // a rewrite within mtime resolution must still count
		os.Chtimes(path, mtime, mtime)
		clk.add(30 * time.Second)
		e.Cycle(context.Background())
	}

	bump(`[{name: A, group: g, tcp: "h:1"}, {name: B, group: g, http: "http://h/"}]`)
	b := settle(t, e, "g/A", "g/B")
	if b.Checks != 2 || b.Config.Error != "" {
		t.Fatalf("after adding B: %d checks, error %q", b.Checks, b.Config.Error)
	}

	bump(`[{name: A, group: g, tcp: "h:1"}, {name: B, group: g, warn_bellow: 3}]`)
	b = e.Board()
	if b.Checks != 2 || !strings.Contains(b.Config.Error, "warn_bellow") {
		t.Errorf("a broken file should keep the last good checks and say why: %d, %q", b.Checks, b.Config.Error)
	}

	bump(`[{name: A, group: g, tcp: "h:1"}]`)
	b = e.Board()
	if b.Checks != 1 || b.Config.Error != "" || rowOf(b, "g/A").CheckedAt == nil {
		t.Errorf("after the fix: %d checks, error %q, A %+v", b.Checks, b.Config.Error, rowOf(b, "g/A"))
	}
}

func TestStalledLookupGetsOneRetry(t *testing.T) {
	var mu sync.Mutex
	calls := map[string]int{}
	probe := func(_ context.Context, c config.Check) Result {
		mu.Lock()
		calls[c.ID]++
		n := calls[c.ID]
		mu.Unlock()
		switch c.ID {
		case "g/STALL": // the lookup stalls once, then answers
			if n == 1 {
				return Result{State: FAULT, Detail: "timed out in lookup"}
			}
		case "g/SLOW": // a slow lookup that finished, then a timeout: same thing
			if n == 1 {
				return Result{State: FAULT, Detail: "timed out (lookup 5004ms)"}
			}
		case "g/DOWN": // a real outage: retried once, then FAULT
			return Result{State: FAULT, Detail: "timed out in lookup"}
		case "g/REFUSED": // not a lookup problem: no retry
			return Result{State: FAULT, Detail: "connection refused"}
		}
		return Result{State: GO}
	}
	e, _, _ := newEngine(t, `
- {name: STALL, group: g, tcp: "h:1"}
- {name: SLOW, group: g, tcp: "h:2"}
- {name: DOWN, group: g, tcp: "h:3"}
- {name: REFUSED, group: g, tcp: "h:4"}
`, probe)
	e.Cycle(context.Background())
	b := settle(t, e, "g/STALL", "g/SLOW", "g/DOWN", "g/REFUSED")
	for id, want := range map[string]State{"g/STALL": GO, "g/SLOW": GO, "g/DOWN": FAULT, "g/REFUSED": FAULT} {
		if got := rowOf(b, id).State; got != want {
			t.Errorf("%s: %s, want %s", id, got, want)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if calls["g/DOWN"] != 2 || calls["g/REFUSED"] != 1 {
		t.Errorf("calls: %v", calls)
	}
}

func TestSpreadStartsChecksOneAfterAnother(t *testing.T) {
	var mu sync.Mutex
	began := map[string]time.Time{}
	probe := func(_ context.Context, c config.Check) Result {
		mu.Lock()
		began[c.ID] = time.Now()
		mu.Unlock()
		return Result{State: GO}
	}
	path := filepath.Join(t.TempDir(), "checks.yaml")
	writeChecks(t, path, `
- {name: A, group: g, tcp: "h:1"}
- {name: B, group: g, tcp: "h:2"}
- {name: C, group: g, tcp: "h:3"}
- {name: D, group: g, tcp: "h:4"}
`)
	e, err := New(Options{Path: path, Interval: 30 * time.Second, Spread: 400 * time.Millisecond,
		Probe: probe, Logf: func(string, ...any) {}})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	e.Cycle(context.Background())
	settle(t, e, "g/A", "g/B", "g/C", "g/D")
	mu.Lock()
	defer mu.Unlock()
	for i, id := range []string{"g/A", "g/B", "g/C", "g/D"} {
		got, want := began[id].Sub(start), time.Duration(i)*100*time.Millisecond
		if got < want || got > want+80*time.Millisecond {
			t.Errorf("%s started at %s, want %s", id, got, want)
		}
	}
}

// The board says when the last cycle ran, however late it is read.
func TestBoardSaysWhenACycleRan(t *testing.T) {
	e, clk, _ := newEngine(t, `[{name: A, group: g, tcp: "h:1"}]`, probeBy(nil, nil))
	if at := e.Board().CycledAt; at != nil {
		t.Errorf("before the first cycle: %s", at)
	}
	e.Cycle(context.Background())
	settle(t, e, "g/A")
	ran := clk.now()
	clk.add(5 * time.Minute)
	b := e.Board()
	if b.CycledAt == nil || !b.CycledAt.Equal(ran) || !b.GeneratedAt.Equal(clk.now()) {
		t.Errorf("cycled %v, generated %s, ran %s", b.CycledAt, b.GeneratedAt, ran)
	}
}
