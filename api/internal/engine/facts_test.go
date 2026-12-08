package engine

import (
	"strings"
	"testing"
	"time"

	"cockpit/api/internal/config"
)

func factCheck(t *testing.T, yaml string) config.Check {
	t.Helper()
	rows, err := config.Parse([]byte(yaml))
	checks := config.Checks(rows)
	if err != nil {
		t.Fatal(err)
	}
	return checks[0]
}

func TestFactMissingIsUnknown(t *testing.T) {
	c := factCheck(t, `[{name: T, group: g, from: oldbox, fact: k, warn_below: 3d}]`)
	r := evalFact(c, NewFactStore(), time.Now(), false)
	if r.State != UNKNOWN || !strings.Contains(r.Detail, "no push from oldbox") {
		t.Errorf("got %+v", r)
	}
}

func TestFactStaleIsUnknown(t *testing.T) {
	now := time.Now()
	c := factCheck(t, `[{name: T, group: g, from: oldbox, fact: k, expect: active}]`)
	s := NewFactStore()
	s.Put("oldbox", "k", Fact{Value: "active", At: now.Add(-3 * time.Minute), Interval: time.Minute})
	if r := evalFact(c, s, now, false); r.State != GO {
		t.Errorf("exactly 3 intervals old should still count: %+v", r)
	}
	s.Put("oldbox", "k", Fact{Value: "active", At: now.Add(-3*time.Minute - time.Second), Interval: time.Minute})
	r := evalFact(c, s, now, false)
	if r.State != UNKNOWN || !strings.Contains(r.Detail, "stale") {
		t.Errorf("a fact past 3x its interval must be UNKNOWN, even if its value was good: %+v", r)
	}
}

func TestFactPutNeedsInterval(t *testing.T) {
	if err := NewFactStore().Put("m", "k", Fact{Value: 1.0, At: time.Now()}); err == nil {
		t.Error("want an error for a push with no interval")
	}
}

func TestFactEvaluation(t *testing.T) {
	now := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	token := `[{name: T, group: g, from: m, fact: k, warn_below: 3d, fault_below: 12h}]`
	backup := `[{name: T, group: g, from: m, fact: k, warn_above: 26h, fault_above: 50h}]`
	disk := `[{name: T, group: g, from: m, fact: k, warn_above: 85%, fault_above: 95%}]`
	sensors := `[{name: T, group: g, from: m, fact: k, warn_below: 12}]`
	unit := `[{name: T, group: g, from: m, fact: k, expect: active}]`
	flag := `[{name: T, group: g, from: m, fact: k, expect: true}]`
	bare := `[{name: T, group: g, from: m, fact: k}]`
	million := `[{name: T, group: g, from: m, fact: k, expect: 1000000}]`

	for _, tc := range []struct {
		name  string
		yaml  string
		value any
		state State
		shown string
	}{
		{"token fine", token, "6d", GO, "6d"},
		{"token near expiry", token, "2d", HOLD, "2d"},
		{"token nearly gone", token, "6h", FAULT, "6h"},
		{"token as seconds", token, float64(5 * 86400), GO, "5d"},
		{"token expired", token, "-1h", FAULT, "-1h"},
		{"backup ran 11h ago", backup, now.Add(-11 * time.Hour).Format(time.RFC3339), GO, "11h"},
		{"backup missed a night", backup, now.Add(-30 * time.Hour).Format(time.RFC3339), HOLD, "1d06h"},
		{"backup missed two", backup, now.Add(-60 * time.Hour).Format(time.RFC3339), FAULT, "2d12h"},
		{"disk ok", disk, "64%", GO, "64%"},
		{"disk filling", disk, 91.0, HOLD, "91"},
		{"disk full", disk, "96", FAULT, "96"},
		{"all sensors", sensors, 12.0, GO, "12"},
		{"one sensor out", sensors, 11.0, HOLD, "11"},
		{"unit active", unit, "active", GO, "active"},
		{"unit failed", unit, "failed", FAULT, "failed"},
		{"bool fact", flag, true, GO, "true"},
		{"no thresholds", bare, "anything", GO, "anything"},
		{"garbage number", disk, "lots", UNKNOWN, ""},
		{"garbage duration", backup, "yesterday", UNKNOWN, ""},
		{"wrong type", disk, []any{1}, UNKNOWN, ""},
		// A JSON number prints in full, not as 1e+06 (code review 2026-12-07, finding 13).
		{"a million matches expect", million, float64(1000000), GO, "1000000"},
		{"a million, no thresholds", bare, float64(1000000), GO, "1000000"},
		{"a fraction, no thresholds", bare, 2.5, GO, "2.5"},
		{"a large number", bare, 1.5e21, GO, "1500000000000000000000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := factCheck(t, tc.yaml)
			s := NewFactStore()
			s.Put("m", "k", Fact{Value: tc.value, At: now, Interval: time.Minute})
			r := evalFact(c, s, now, false)
			if r.State != tc.state || r.Value != tc.shown {
				t.Errorf("got %s %q (%s), want %s %q", r.State, r.Value, r.Detail, tc.state, tc.shown)
			}
		})
	}
}

// A note rides beside whatever the thresholds say, and is dropped once the fact is stale.
func TestFactNote(t *testing.T) {
	now := time.Now()
	c := factCheck(t, `[{name: T, group: g, from: m, fact: k, warn_below: 15}]`)
	s := NewFactStore()
	s.Replace("m", map[string]any{"k": "13"}, map[string]string{"k": "no answer from lamp 1"}, nil, now, time.Minute)
	if r := evalFact(c, s, now, false); r.State != HOLD || r.Detail != "less than 15: no answer from lamp 1" {
		t.Errorf("got %+v", r)
	}
	s.Replace("m", map[string]any{"k": "15"}, map[string]string{"k": "all in"}, nil, now, time.Minute)
	if r := evalFact(c, s, now, false); r.State != GO || r.Detail != "all in" {
		t.Errorf("got %+v", r)
	}
	if r := evalFact(c, s, now.Add(time.Hour), false); r.State != UNKNOWN || strings.Contains(r.Detail, "all in") {
		t.Errorf("a stale fact should not repeat its note: %+v", r)
	}
}

// A display fact is the number the row prints; the judged fact still decides the state.
func TestFactDisplayAndList(t *testing.T) {
	now := time.Now()
	c := factCheck(t, `[{name: T, group: g, from: m, fact: ready, display: waiting, warn_above: 0}]`)
	s := NewFactStore()
	list := map[string][]string{"ready": {"1a2b3c4\talex\tFix the login page"}}
	s.Replace("m", map[string]any{"ready": "0", "waiting": "3"}, nil, list, now, time.Minute)
	if r := evalFact(c, s, now, false); r.State != GO || r.Value != "3" || len(r.List) != 1 {
		t.Errorf("held: got %+v", r)
	}
	s.Replace("m", map[string]any{"ready": "3", "waiting": "3"}, nil, list, now, time.Minute)
	if r := evalFact(c, s, now, false); r.State != HOLD || r.Value != "3" {
		t.Errorf("ready: got %+v", r)
	}
	if r := evalFact(c, s, now.Add(time.Hour), false); r.State != UNKNOWN || len(r.List) != 0 {
		t.Errorf("a stale fact should not repeat its list: %+v", r)
	}
	s.Replace("m", map[string]any{"ready": "0", "waiting": float64(2000000)}, nil, list, now, time.Minute)
	if r := evalFact(c, s, now, false); r.Value != "2000000" {
		t.Errorf("a display number of two million: got %q", r.Value)
	}
}

// A limit reset: warns as its expiry comes close, never faults, and a value it can't
// vouch for is UNKNOWN, not GO.
func TestFactCountdown(t *testing.T) {
	c := factCheck(t, `[{name: R, group: quotas, from: laptop, fact: k, countdown: true, null_ok: true, warn_below: 3d, keeps_counting: true, about: the quota reset}]`)
	now := time.Now()
	for _, tc := range []struct {
		value string
		want  State
	}{
		{now.Add(10 * 24 * time.Hour).UTC().Format(time.RFC3339), GO},
		{now.Add(48 * time.Hour).UTC().Format(time.RFC3339), HOLD},
		{now.Add(-time.Hour).UTC().Format(time.RFC3339), UNKNOWN},
		{"none", GO},
		{"unknown: the list is old", UNKNOWN},
		{"soon", UNKNOWN},
	} {
		s := NewFactStore()
		s.Replace("laptop", map[string]any{"k": tc.value}, nil, nil, now, time.Minute)
		if r := evalFact(c, s, now, false); r.State != tc.want {
			t.Errorf("%q = %+v, want %s", tc.value, r, tc.want)
		}
		// With laptop asleep a known expiry keeps counting; anything else reads ASLEEP.
		r := evalFact(c, s, now.Add(time.Hour), true)
		if known := tc.want == HOLD || strings.HasPrefix(tc.value, "20") && tc.want == GO; known != !r.Asleep {
			t.Errorf("%q asleep = %+v", tc.value, r)
		}
	}
}

func TestFutureTimeIsUnknown(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	age := factCheck(t, `[{name: A, group: g, from: m, fact: k, warn_above: 26h}]`)
	left := factCheck(t, `[{name: B, group: g, from: m, fact: k, countdown: true, warn_below: 26h}]`)
	at := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	for _, tc := range []struct {
		name  string
		c     config.Check
		value string
		want  State
	}{
		{"an hour ahead", age, at(time.Hour), UNKNOWN},
		{"a week ahead", age, at(7 * 24 * time.Hour), UNKNOWN},
		{"clock skew", age, at(20 * time.Second), GO},
		{"past", age, at(-time.Hour), GO},
		{"countdown ahead", left, at(100 * time.Hour), GO},
	} {
		if r := judgeValue(tc.c, tc.value, now); r.State != tc.want {
			t.Errorf("%s: %s %q, want %s", tc.name, r.State, r.Detail, tc.want)
		}
	}
}

// A fact program that failed (cockpit-push strict pushes "exit N") reads FAULT with its
// error, whatever the check counts: never as a count that passes, never as UNKNOWN.
func TestFactFailedProgram(t *testing.T) {
	now := time.Now()
	for _, yaml := range []string{
		`[{name: T, group: g, from: m, fact: k, warn_above: 0}]`,
		`[{name: T, group: g, from: m, fact: k, warn_above: 120}]`,
		`[{name: T, group: g, from: m, fact: k}]`,
		`[{name: T, group: g, from: m, fact: k, expect: "0"}]`,
	} {
		c := factCheck(t, yaml)
		s := NewFactStore()
		s.Replace("m", map[string]any{"k": "exit 2"}, map[string]string{"k": "permission denied"}, nil, now, time.Minute)
		r := evalFact(c, s, now, false)
		if r.State != FAULT || r.Value != "exit 2" || r.Detail != "its program failed (exit 2): permission denied" {
			t.Errorf("%s: got %+v", yaml, r)
		}
	}
	// Only the exact mark counts.
	if !FailedExit("exit -1") || FailedExit("exit") || FailedExit("exited") || FailedExit("0") {
		t.Error("FailedExit reads the wrong values")
	}
}
