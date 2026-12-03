package engine

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	"cockpit/api/internal/config"
)

// Saved is a pull or exec check's latest answer, as kept across a restart. Pushed facts
// are kept as pushes (FactStore.Restore).
type Saved struct {
	Check  string    `json:"-"`
	Def    string    `json:"def"`   // the check it answered, so a redefined check starts over
	Since  time.Time `json:"since"` // when the result's state began
	Result Result    `json:"result"`
}

// definition fingerprints everything checks.yaml says about a check.
func definition(c config.Check) string {
	data, err := json.Marshal(c)
	if err != nil {
		return "" // never matches a saved one
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// Restore puts back what the last run knew, before the first cycle: the pulled answers in
// saved, and every fact judged from the restored pushes. The normal staleness rules hold,
// measured from when each answer or push arrived, so a restart changes no state and a
// long outage still reads UNKNOWN. An answer already too old, or to a check that has
// since changed, is dropped.
//
// The exception is a machine that was reporting when the cockpit went down and now looks
// stale: it hasn't had its turn to push yet. Its checks wait, with no verdict, until it
// pushes or one of its push intervals (at most maxHold) has passed.
func (e *Engine) Restore(saved []Saved) {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	for _, s := range saved {
		rw, ok := e.rows[s.Check]
		if !ok || rw.last != nil || rw.check.Kind == config.Fact || rw.check.Kind == config.Pushes ||
			s.Def == "" || s.Def != definition(rw.check) || now.Sub(s.Result.CheckedAt) > e.staleAfter(rw.check) {
			continue
		}
		r := s.Result
		rw.last, rw.since = &r, s.Since
	}
	e.hold(saved, now)
	e.judgeStored(now)
}

// maxHold bounds the wait for a machine that pushes rarely: history and alerts wait too.
const maxHold = 5 * time.Minute

// hold picks the machines to wait for. The newest push or answer saved is about when the
// last run stopped; a machine already stale then was down or asleep before, and is
// judged at once. Callers hold e.mu.
func (e *Engine) hold(saved []Saved, now time.Time) {
	pushes := e.facts.lastPushes()
	var stopped time.Time
	for _, s := range saved {
		if s.Result.CheckedAt.After(stopped) {
			stopped = s.Result.CheckedAt
		}
	}
	for _, p := range pushes {
		if p.At.After(stopped) {
			stopped = p.At
		}
	}
	for m, p := range pushes {
		limit := StaleAfterPushes * p.Interval
		if now.Sub(p.At) > limit && stopped.Sub(p.At) <= limit {
			e.held[m] = now.Add(min(p.Interval, maxHold))
		}
	}
}
