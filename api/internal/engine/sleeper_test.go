package engine

import (
	"context"
	"testing"
	"time"

	"cockpit/api/internal/config"
)

// After a restart that dropped the reach check's saved answer, a machine's old push is
// not a fault until the reach check has said whether it is asleep.
func TestSilentSleeperWaitsForItsReachCheck(t *testing.T) {
	answer := make(chan struct{})
	probe := func(ctx context.Context, c config.Check) Result {
		<-answer
		return Result{State: FAULT, Detail: "no answer"}
	}
	e, clk, _ := newEngine(t, `
- name: MAC
  group: machines
  checks:
    - {name: answers, tcp: 'mac:22', on: mac, sleeps: true, asleep_when_down: true}
    - {name: reporting, pushes: mac}
`, probe)
	e.Facts().Replace("mac", map[string]any{"a": "b"}, nil, nil, clk.now().Add(-11*time.Hour), time.Minute)
	// The cockpit stopped a minute ago, with the laptop long silent and no answer of the
	// reach check's to put back.
	e.Restore([]Saved{{Check: "gone", Result: Result{CheckedAt: clk.now().Add(-time.Minute)}}})
	id := "machines/MAC/reporting"
	if r := rowOf(e.Board(), id); r.State != UNKNOWN {
		t.Errorf("before the probe answers: %s (%s), want UNKNOWN", r.State, r.Detail)
	}
	running, limit := e.cycle(context.Background())
	close(answer)
	e.settle(context.Background(), running, limit)
	if r := rowOf(e.Board(), id); !r.Asleep {
		t.Errorf("after the probe: %s (%s), want asleep", r.State, r.Detail)
	}
}
