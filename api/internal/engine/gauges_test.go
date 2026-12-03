package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"cockpit/api/internal/config"
)

func TestGaugeBands(t *testing.T) {
	g := config.Gauge{High: 85, Critical: 92, Max: 95}
	for v, want := range map[float64]string{-5: Normal, 0: Normal, 74: Normal, 84.9: Normal, 85: High, 91.9: High, 92: Critical, 200: Critical} {
		if got := band(v, g); got != want {
			t.Errorf("band(%v) = %s, want %s", v, got, want)
		}
	}
}

func TestGaugeReading(t *testing.T) {
	for _, c := range []struct {
		value any
		unit  string
		want  float64
		ok    bool
	}{
		{"12%", "%", 12, true}, {"12", "%", 12, true}, {" 66 C ", "C", 66, true}, {"0.33", "", 0.33, true}, {41.5, "C", 41.5, true},
		{"66 C", "%", 0, false}, {"12%", "", 0, false}, {"", "%", 0, false}, {"n/a", "C", 0, false}, {"nan", "", 0, false}, {"inf", "", 0, false}, {true, "", 0, false},
	} {
		if got, ok := reading(c.value, c.unit); got != c.want && c.ok || ok != c.ok {
			t.Errorf("reading(%#v, %q) = %v %v, want %v %v", c.value, c.unit, got, ok, c.want, c.ok)
		}
	}
}

const gaugeRow = `
- name: BOX
  group: machines
  checks:
    - {name: reporting, pushes: box}
    - {name: disk, from: box, fact: disk, warn_above: 85%}
  gauges:
    - {name: CPU, from: box, fact: cpu, unit: "%", high: 80, critical: 95, max: 100}
    - {name: Disk, from: box, fact: disk, unit: "%", high: 85, critical: 95, max: 100}
    - {name: CPU temp, from: box, fact: temp, unit: C, high: 85, critical: 92, max: 95}
`

// A gauge in its critical band changes nothing but the gauge: no row state, no problem.
func TestGaugesAreInformationOnly(t *testing.T) {
	e, clk, _ := newEngine(t, gaugeRow, nil)
	push := func(facts map[string]any) Row {
		e.Facts().Replace("box", facts, map[string]string{"disk": "a note"}, nil, clk.now(), time.Minute)
		e.Cycle(context.Background())
		b := e.Board()
		if len(b.Problems) != 0 {
			t.Errorf("problems: %+v", b.Problems)
		}
		if _, err := json.Marshal(b); err != nil {
			t.Fatal(err)
		}
		return rowOf(b, "machines/BOX")
	}
	r := push(map[string]any{"cpu": "99%", "disk": "40%", "temp": "86 C"})
	if r.State != GO {
		t.Errorf("row = %s (%s), want GO", r.State, r.Detail)
	}
	want := []string{Critical, Normal, High}
	for i, g := range r.Gauges {
		if g.Value == nil || g.Band != want[i] {
			t.Errorf("%s = %+v, want %s", g.Name, g, want[i])
		}
	}
	if r.Gauges[1].Note != "a note" {
		t.Errorf("note = %q", r.Gauges[1].Note)
	}

	// An old push job sends the disk only, and rubbish is no reading.
	r = push(map[string]any{"disk": "40%", "temp": "NaN"})
	cpu, disk, temp := r.Gauges[0], r.Gauges[1], r.Gauges[2]
	if cpu.Value != nil || cpu.Band != "" || cpu.Why != "box does not send this reading" {
		t.Errorf("cpu = %+v", cpu)
	}
	if disk.Value == nil || *disk.Value != 40 || temp.Value != nil || !strings.Contains(temp.Why, "unreadable") {
		t.Errorf("disk = %+v, temp = %+v", disk, temp)
	}
	if r.State != GO {
		t.Errorf("row = %s, want GO: a missing gauge isn't a check", r.State)
	}

	clk.add(4 * time.Minute)
	e.Cycle(context.Background())
	for _, g := range rowOf(e.Board(), "machines/BOX").Gauges {
		if g.Value != nil || g.Why == "" {
			t.Errorf("a stale %s kept its value: %+v", g.Name, g)
		}
	}
}

func TestGaugesOfASleepingMachine(t *testing.T) {
	s := NewFactStore()
	now := time.Now()
	s.Replace("box", map[string]any{"cpu": "5%"}, nil, nil, now, time.Minute)
	g := gauge(config.Gauge{Name: "CPU", From: "box", Fact: "cpu", Unit: "%", High: 80, Critical: 95, Max: 100}, s, now, true)
	if g.Value != nil || g.Why != "box is asleep" {
		t.Errorf("got %+v", g)
	}
}

func TestGaugeConfig(t *testing.T) {
	const head = "- name: a\n  group: g\n  checks: [{name: r, pushes: m}]\n  gauges:\n    - "
	good := "{name: n, from: m, fact: f, unit: '%', high: 80, critical: 95, max: 100}"
	if _, err := config.Parse([]byte(head + good)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		"{from: m, fact: f, high: 1, critical: 2, max: 3}",
		"{name: n, fact: f, high: 1, critical: 2, max: 3}",
		"{name: n, from: m, high: 1, critical: 2, max: 3}",
		"{name: n, from: m, fact: f, critical: 2, max: 3}",
		"{name: n, from: m, fact: f, high: 1, max: 3}",
		"{name: n, from: m, fact: f, high: 1, critical: 2}",
		"{name: n, from: m, fact: f, high: 2, critical: 2, max: 3}",
		"{name: n, from: m, fact: f, high: 1, critical: 4, max: 3}",
		"{name: n, from: m, fact: f, high: 0, critical: 2, max: 3}",
		"{name: n, from: m, fact: f, high: .nan, critical: 2, max: 3}",
		"{name: n, from: m, fact: f, unit: F, high: 1, critical: 2, max: 3}",
		"{name: n, from: m, fact: f, hihg: 1, critical: 2, max: 3}",
		good + "\n    - " + good,
	} {
		if _, err := config.Parse([]byte(head + bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	for _, bad := range []string{
		"- {name: a, group: g, pushes: m, gauges: []}",
		"- name: a\n  group: g\n  checks: [{name: r, pushes: m, gauges: [" + good + "]}]",
	} {
		if _, err := config.Parse([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
