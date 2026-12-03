package engine

import (
	"testing"
	"time"
)

func maintBoard(now time.Time) Board {
	check := func(id, machine string, s State) Row {
		return Row{ID: id, Name: id, Machine: machine, State: s, About: id}
	}
	mixed := Row{ID: "m/GAME", Group: "m", Name: "GAME", State: FAULT, Parts: []Row{
		check("m/GAME/server", "gamebox", FAULT), check("m/GAME/disk", "laptop", HOLD),
	}}
	b := Board{GeneratedAt: now, State: FAULT, Groups: []Group{{Name: "m", State: FAULT, Rows: []Row{
		mixed,
		check("m/LOBBY", "gamebox", UNKNOWN),
		check("m/SLOW", "gamebox", HOLD),
		check("m/OTHER", "server", GO),
	}}}}
	b.Problems = problems(b.Groups[0].Rows, now)
	return b
}

func TestMaintain(t *testing.T) {
	now := time.Date(2026, 12, 6, 13, 0, 0, 0, time.UTC)
	end := now.Add(15 * time.Minute)

	b := maintBoard(now)
	b.Maintain(Maintenance{"gamebox": end})
	rows := b.Groups[0].Rows
	// FAULT covered, HOLD not: the row is judged on the HOLD, and its panel with it.
	if rows[0].State != HOLD || rows[0].Maintenance != nil || rows[0].Parts[0].Maintenance == nil || rows[0].Parts[1].Maintenance != nil {
		t.Fatalf("mixed row: %+v", rows[0])
	}
	if rows[1].Maintenance == nil || rows[1].State != UNKNOWN || Label(rows[1]) != "MAINT" {
		t.Fatalf("covered UNKNOWN row: %+v", rows[1])
	}
	if rows[2].Maintenance != nil || rows[2].State != HOLD {
		t.Fatalf("HOLD is never covered: %+v", rows[2])
	}
	for _, p := range b.Problems {
		if p.State != HOLD {
			t.Fatalf("a covered problem still has a panel: %+v", p)
		}
	}
	if len(b.Problems) != 2 || len(b.Maintenance) != 2 || b.Maintenance[0].Until == nil || !b.Maintenance[0].Until.Equal(end) {
		t.Fatalf("panels: %+v maintenance: %+v", b.Problems, b.Maintenance)
	}
	if b.State != HOLD || b.Counts["MAINT"] != 1 || b.Counts["HOLD"] != 2 || b.Counts["FAULT"] != 0 || b.Counts["UNKNOWN"] != 0 {
		t.Fatalf("roll-up: %s %v", b.State, b.Counts)
	}
	// A dismissal afterwards counts a covered row once.
	b.Dismiss(func(Problem) bool { return true })
	if b.State != GO || b.Counts["MAINT"] != 1 || b.Counts["DISMISSED"] != 2 || b.Counts["UNKNOWN"] != 0 {
		t.Fatalf("after dismiss: %s %v", b.State, b.Counts)
	}

	// A row target covers that row only; an expired window covers nothing.
	b = maintBoard(now)
	b.Maintain(Maintenance{"m/LOBBY": end})
	if b.State != FAULT || b.Counts["MAINT"] != 1 || len(b.Maintenance) != 1 {
		t.Fatalf("row target: %s %v", b.State, b.Counts)
	}
	b = maintBoard(end)
	b.Maintain(Maintenance{"gamebox": end, "m/LOBBY": end})
	if b.State != FAULT || len(b.Maintenance) != 0 || b.Groups[0].Rows[1].Maintenance != nil {
		t.Fatalf("expired: %s %+v", b.State, b.Maintenance)
	}
}
