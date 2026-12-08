// Package history keeps what the board needs to show time: when each row's state last
// changed, how each hour went, and numeric values worth charting.
//
// One row per check per cycle would grow without bound, so it stores instead
// (docs/design.md, "History"):
//
//   - changes: a log of state changes (check, from, to, at)
//   - hourly:  seconds spent in each state, per check per hour
//   - samples: numeric values (disk percent, devices online) every 5 minutes
//
// All three are pruned at 90 days. It records the board as the board showed it, so a
// row that went UNKNOWN because its data went stale is logged as UNKNOWN too.
package history

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"

	"cockpit/api/internal/engine"
)

// Retention and sampling.
const (
	Keep        = 90 * 24 * time.Hour
	SampleEvery = 5 * time.Minute
	pruneEvery  = time.Hour
	// A gap between observations longer than this (the cockpit was down) is left
	// uncounted, and shows as missing coverage rather than as whatever state came after.
	maxStep = 2 * time.Minute
)

const schema = `
CREATE TABLE IF NOT EXISTS changes (
	check_id   TEXT    NOT NULL,
	at         INTEGER NOT NULL,
	from_state TEXT    NOT NULL,
	to_state   TEXT    NOT NULL,
	detail     TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS changes_by_check ON changes (check_id, at);
CREATE TABLE IF NOT EXISTS hourly (
	check_id TEXT    NOT NULL,
	hour     INTEGER NOT NULL,
	go       REAL    NOT NULL DEFAULT 0,
	hold     REAL    NOT NULL DEFAULT 0,
	fault    REAL    NOT NULL DEFAULT 0,
	unknown  REAL    NOT NULL DEFAULT 0,
	PRIMARY KEY (check_id, hour)
);
CREATE INDEX IF NOT EXISTS hourly_by_hour ON hourly (hour);
CREATE TABLE IF NOT EXISTS samples (
	check_id TEXT    NOT NULL,
	at       INTEGER NOT NULL,
	value    REAL    NOT NULL
);
CREATE INDEX IF NOT EXISTS samples_by_check ON samples (check_id, at);
CREATE TABLE IF NOT EXISTS pushes (
	machine  TEXT    PRIMARY KEY,
	at       INTEGER NOT NULL,
	interval INTEGER NOT NULL,
	facts    TEXT    NOT NULL
);
CREATE TABLE IF NOT EXISTS results (
	check_id TEXT    PRIMARY KEY,
	data     TEXT    NOT NULL
);
`

type seen struct {
	state string // a State, or "OFF"
	since time.Time
}

// History is safe for concurrent use.
type History struct {
	db *sql.DB

	mu         sync.Mutex
	last       map[string]seen
	lastTick   time.Time
	lastSample time.Time
	lastPrune  time.Time

	// failures counts Observe's writes that failed in a row; a commit sets it back to 0.
	failures atomic.Int64
}

// Open opens (creating if need be) the database at path. ":memory:" works for tests.
func Open(path string) (*History, error) {
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)"
	if path == ":memory:" {
		dsn = "file::memory:"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // one writer, and :memory: must stay one connection
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("history: %w", err)
	}
	h := &History{db: db, last: map[string]seen{}}

	// Pick up where the last run left off, so "since" survives a restart or a deploy.
	rows, err := db.Query(`SELECT check_id, to_state, MAX(at) FROM changes GROUP BY check_id`)
	if err != nil {
		db.Close()
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, state string
		var at int64
		if err := rows.Scan(&id, &state, &at); err != nil {
			db.Close()
			return nil, err
		}
		h.last[id] = seen{state: state, since: time.Unix(at, 0)}
	}
	return h, rows.Err()
}

func (h *History) Close() error { return h.db.Close() }

// DB is the database, for the alert state that lives beside the history.
func (h *History) DB() *sql.DB { return h.db }

// SavePush keeps a machine's latest push, so a restart doesn't forget it
// (engine.FactStore.OnReplace).
func (h *History) SavePush(from string, p engine.Push, facts map[string]engine.Fact) error {
	data, err := json.Marshal(facts)
	if err != nil {
		return err
	}
	_, err = h.db.Exec(`INSERT INTO pushes (machine, at, interval, facts) VALUES (?, ?, ?, ?)
		ON CONFLICT (machine) DO UPDATE SET at = excluded.at, interval = excluded.interval, facts = excluded.facts`,
		from, p.At.UnixMilli(), int64(p.Interval), string(data))
	return err
}

// RestorePushes puts every saved push back into store.
func (h *History) RestorePushes(store *engine.FactStore) error {
	rows, err := h.db.Query(`SELECT machine, at, interval, facts FROM pushes`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var machine, data string
		var at, interval int64
		if err := rows.Scan(&machine, &at, &interval, &data); err != nil {
			return err
		}
		var facts map[string]engine.Fact
		if err := json.Unmarshal([]byte(data), &facts); err != nil {
			continue // an unreadable save is no worse than none
		}
		store.Restore(machine, engine.Push{At: time.UnixMilli(at), Interval: time.Duration(interval)}, facts)
	}
	return rows.Err()
}

// SaveResult keeps a pulled check's latest answer, so a restart doesn't forget it
// (engine.Options.OnResult).
func (h *History) SaveResult(s engine.Saved) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = h.db.Exec(`INSERT INTO results (check_id, data) VALUES (?, ?)
		ON CONFLICT (check_id) DO UPDATE SET data = excluded.data`, s.Check, string(data))
	return err
}

// Results is every saved answer, for engine.Restore.
func (h *History) Results() ([]engine.Saved, error) {
	rows, err := h.db.Query(`SELECT check_id, data FROM results`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []engine.Saved
	for rows.Next() {
		var id, data string
		if err := rows.Scan(&id, &data); err != nil {
			return nil, err
		}
		var s engine.Saved
		if err := json.Unmarshal([]byte(data), &s); err != nil {
			continue // an unreadable save is no worse than none
		}
		s.Check = id
		out = append(out, s)
	}
	return out, rows.Err()
}

// each calls fn for every row on the board and every check inside a row of several.
func each(b *engine.Board, fn func(r *engine.Row)) {
	for gi := range b.Groups {
		for ri := range b.Groups[gi].Rows {
			r := &b.Groups[gi].Rows[ri]
			fn(r)
			for pi := range r.Parts {
				fn(&r.Parts[pi])
			}
		}
	}
}

// Failures is how many of Observe's writes in a row have failed: 0 since the last one
// committed. The footer says "History FAILING" while it is above 0.
func (h *History) Failures() int64 { return h.failures.Load() }

// Observe records one look at the board: state changes, time in each state since the
// last look, and (every SampleEvery) numeric values.
func (h *History) Observe(b engine.Board) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.write(b); err != nil {
		h.failures.Add(1)
		return err
	}
	h.failures.Store(0)
	return nil
}

// write is Observe's one transaction. Callers hold h.mu.
func (h *History) write(b engine.Board) error {
	now := b.GeneratedAt

	tx, err := h.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	step := now.Sub(h.lastTick)
	count := !h.lastTick.IsZero() && step > 0 && step <= maxStep
	sample := now.Sub(h.lastSample) >= SampleEvery
	hour := now.Truncate(time.Hour).Unix()

	var failed error
	changed := map[string]seen{} // into h.last only once the write commits, so a failed one loses no change
	each(&b, func(r *engine.Row) {
		if failed == nil {
			failed = h.observe(tx, r, now, step, hour, count, sample, changed)
		}
	})
	if failed != nil {
		return failed
	}
	if now.Sub(h.lastPrune) >= pruneEvery {
		cut := now.Add(-Keep).Unix()
		for _, q := range []string{
			`DELETE FROM changes WHERE at < ?`,
			`DELETE FROM hourly WHERE hour < ?`,
			`DELETE FROM samples WHERE at < ?`,
		} {
			if _, err := tx.Exec(q, cut); err != nil {
				return err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for id, sn := range changed {
		h.last[id] = sn
	}
	h.lastTick = now
	if sample {
		h.lastSample = now
	}
	if now.Sub(h.lastPrune) >= pruneEvery {
		h.lastPrune = now
	}
	return nil
}

// observe records one row or check. Callers hold h.mu.
func (h *History) observe(tx *sql.Tx, r *engine.Row, now time.Time, step time.Duration, hour int64, count, sample bool, changed map[string]seen) error {
	state := engine.Label(*r)
	if prev, ok := h.last[r.ID]; !ok || prev.state != state {
		from := "-"
		if ok {
			from = prev.state
		}
		if _, err := tx.Exec(`INSERT INTO changes (check_id, at, from_state, to_state, detail) VALUES (?, ?, ?, ?, ?)`,
			r.ID, now.Unix(), from, state, r.Detail); err != nil {
			return err
		}
		changed[r.ID] = seen{state: state, since: now}
	}
	if count {
		col := "unknown"
		switch {
		case r.Off, r.Maintenance != nil: // planned work is nobody's uptime: it counts as unknown
		case r.State == engine.GO:
			col = "go"
		case r.State == engine.HOLD:
			col = "hold"
		case r.State == engine.FAULT:
			col = "fault"
		}
		if _, err := tx.Exec(`INSERT INTO hourly (check_id, hour, `+col+`) VALUES (?, ?, ?)
			ON CONFLICT (check_id, hour) DO UPDATE SET `+col+` = `+col+` + excluded.`+col,
			r.ID, hour, step.Seconds()); err != nil {
			return err
		}
	}
	if sample && r.Parts == nil && (r.Kind == "fact" || r.Kind == "minecraft") && !r.Off && r.State != engine.UNKNOWN {
		if v, ok := number(r.Value); ok {
			if _, err := tx.Exec(`INSERT INTO samples (check_id, at, value) VALUES (?, ?, ?)`, r.ID, now.Unix(), v); err != nil {
				return err
			}
		}
	}
	return nil
}

// number reads a value like "64%" or "15" as a number to chart. Durations and words
// aren't samples.
func number(v string) (float64, bool) {
	n, err := strconv.ParseFloat(strings.TrimSuffix(v, "%"), 64)
	// ParseFloat reads "nan" and "inf": not numbers to chart.
	return n, err == nil && !math.IsNaN(n) && !math.IsInf(n, 0)
}

// Annotate fills each row's since (from the change log, so it survives restarts) and
// its 24-hour strip.
func (h *History) Annotate(b *engine.Board) error {
	now := b.GeneratedAt
	first := now.Truncate(time.Hour).Add(-23 * time.Hour)
	buckets, err := h.hourly(first.Unix(), "")
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	since := map[string]time.Time{}
	each(b, func(r *engine.Row) {
		if s, ok := h.last[r.ID]; ok && s.state == engine.Label(*r) {
			r.Since = s.since.UTC()
		}
		since[r.ID] = r.Since
		r.Strip = make([]engine.State, 24)
		for i := range r.Strip {
			start := first.Add(time.Duration(i) * time.Hour)
			r.Strip[i] = cell(buckets[key{r.ID, start.Unix()}], start, start.Add(time.Hour), now)
		}
	})
	for i := range b.Problems {
		if t, ok := since[b.Problems[i].Row]; ok {
			// At follows Since unless it is its own time (a late job's last success).
			if b.Problems[i].At.Equal(b.Problems[i].Since) {
				b.Problems[i].At = t
			}
			b.Problems[i].Since = t
		}
	}
	return nil
}

type key struct {
	id   string
	hour int64
}

type bucket struct{ go_, hold, fault, unknown float64 }

func (b *bucket) add(o bucket) {
	b.go_ += o.go_
	b.hold += o.hold
	b.fault += o.fault
	b.unknown += o.unknown
}

func (h *History) hourly(from int64, id string) (map[key]bucket, error) {
	q := `SELECT check_id, hour, go, hold, fault, unknown FROM hourly WHERE hour >= ?`
	args := []any{from}
	if id != "" {
		q += ` AND check_id = ?`
		args = append(args, id)
	}
	rows, err := h.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[key]bucket{}
	for rows.Next() {
		var k key
		var b bucket
		if err := rows.Scan(&k.id, &k.hour, &b.go_, &b.hold, &b.fault, &b.unknown); err != nil {
			return nil, err
		}
		out[k] = b
	}
	return out, rows.Err()
}

// cell sums up a stretch of time (an hour of the strip, a day of the 90-day bar):
//
//   - any fault is FAULT: a blip still marks the hour
//   - otherwise, if more than a tenth of the time so far was UNKNOWN or not watched at
//     all (the cockpit was down), UNKNOWN: an hour nobody saw is not a good hour
//   - otherwise any HOLD is HOLD, and the rest is GO
func cell(b bucket, start, end, now time.Time) engine.State {
	if now.Before(end) {
		end = now
	}
	expected := end.Sub(start).Seconds()
	watched := b.go_ + b.hold + b.fault + b.unknown
	switch {
	case watched <= 0 || expected <= 0:
		return engine.UNKNOWN
	case b.fault > 0:
		return engine.FAULT
	case b.unknown+max(expected-watched, 0) > 0.1*expected:
		return engine.UNKNOWN
	case b.hold > 0:
		return engine.HOLD
	}
	return engine.GO
}

// Event is one state change.
type Event struct {
	Check  string    `json:"check"`
	At     time.Time `json:"at"`
	From   string    `json:"from"`
	To     string    `json:"to"`
	Detail string    `json:"detail"`
}

// Sample is one charted value.
type Sample struct {
	At    time.Time `json:"at"`
	Value float64   `json:"value"`
}

// Detail is the row-detail view: 90 days, recent changes, the last day's samples.
type Detail struct {
	Days      []engine.State `json:"days"`       // 90 local days, oldest first
	FirstDay  string         `json:"first_day"`  // YYYY-MM-DD of Days[0]
	UptimePct *float64       `json:"uptime_pct"` // time GO or HOLD over time watched, 90 days; null before any
	Events    []Event        `json:"events"`     // newest first, at most 50
	Samples   []Sample       `json:"samples"`    // the last 24 hours, oldest first
}

// Detail reads one row's history. Days are local days. Events come from the row and
// the checks inside it (also), newest first.
func (h *History) Detail(id string, now time.Time, also ...string) (Detail, error) {
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	first := today.AddDate(0, 0, -89)
	d := Detail{FirstDay: first.Format("2006-01-02"), Events: []Event{}, Samples: []Sample{}}

	buckets, err := h.hourly(first.Unix(), id)
	if err != nil {
		return d, err
	}
	days := make([]bucket, 90)
	var total bucket
	for k, b := range buckets {
		t := time.Unix(k.hour, 0).In(now.Location())
		i := int(time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, now.Location()).Sub(first).Hours()/24 + 0.5)
		if i >= 0 && i < 90 {
			days[i].add(b)
			total.add(b)
		}
	}
	d.Days = make([]engine.State, 90)
	for i := range days {
		start := first.AddDate(0, 0, i)
		d.Days[i] = cell(days[i], start, start.AddDate(0, 0, 1), now)
	}
	if judged := total.go_ + total.hold + total.fault; judged > 0 {
		pct := 100 * (total.go_ + total.hold) / judged
		d.UptimePct = &pct
	}

	ids := append([]string{id}, also...)
	args := make([]any, len(ids))
	for i, x := range ids {
		args[i] = x
	}
	rows, err := h.db.Query(`SELECT check_id, at, from_state, to_state, detail FROM changes
		WHERE check_id IN (?`+strings.Repeat(", ?", len(ids)-1)+`) ORDER BY at DESC, rowid DESC LIMIT 50`, args...)
	if err != nil {
		return d, err
	}
	defer rows.Close()
	for rows.Next() {
		var e Event
		var at int64
		if err := rows.Scan(&e.Check, &at, &e.From, &e.To, &e.Detail); err != nil {
			return d, err
		}
		e.At = time.Unix(at, 0).UTC()
		d.Events = append(d.Events, e)
	}
	if err := rows.Err(); err != nil {
		return d, err
	}

	srows, err := h.db.Query(`SELECT at, value FROM samples WHERE check_id = ? AND at >= ? ORDER BY at`,
		id, now.Add(-24*time.Hour).Unix())
	if err != nil {
		return d, err
	}
	defer srows.Close()
	for srows.Next() {
		var s Sample
		var at int64
		if err := srows.Scan(&at, &s.Value); err != nil {
			return d, err
		}
		s.At = time.Unix(at, 0).UTC()
		d.Samples = append(d.Samples, s)
	}
	return d, srows.Err()
}
