package engine

import (
	"context"
	"testing"
	"time"

	"cockpit/api/internal/config"
)

const failAfterChecks = `
- name: app
  group: g
  from: box
  fact: app.state
  expect: ok
  fail_after: 90s
`

func TestFailAfterSitsOutAShortFault(t *testing.T) {
	e, clk, _ := newEngine(t, failAfterChecks, nil)
	step := func(value string, want State) {
		t.Helper()
		e.Facts().Replace("box", map[string]any{"app.state": value}, nil, nil, clk.now(), time.Minute)
		e.Cycle(context.Background())
		if r := rowOf(e.Board(), "g/app"); r.State != want {
			t.Errorf("%s at %s = %s (%s), want %s", value, clk.now().Format("15:04:05"), r.State, r.Detail, want)
		}
		clk.add(30 * time.Second)
	}
	// A first answer that is bad has nothing to hold on to.
	step("down", FAULT)
	step("ok", GO)
	// 60 s of failing, then fine: never red, and the next fault starts over.
	step("down", GO)
	step("down", GO)
	step("down", GO)
	step("ok", GO)
	step("down", GO)
	step("down", GO)
	step("down", GO)
	step("down", FAULT)
	step("down", FAULT)
	step("ok", GO)
}

func TestFailAfterConfig(t *testing.T) {
	for _, bad := range []string{
		"- {name: a, group: g, from: m, fact: f, expect: ok, fail_after: 6m}",
		"- {name: a, group: g, from: m, fact: f, expect: ok, fail_after: 0s}",
		"- {name: a, group: g, from: m, fact: f, expect: ok, fail_after: soon}",
		"- {name: a, group: g, tcp: 'h:22', on: h, sleeps: true, fail_after: 90s}",
	} {
		if _, err := config.Parse([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
