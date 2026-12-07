package engine

import (
	"context"
	"log"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"cockpit/api/internal/config"
)

// StaleAfterCycles is how many cycles a pull or exec result may go without being
// refreshed before it reads UNKNOWN. A check whose goroutine hangs, or an engine that
// stops cycling, turns its rows UNKNOWN rather than leaving the last GO on show.
const StaleAfterCycles = 3

// Engine runs every check once per cycle and keeps each one's latest result.
//
// A cycle never waits on a check. Pull and exec checks each run in their own goroutine
// under their own timeout, and a check still running from an earlier cycle is not
// started again, so one hung check costs one goroutine and cannot stall the rest.
type Engine struct {
	switchOffSince time.Time // zero while there is a dead-man's switch

	path     string
	interval time.Duration
	spread   time.Duration
	probe    Prober
	facts    *FactStore
	now      func() time.Time
	logf     func(format string, args ...any)
	after    func()
	save     func(Saved)

	mu      sync.Mutex
	layout  []config.Row      // the board's rows, in checks.yaml order
	checks  []config.Check    // every check of every row
	rows    map[string]*row   // each check's latest result, by check ID
	asleep  map[string]bool   // machines asleep as of the last cycle
	rowSeen map[string]seenAs // each row's state and since, for the board's roll-ups
	// held is each machine whose pushes went stale only because the cockpit was down,
	// and when it stops being given the benefit of the doubt (Restore).
	held     map[string]time.Time
	loadedAt time.Time
	loadErr  error
	failedAt time.Time // when checks.yaml first failed to load, while loadErr is set
	cycledAt time.Time // when the last cycle ran
	modTime  time.Time
	size     int64
}

type seenAs struct {
	state string
	since time.Time
}

type row struct {
	check    config.Check
	created  time.Time
	last     *Result   // nil until the first answer
	since    time.Time // when last.State began
	inFlight bool
	started  time.Time
	failing  time.Time // the first of the bad answers fail_after is sitting out
}

// Options configures an Engine. Probe, Facts and Now default to the real ones.
type Options struct {
	Path     string        // checks.yaml
	Interval time.Duration // one cycle
	Probe    Prober
	Facts    *FactStore
	Now      func() time.Time
	Logf     func(format string, args ...any)
	// Spread is how long a cycle takes to start its pull and exec checks, evenly spaced
	// in checks.yaml order, so one machine's checks reach it one after another instead
	// of all at once. Zero starts them together.
	Spread time.Duration
	// AfterCycle runs after every cycle Run starts: the history recorder and the
	// dead-man's-switch ping hang off it, so they stop exactly when the cycles do.
	AfterCycle func()
	// OnResult gets each pull or exec answer as it comes in, so a restart doesn't
	// forget it (history.SaveResult, Engine.Restore). It runs outside the engine's lock.
	OnResult func(Saved)
	// NoSwitch says there is no dead-man's switch to ping: the board puts a panel up.
	NoSwitch bool
}

// New loads checks.yaml. A broken file at startup is fatal; a broken file on reload
// keeps the last good checks and is reported on the board.
func New(o Options) (*Engine, error) {
	e := &Engine{
		path:     o.Path,
		interval: o.Interval,
		spread:   o.Spread,
		probe:    o.Probe,
		facts:    o.Facts,
		now:      o.Now,
		logf:     o.Logf,
		after:    o.AfterCycle,
		save:     o.OnResult,
		rows:     map[string]*row{},
		asleep:   map[string]bool{},
		rowSeen:  map[string]seenAs{},
		held:     map[string]time.Time{},
	}
	if e.probe == nil {
		e.probe = NewProber()
	}
	if e.facts == nil {
		e.facts = NewFactStore()
	}
	if e.now == nil {
		e.now = time.Now
	}
	if e.logf == nil {
		e.logf = log.Printf
	}
	if e.interval <= 0 {
		e.interval = 30 * time.Second
	}
	fi, err := os.Stat(e.path)
	if err != nil {
		return nil, err
	}
	layout, err := config.Load(e.path)
	if err != nil {
		return nil, err
	}
	e.install(layout, fi)
	if o.NoSwitch {
		e.switchOffSince = e.now().UTC()
	}
	return e, nil
}

// Sources reports whether checks.yaml reads any fact from machine.
func (e *Engine) Sources(machine string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, c := range e.checks {
		if c.Kind == config.Fact && c.From == machine || c.Kind == config.Pushes && c.Target == machine {
			return true
		}
	}
	for _, r := range e.layout {
		if slices.ContainsFunc(r.Gauges, func(g config.Gauge) bool { return g.From == machine }) {
			return true
		}
	}
	return false
}

// Node is the stable Tailscale node ID checks.yaml gives machine on its pushes check, or "" when
// it names none. /api/push accepts a machine's facts only from a caller with this ID.
func (e *Engine) Node(machine string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, c := range e.checks {
		if c.Kind == config.Pushes && c.Target == machine && c.Node != "" {
			return c.Node
		}
	}
	return ""
}

// Admit runs store only if id is the node checks.yaml lists for machine, and does so while
// holding the lock a reload takes to swap the config, so a reload cannot land between the
// check and the store. store may be nil. It returns the node listed (for the log) and
// whether store ran. store must not call back into the engine.
func (e *Engine) Admit(machine, id string, store func()) (want string, ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, c := range e.checks {
		if c.Kind == config.Pushes && c.Target == machine && c.Node != "" {
			want = c.Node
			break
		}
	}
	if want == "" || want != id {
		return want, false
	}
	if store != nil {
		store()
	}
	return want, true
}

// Facts is the store a push receiver writes into.
func (e *Engine) Facts() *FactStore { return e.facts }

// holding reports whether a machine has yet to have its chance to push after a long
// outage, as of the last time the pushes were judged.
func (e *Engine) holding() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.held) > 0
}

// Run cycles until ctx is cancelled. AfterCycle follows the start of a cycle, except the
// first one: that waits for every check to answer, so history and alerts never see a
// board that is only half asked. After a long outage it also waits while any machine is
// held (Restore).
func (e *Engine) Run(ctx context.Context) {
	t := time.NewTicker(e.interval)
	defer t.Stop()
	for first := true; ; first = false {
		running, limit := e.cycle(ctx)
		if first {
			e.settle(ctx, running, limit)
			if ctx.Err() != nil {
				return
			}
		}
		if e.after != nil && !e.holding() {
			e.after()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Cycle reloads checks.yaml if it changed, evaluates every fact, and starts every pull
// and exec check that isn't already running, spread over e.spread. It returns without
// waiting for them. Checks of one cycle that GET the same URL share one request.
//
// The spread is for a small app server: seven requests for one app arrived together, and about
// once a day one came back 502, most likely because the app's socket queue holds five.
func (e *Engine) Cycle(ctx context.Context) { e.cycle(ctx) }

// CycleWait is Cycle that returns once every check it started has answered, then judges the
// stored facts again, as the first cycle does. A check that outlives its limit is left behind.
// Tests use it in place of a sleep.
func (e *Engine) CycleWait(ctx context.Context) {
	running, limit := e.cycle(ctx)
	e.settle(ctx, running, limit)
}

// cycle is Cycle. It also returns the checks it started, and how long the slowest of
// them may take to answer.
func (e *Engine) cycle(ctx context.Context) (*sync.WaitGroup, time.Duration) {
	e.reloadIfChanged()

	e.mu.Lock()
	now := e.now()
	e.judgeStored(now)
	e.cycledAt = now
	var launch []*row
	var slowest time.Duration
	for _, c := range e.checks {
		rw := e.rows[c.ID]
		if c.Kind == config.Fact || c.Kind == config.Pushes || rw.inFlight {
			continue
		}
		launch = append(launch, rw)
		slowest = max(slowest, c.Timeout)
	}
	delays := make([]time.Duration, len(launch))
	for i, rw := range launch {
		delays[i] = e.spread * time.Duration(i) / time.Duration(len(launch))
		rw.inFlight, rw.started = true, now.Add(delays[i])
	}
	e.mu.Unlock()

	ctx = withShared(ctx)
	running := &sync.WaitGroup{}
	for i, rw := range launch {
		running.Add(1)
		go func() {
			defer running.Done()
			e.run(ctx, rw, delays[i])
		}()
	}
	// Twice the timeout: a stalled lookup gets one retry.
	return running, e.spread + 2*slowest + time.Second
}

// settle waits for the first cycle's checks, then judges the facts again: whether a
// machine is asleep depends on a check that has only now answered. A check that outlives
// its limit is left behind, so it can't stop the cycles.
func (e *Engine) settle(ctx context.Context, running *sync.WaitGroup, limit time.Duration) {
	done := make(chan struct{})
	go func() {
		running.Wait()
		close(done)
	}()
	t := time.NewTimer(limit)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
	case <-ctx.Done():
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.judgeStored(e.now())
}

// judgeStored works out which machines are asleep and judges every check that reads
// what the cockpit already holds: pushed facts and the pushes themselves. Callers hold e.mu.
func (e *Engine) judgeStored(now time.Time) {
	for m, until := range e.held {
		if !now.Before(until) || e.facts.fresh(m, now) {
			delete(e.held, m)
		}
	}
	e.asleep = e.sleeping(now)
	for _, c := range e.checks {
		switch c.Kind {
		case config.Fact:
			e.record(e.rows[c.ID], evalFact(c, e.facts, now, e.asleep[c.From]))
		case config.Pushes:
			e.record(e.rows[c.ID], evalPushes(c, e.facts, now))
		}
	}
}

func (e *Engine) run(ctx context.Context, rw *row, delay time.Duration) {
	c := rw.check
	if delay > 0 {
		t := time.NewTimer(delay)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			return
		}
	}
	cctx, cancel := context.WithTimeout(ctx, c.Timeout)
	r := e.probe(cctx, c)
	cancel()
	if r.State != GO && stalledLookup(r.Detail) && ctx.Err() == nil {
		cctx, cancel := context.WithTimeout(unshared(ctx), c.Timeout)
		r = e.probe(cctx, c)
		cancel()
		if r.State == GO {
			e.logf("%s: the lookup stalled; GO on the retry", c.ID)
		}
	}
	if ctx.Err() != nil {
		return // shutting down; don't record the cancellation as a fault
	}
	r.CheckedAt = e.now()
	if c.Optional && r.State == FAULT {
		r.State, r.Off, r.Detail = UNKNOWN, true, "off: "+r.Detail
	}

	e.mu.Lock()
	rw.inFlight = false
	if e.rows[c.ID] != rw {
		e.mu.Unlock()
		return // the check was removed or redefined while it ran
	}
	e.record(rw, r)
	saved := Saved{Check: c.ID, Def: definition(c), Since: rw.since, Result: *rw.last}
	e.mu.Unlock()
	if e.save != nil {
		e.save(saved)
	}
}

var slowLookup = regexp.MustCompile(`\(lookup [0-9]{4,}ms\)`)

// stalledLookup: a pull that timed out because the name took seconds to look up, not
// because the service was slow. Those get one retry before they count. An upstream DNS server that
// drops a reply every few hours would otherwise turn every name-based row red for a cycle.
func stalledLookup(detail string) bool {
	return strings.HasSuffix(detail, " in lookup") || slowLookup.MatchString(detail)
}

// sleeping finds the machines that are asleep: a sleeps: check that fails, on a
// machine whose pushes have stopped too. A machine that answers or still pushes is
// awake, so a broken push job on a desktop, while it runs, reads UNKNOWN, not ASLEEP. Callers hold e.mu.
func (e *Engine) sleeping(now time.Time) map[string]bool {
	out := map[string]bool{}
	for _, c := range e.checks {
		if !c.Sleeps {
			continue
		}
		rw := e.rows[c.ID]
		if rw.last == nil || rw.last.State != FAULT || now.Sub(rw.last.CheckedAt) > e.staleAfter(c) {
			continue
		}
		if !e.facts.fresh(c.Machine, now) {
			out[c.Machine] = true
		}
	}
	return out
}

// debounce applies fail_after: a check that was GO stays GO until it has answered FAULT
// for that long, saying so in its detail. A check with no GO before it faults at once.
// A restart starts the wait over.
func (rw *row) debounce(r Result) Result {
	after := rw.check.FailAfter
	if after == 0 || r.State != FAULT || rw.last == nil || rw.last.State != GO {
		rw.failing = time.Time{}
		return r
	}
	if rw.failing.IsZero() {
		rw.failing = r.CheckedAt
	}
	if r.CheckedAt.Sub(rw.failing) >= after {
		rw.failing = time.Time{}
		return r
	}
	r.State = GO
	r.Detail = strings.TrimSuffix("failing, a fault after "+config.FormatDuration(after)+": "+r.Detail, ": ")
	return r
}

// record stores r and notes when the state changed. Callers hold e.mu.
func (e *Engine) record(rw *row, r Result) {
	r = rw.debounce(r)
	if rw.last == nil || rw.last.State != r.State || rw.last.Off != r.Off {
		rw.since = r.CheckedAt
		from := "-"
		if rw.last != nil {
			from = string(rw.last.State)
		}
		e.logf("%s %s -> %s %s", rw.check.ID, from, r.State, r.Detail)
	}
	rw.last = &r
}

func (e *Engine) reloadIfChanged() {
	fi, err := os.Stat(e.path)
	e.mu.Lock()
	if err != nil {
		if e.loadErr == nil || e.loadErr.Error() != err.Error() {
			e.logf("checks: %v (keeping the last good checks)", err)
		}
		e.failed(err)
		e.modTime, e.size = time.Time{}, 0 // reload when it comes back
		e.mu.Unlock()
		return
	}
	changed := !fi.ModTime().Equal(e.modTime) || fi.Size() != e.size
	e.modTime, e.size = fi.ModTime(), fi.Size()
	e.mu.Unlock()
	if !changed {
		return
	}

	layout, err := config.Load(e.path)
	if err != nil {
		e.logf("checks: %v (keeping the last good checks)", err)
		e.mu.Lock()
		e.failed(err)
		e.mu.Unlock()
		return
	}
	e.install(layout, fi)
	e.logf("checks: reloaded, %d rows, %d checks", len(layout), len(config.Checks(layout)))
}

// failed keeps why checks.yaml didn't load, and since when. Callers hold e.mu.
func (e *Engine) failed(err error) {
	if e.loadErr == nil {
		e.failedAt = e.now()
	}
	e.loadErr = err
}

// install swaps in a new set of checks, keeping the history of any check whose
// definition didn't change.
func (e *Engine) install(layout []config.Row, fi os.FileInfo) {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	checks := config.Checks(layout)
	e.layout = layout
	rows := make(map[string]*row, len(checks))
	for _, c := range checks {
		if old, ok := e.rows[c.ID]; ok && reflect.DeepEqual(old.check, c) {
			rows[c.ID] = old
			continue
		}
		rows[c.ID] = &row{check: c, created: now}
	}
	e.checks, e.rows = checks, rows
	e.loadedAt, e.loadErr = now, nil
	e.modTime, e.size = fi.ModTime(), fi.Size()
}

// staleAfter is how old a result may be before it no longer counts.
func (e *Engine) staleAfter(c config.Check) time.Duration {
	return StaleAfterCycles*e.interval + c.Timeout
}
