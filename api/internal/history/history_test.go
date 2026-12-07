package history

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cockpit/api/internal/engine"
)

var t0 = time.Date(2026, 9, 30, 10, 0, 0, 0, time.UTC)

func board(at time.Time, rows ...engine.Row) engine.Board {
	return engine.Board{GeneratedAt: at, Groups: []engine.Group{{Name: "g", Rows: rows}}}
}

func rowA(s engine.State) engine.Row {
	return engine.Row{ID: "g/A", Kind: "tcp", State: s}
}

// run observes row A in state s every 30s from `from` for d.
func run(t *testing.T, h *History, from time.Time, d time.Duration, s engine.State) time.Time {
	t.Helper()
	at := from
	for ; at.Before(from.Add(d)); at = at.Add(30 * time.Second) {
		if err := h.Observe(board(at, rowA(s))); err != nil {
			t.Fatal(err)
		}
	}
	return at
}

func strip(t *testing.T, h *History, at time.Time) string {
	t.Helper()
	b := board(at, rowA(engine.GO))
	if err := h.Annotate(&b); err != nil {
		t.Fatal(err)
	}
	var s strings.Builder
	for _, st := range b.Groups[0].Rows[0].Strip {
		s.WriteByte(map[engine.State]byte{engine.GO: '.', engine.HOLD: '!', engine.FAULT: 'x', engine.UNKNOWN: '?'}[st])
	}
	return s.String()
}

func TestStripShowsAnOutage(t *testing.T) {
	h, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()

	at := run(t, h, t0, 3*time.Hour, engine.GO)        // 10:00-13:00 fine
	at = run(t, h, at, 4*time.Minute, engine.FAULT)    // 13:00 a 4-minute outage
	at = run(t, h, at, 56*time.Minute, engine.GO)      // back
	at = run(t, h, at, 20*time.Minute, engine.HOLD)    // 14:00 trending wrong
	at = run(t, h, at, 40*time.Minute, engine.GO)      //
	at = at.Add(2 * time.Hour)                         // 15:00-17:00 the cockpit was down
	at = run(t, h, at, 50*time.Minute, engine.GO)      // 17:00 back
	at = run(t, h, at, 10*time.Minute, engine.UNKNOWN) // stale data for 10 minutes
	at = run(t, h, at, 30*time.Minute, engine.GO)      // 18:00, half an hour in

	// Hours oldest first, ending with 18:00, the current hour: 10-12 fine, 13 the fault,
	// 14 the hold, 15-16 unwatched, 17 too much stale data, 18 fine so far.
	got := strip(t, h, at)
	if got[len(got)-9:] != "...x!???." {
		t.Errorf("strip %s, want its last 9 hours ...x!???.", got)
	}
	if strings.Trim(got[:len(got)-9], "?") != "" {
		t.Errorf("hours before any data should be UNKNOWN: %s", got)
	}
}

func TestSinceSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.db")
	h, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	at := run(t, h, t0, time.Minute, engine.GO)
	at = run(t, h, at, time.Minute, engine.FAULT)
	faultAt := at.Add(-time.Minute)
	h.Close()

	h, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	b := board(at.Add(time.Hour), rowA(engine.FAULT))
	h.Annotate(&b)
	if got := b.Groups[0].Rows[0].Since; !got.Equal(faultAt) {
		t.Errorf("since after a restart = %v, want the fault's start %v", got, faultAt)
	}
	// Same state after the restart: no new change logged.
	h.Observe(b)
	d, _ := h.Detail("g/A", b.GeneratedAt)
	if len(d.Events) != 2 || d.Events[0].To != "FAULT" || d.Events[1].From != "-" {
		t.Errorf("events %+v", d.Events)
	}
}

func TestProblemTimesSurviveRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.db")
	h, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	at := run(t, h, t0, time.Minute, engine.FAULT)
	h.Close()

	h, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	// After a restart the engine dates the row, and so its card, from the restart.
	restart := at.Add(time.Hour)
	lastOK := t0.Add(-48 * time.Hour)
	a := rowA(engine.FAULT)
	a.Since = restart
	late := engine.Row{ID: "g/B", Kind: "fact", State: engine.FAULT, Since: restart}
	b := board(restart, a, late)
	b.Problems = []engine.Problem{
		{Row: "g/A", Since: restart, At: restart},
		{Row: "g/B", Since: restart, At: lastOK},
	}
	if err := h.Annotate(&b); err != nil {
		t.Fatal(err)
	}
	if p := b.Problems[0]; !p.Since.Equal(t0) || !p.At.Equal(t0) {
		t.Errorf("since %v, at %v, want both %v", p.Since, p.At, t0)
	}
	if p := b.Problems[1]; !p.At.Equal(lastOK) {
		t.Errorf("late job's at = %v, want its last success %v", p.At, lastOK)
	}
}

func TestOffIsLoggedAndCountedUnknown(t *testing.T) {
	h, _ := Open(":memory:")
	defer h.Close()
	laptop := engine.Row{ID: "g/A", Kind: "tcp", State: engine.UNKNOWN, Off: true}
	for at := t0; at.Before(t0.Add(time.Hour)); at = at.Add(30 * time.Second) {
		h.Observe(board(at, laptop))
	}
	d, _ := h.Detail("g/A", t0.Add(time.Hour))
	if d.Events[0].To != "OFF" || d.UptimePct != nil {
		t.Errorf("events %+v uptime %v", d.Events, d.UptimePct)
	}
}

func TestDetail(t *testing.T) {
	h, _ := Open(":memory:")
	defer h.Close()
	disk := func(at time.Time, v string) engine.Board {
		return board(at, engine.Row{ID: "g/A", Kind: "fact", State: engine.GO, Value: v})
	}
	at := t0
	for i := 0; i < 40; i++ { // 20 minutes, a sample every 5
		h.Observe(disk(at, "19%"))
		at = at.Add(30 * time.Second)
	}
	h.Observe(board(at, engine.Row{ID: "g/A", Kind: "fact", State: engine.FAULT, Value: "96%"}))
	at = at.Add(30 * time.Second)
	h.Observe(board(at, engine.Row{ID: "g/A", Kind: "fact", State: engine.GO, Value: "active"}))

	d, err := h.Detail("g/A", at)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Days) != 90 || d.Days[89] != engine.FAULT || d.Days[0] != engine.UNKNOWN {
		t.Errorf("days: first %s, today %s (%d)", d.Days[0], d.Days[89], len(d.Days))
	}
	if d.UptimePct == nil || *d.UptimePct < 97 || *d.UptimePct >= 100 {
		t.Errorf("uptime %v", d.UptimePct)
	}
	if len(d.Samples) != 5 || d.Samples[0].Value != 19 || d.Samples[4].Value != 96 {
		t.Errorf("samples %+v (every 5 minutes, numbers only)", d.Samples)
	}
	if len(d.Events) != 3 || d.Events[0].To != "GO" || d.Events[1].To != "FAULT" {
		t.Errorf("events, newest first: %+v", d.Events)
	}
}

func TestPrune(t *testing.T) {
	h, _ := Open(":memory:")
	defer h.Close()
	run(t, h, t0, time.Minute, engine.FAULT)
	later := t0.Add(Keep + 2*time.Hour)
	run(t, h, later, time.Minute, engine.GO)
	var n int
	h.db.QueryRow(`SELECT COUNT(*) FROM changes WHERE at < ?`, later.Add(-Keep).Unix()).Scan(&n)
	if n != 0 {
		t.Errorf("%d changes older than 90 days survived", n)
	}
	h.db.QueryRow(`SELECT COUNT(*) FROM hourly WHERE hour < ?`, later.Add(-Keep).Unix()).Scan(&n)
	if n != 0 {
		t.Errorf("%d hourly rows older than 90 days survived", n)
	}
}

func TestCell(t *testing.T) {
	start := t0
	end := start.Add(time.Hour)
	for _, tc := range []struct {
		b    bucket
		now  time.Time
		want engine.State
	}{
		{bucket{}, end, engine.UNKNOWN},
		{bucket{go_: 3600}, end, engine.GO},
		{bucket{go_: 3570, fault: 30}, end, engine.FAULT},
		{bucket{go_: 3000, hold: 600}, end, engine.HOLD},
		{bucket{go_: 3000, unknown: 600}, end, engine.UNKNOWN},
		{bucket{go_: 3000}, end, engine.UNKNOWN},                   // 10 minutes nobody watched
		{bucket{go_: 3300}, end, engine.GO},                        // 5 minutes: a restart
		{bucket{go_: 600}, start.Add(10 * time.Minute), engine.GO}, // the current hour so far
	} {
		if got := cell(tc.b, start, end, tc.now); got != tc.want {
			t.Errorf("%+v at %v: %s, want %s", tc.b, tc.now.Sub(start), got, tc.want)
		}
	}
}

// Planned work is logged as MAINT and counted unknown: no red cell, no downtime.
func TestMaintenanceIsLoggedAndCountedUnknown(t *testing.T) {
	h, _ := Open(":memory:")
	defer h.Close()
	end := t0.Add(time.Hour)
	row := engine.Row{ID: "g/A", Kind: "tcp", State: engine.FAULT, Maintenance: &end}
	for at := t0; at.Before(end); at = at.Add(30 * time.Second) {
		h.Observe(board(at, row))
	}
	d, _ := h.Detail("g/A", end)
	if d.Events[0].To != "MAINT" || d.UptimePct != nil {
		t.Errorf("events %+v uptime %v", d.Events, d.UptimePct)
	}
	if s := strip(t, h, end.Add(-time.Second)); strings.Contains(s, "x") {
		t.Errorf("a red cell during maintenance: %s", s)
	}
}

// The board read asks for every check's hours since a time, so it must not scan the table.
func TestHourlyReadUsesTheHourIndex(t *testing.T) {
	h, err := Open(filepath.Join(t.TempDir(), "h.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	rows, err := h.DB().Query(`EXPLAIN QUERY PLAN SELECT check_id, hour, go, hold, fault, unknown FROM hourly WHERE hour >= ?`, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if got := strings.Join(plan, "; "); !strings.Contains(got, "hourly_by_hour") {
		t.Errorf("the hours query does not use the hour index: %s", got)
	}
}
