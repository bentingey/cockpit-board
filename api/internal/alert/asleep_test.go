package alert

import (
	"strings"
	"testing"
	"time"

	"cockpit/api/internal/engine"
)

// A row that goes off or asleep while its alert is open is not back: no message, and the
// incident stays open. Only a real GO afterwards sends Back.
func TestAsleepIsNotARecovery(t *testing.T) {
	now := noon
	ph := &phone{}
	a, err := New(open(t), ph.send, "", func() time.Time { return now }, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	step := func(d time.Duration, b engine.Board) {
		t.Helper()
		now = now.Add(d)
		a.Observe(b)
		a.Wait()
	}
	asleep := board(engine.UNKNOWN, false)
	asleep.Problems = nil
	asleep.Groups[0].Rows[0].Off = true
	step(0, board(engine.FAULT, false))
	step(Wait, board(engine.FAULT, false))
	step(time.Minute, asleep)
	step(10*time.Minute, asleep)
	if got := ph.titles(); got != "Cockpit: APP: Problem since 12:00 PM." {
		t.Fatalf("asleep spoke: %q", got)
	}
	if a.incidents["apps/APP"] == nil {
		t.Fatal("the incident closed when the row went asleep")
	}
	step(time.Minute, board(engine.GO, false))
	if got := ph.titles(); !strings.HasSuffix(got, " | Cockpit: APP: Back after 17 minutes.") || strings.Count(got, "|") != 1 {
		t.Errorf("recovery: %q", got)
	}
}
