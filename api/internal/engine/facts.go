package engine

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"cockpit/api/internal/config"
)

// StaleAfterPushes is how many push intervals a fact may miss before it goes UNKNOWN
// (docs/design.md: "older than 3× its push interval").
const StaleAfterPushes = 3

// MaxClockSkew is how far ahead of the cockpit a pushed time may be and still count as now.
const MaxClockSkew = 5 * time.Minute

// Fact is one value a machine pushed.
type Fact struct {
	Value    any           // string, float64 or bool, as decoded from the push
	Note     string        // what the machine says about the value: which devices don't answer
	List     []string      // more lines for the detail view only: the commits that wait
	At       time.Time     // when the cockpit received it
	Interval time.Duration // how often the machine says it pushes
}

// FactStore holds the latest pushed facts, keyed by machine then fact name. Until a
// machine pushes, its facts are absent and every fact check on it reads UNKNOWN.
type FactStore struct {
	mu     sync.RWMutex
	facts  map[string]map[string]Fact
	pushes map[string]Push
	save   func(from string, p Push, facts map[string]Fact)
}

// Push is when a machine last reported, and how often it says it does.
type Push struct {
	At       time.Time     `json:"at"`
	Interval time.Duration `json:"interval"`
}

func NewFactStore() *FactStore {
	return &FactStore{facts: map[string]map[string]Fact{}, pushes: map[string]Push{}}
}

// OnReplace registers a function that keeps each machine's latest push, so a restart
// doesn't forget them (history.SavePush). It runs outside the store's lock.
func (s *FactStore) OnReplace(save func(from string, p Push, facts map[string]Fact)) {
	s.mu.Lock()
	s.save = save
	s.mu.Unlock()
}

// Restore puts back a push saved before a restart. Its age is judged like any other,
// so an old one reads stale at once.
func (s *FactStore) Restore(from string, p Push, facts map[string]Fact) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.pushes[from]; ok {
		return // a fresh push already arrived
	}
	s.facts[from], s.pushes[from] = facts, p
}

// LastPush is when machine last pushed.
func (s *FactStore) LastPush(machine string) (Push, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.pushes[machine]
	return p, ok
}

// lastPushes is when each machine last reported.
func (s *FactStore) lastPushes() map[string]Push {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return maps.Clone(s.pushes)
}

// fresh reports whether machine's pushes are still arriving.
func (s *FactStore) fresh(machine string, now time.Time) bool {
	p, ok := s.LastPush(machine)
	return ok && now.Sub(p.At) <= StaleAfterPushes*p.Interval
}

// Put records a pushed fact. A push must say its interval, or staleness can't be judged.
func (s *FactStore) Put(from, key string, f Fact) error {
	if f.Interval <= 0 {
		return errors.New("fact push needs a positive interval")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.facts[from] == nil {
		s.facts[from] = map[string]Fact{}
	}
	s.facts[from][key] = f
	return nil
}

// Replace swaps in a machine's whole set of facts from one push. A fact the machine
// stops sending disappears, and its check goes UNKNOWN, rather than keeping its last value.
// notes and lists are keyed like values and may be nil.
func (s *FactStore) Replace(from string, values map[string]any, notes map[string]string, lists map[string][]string, at time.Time, interval time.Duration) error {
	if interval <= 0 {
		return errors.New("fact push needs a positive interval")
	}
	set := make(map[string]Fact, len(values))
	for k, v := range values {
		set[k] = Fact{Value: v, Note: notes[k], List: lists[k], At: at, Interval: interval}
	}
	p := Push{At: at, Interval: interval}
	s.mu.Lock()
	s.facts[from], s.pushes[from] = set, p
	save := s.save
	s.mu.Unlock()
	if save != nil {
		save(from, p, set)
	}
	return nil
}

func (s *FactStore) Get(from, key string) (Fact, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	f, ok := s.facts[from][key]
	return f, ok
}

// isTimestamp reports whether a pushed value is an RFC 3339 time.
func isTimestamp(v any) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	_, err := time.Parse(time.RFC3339, strings.TrimSpace(s))
	return err == nil
}

// evalPushes judges whether a machine still reports: GO while its pushes are fresh,
// FAULT once they stop. Before its first push since the cockpit started, UNKNOWN.
func evalPushes(c config.Check, store *FactStore, now time.Time) Result {
	r := Result{CheckedAt: now}
	p, ok := store.LastPush(c.Target)
	if !ok {
		r.State, r.Detail = UNKNOWN, "no push from "+c.Target+" yet"
		return r
	}
	age := now.Sub(p.At)
	if age > StaleAfterPushes*p.Interval {
		r.State, r.Detail = FAULT, fmt.Sprintf("last push from %s %s ago", c.Target, config.FormatDuration(age))
		return r
	}
	r.State, r.Detail = GO, fmt.Sprintf("pushed %s ago", config.FormatDuration(age))
	return r
}

// evalFact turns the stored fact for c into a result. Missing or stale is UNKNOWN,
// never GO: silence is the signal the push model exists to catch. When the machine is
// asleep, a "last OK" time keeps being judged on its last value, so a backup's age keeps
// counting while a desktop is off (keeps_counting: in checks.yaml); anything else from it
// reads ASLEEP.
func evalFact(c config.Check, store *FactStore, now time.Time, asleep bool) Result {
	f, ok := store.Get(c.From, c.Target)
	r := judgeFact(c, f, ok, now)
	if !ok && c.Optional && store.fresh(c.From, now) {
		return Result{State: UNKNOWN, Off: true, Detail: "off: not running yet", CheckedAt: now}
	}
	if r.State == UNKNOWN && asleep {
		if ok && c.KeepsCounting && isTimestamp(f.Value) && c.Limits.Any() {
			if j := judgeValue(c, f.Value, now); j.State != UNKNOWN {
				j.Detail = strings.TrimPrefix(j.Detail+"; "+c.From+" asleep", "; ")
				return j
			}
		}
		return Result{State: UNKNOWN, Off: true, Asleep: true, Detail: c.From + " is asleep", CheckedAt: now}
	}
	// A stale or missing fact keeps its own reason; an old note would be a guess.
	if f.Note != "" && r.State != UNKNOWN {
		r.Note = f.Note
		if r.Detail != "" {
			r.Detail += ": "
		}
		r.Detail += f.Note
	}
	if r.State != UNKNOWN {
		r.List = f.List
		// The number the row prints, when it isn't the one judged. Both arrive in the
		// same push, so the judged fact's freshness covers this one.
		if d, ok := store.Get(c.From, c.Display); ok && c.Display != "" {
			r.Value = valueText(d.Value)
		}
	}
	return r
}

func judgeFact(c config.Check, f Fact, ok bool, now time.Time) Result {
	r := Result{CheckedAt: now}
	if !ok {
		r.State, r.Detail = UNKNOWN, "no push from "+c.From
		return r
	}
	if age := now.Sub(f.At); age > StaleAfterPushes*f.Interval {
		r.State = UNKNOWN
		r.Detail = fmt.Sprintf("stale: last push from %s %s ago", c.From, config.FormatDuration(age))
		return r
	}
	return judgeValue(c, f.Value, now)
}

// judgeValue applies a check's expect: or thresholds to a value: a pushed fact, or a
// field of an http reply.
func judgeValue(c config.Check, value any, now time.Time) Result {
	r := Result{CheckedAt: now}
	// A fact program that failed, run through cockpit-push strict, pushes "exit N": a
	// problem whatever the check counts, never a value to judge.
	if c.Kind == config.Fact {
		if s := valueText(value); FailedExit(s) {
			r.State, r.Value, r.Detail = FAULT, s, "its program failed ("+s+")"
			return r
		}
	}
	// A fact with null_ok can say there is nothing to count down to, or why it can't say.
	if c.NullOK && c.Kind == config.Fact {
		s := valueText(value)
		if s == "none" {
			r.State, r.Value = GO, s
			return r
		}
		if why, ok := strings.CutPrefix(s, "unknown: "); ok {
			r.State, r.Detail = UNKNOWN, why
			return r
		}
	}
	if c.HasExpect {
		got := valueText(value)
		r.Value = got
		if got == c.Expect {
			r.State = GO
		} else {
			r.State, r.Detail = FAULT, fmt.Sprintf("is %s, expected %s", got, c.Expect)
		}
		return r
	}

	l := c.Limits
	var q *config.Quantity
	for _, t := range []*config.Quantity{l.WarnBelow, l.FaultBelow, l.WarnAbove, l.FaultAbove} {
		if t != nil {
			q = t
			break
		}
	}
	if q == nil { // no thresholds: presence and freshness are the check
		r.State, r.Value = GO, valueText(value)
		return r
	}

	v, display, err := measure(value, q.IsDuration, c.Countdown, now)
	if err != nil {
		r.State, r.Detail = UNKNOWN, "unreadable value: "+err.Error()
		return r
	}
	// A pushed countdown that has run out says nothing about what comes next: only a new
	// reading does. (An http one, a login's expiry, is judged as it stands.)
	if c.Countdown && c.Kind == config.Fact && v < 0 {
		r.State, r.Detail = UNKNOWN, "that time has passed since it was last read"
		return r
	}
	// An age judged only by *_above can't be negative: a time ahead of the cockpit (a wrong
	// clock, a local time written as UTC) would sit under every threshold for ever.
	if q.IsDuration && !c.Countdown && l.WarnBelow == nil && l.FaultBelow == nil && v < -MaxClockSkew.Seconds() {
		r.State, r.Detail = UNKNOWN, "that time is "+config.FormatDuration(time.Duration(-v*float64(time.Second)))+" in the future"
		return r
	}
	r.Value, r.Measure = display, &v
	below := func(t *config.Quantity) bool { return t != nil && v < num(t) }
	above := func(t *config.Quantity) bool { return t != nil && v > num(t) }
	switch {
	case below(l.FaultBelow):
		r.State, r.Detail = FAULT, "less than "+show(l.FaultBelow)
	case above(l.FaultAbove):
		r.State, r.Detail = FAULT, "more than "+show(l.FaultAbove)
	case below(l.WarnBelow):
		r.State, r.Detail = HOLD, "less than "+show(l.WarnBelow)
	case above(l.WarnAbove):
		r.State, r.Detail = HOLD, "more than "+show(l.WarnAbove)
	default:
		r.State = GO
	}
	return r
}

func num(q *config.Quantity) float64 {
	if q.IsDuration {
		return q.Duration.Seconds()
	}
	return q.Number
}

func show(q *config.Quantity) string {
	if q.IsDuration {
		return config.FormatDuration(q.Duration)
	}
	return strconv.FormatFloat(q.Number, 'f', -1, 64)
}

// measure reads a pushed value as a number comparable with the thresholds, plus how to
// display it. Against duration thresholds a value may be a duration ("36h", or a number
// of seconds) or an RFC 3339 timestamp, which is read as its age: backup.nightly.last_ok
// pushes when the backup last succeeded, and warn_above: 26h is about how long ago.
// With countdown, a timestamp is read as the time left until it: a login's expiry.
func measure(v any, wantDuration, countdown bool, now time.Time) (float64, string, error) {
	switch x := v.(type) {
	case float64:
		// ParseFloat reads "nan" and "inf", and NaN fails every threshold, so it would read GO.
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0, "", fmt.Errorf("%v is not a number", x)
		}
		if wantDuration {
			return x, config.FormatDuration(time.Duration(x * float64(time.Second))), nil
		}
		return x, strconv.FormatFloat(x, 'f', -1, 64), nil
	case int:
		return measure(float64(x), wantDuration, countdown, now)
	case string:
		s := strings.TrimSpace(x)
		if !wantDuration {
			n, err := strconv.ParseFloat(strings.TrimSuffix(s, "%"), 64)
			if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
				return 0, "", fmt.Errorf("%q is not a number", s)
			}
			return n, s, nil
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			age := now.Sub(t)
			if countdown {
				age = -age
			}
			return age.Seconds(), config.FormatDuration(age), nil
		}
		if n, err := strconv.ParseFloat(s, 64); err == nil {
			return measure(n, true, countdown, now)
		}
		d, err := config.ParseDuration(s)
		if err != nil {
			return 0, "", fmt.Errorf("%q is not a duration or timestamp", s)
		}
		return d.Seconds(), config.FormatDuration(d), nil
	}
	return 0, "", fmt.Errorf("%v (%T) is not a number", v, v)
}

var failedExitRE = regexp.MustCompile(`^exit -?[0-9]+$`)

// FailedExit says whether a pushed value is cockpit-push strict's mark of a failed fact
// program: "exit N".
func FailedExit(v string) bool { return failedExitRE.MatchString(v) }

// valueText is a fact's or a field's value as the board prints it and expect: compares it. A
// float64 (a JSON number) prints in full, not in fmt's exponent form: 1000000, not 1e+06.
func valueText(v any) string {
	if f, ok := v.(float64); ok {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}
