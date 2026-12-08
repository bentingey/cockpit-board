package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"cockpit/api/internal/config"
)

// A row of several checks reads as its worst, takes its value and detail from that
// check, and while all is well prints only a show: check's value.
func TestRowRollUp(t *testing.T) {
	e, clk, _ := newEngine(t, `
- name: SENSORS
  group: apps
  checks:
    - {name: ha, tcp: "h:1", about: the sensor hub}
    - {name: sensors, from: server, fact: off, warn_above: 7, show: true, note: true, about: the sensors, problem: "{value} sensors aren't answering ({note})"}
- name: APP
  group: apps
  checks:
    - {name: page, tcp: "h:2", about: the web app}
    - {name: FAULT sync, tcp: "h:3", about: the laptop's copy of the files}
    - {name: review, from: laptop, fact: review, warn_above: 8d, optional: true}
`, probeBy(nil, nil))
	push := func(off string, note string) {
		e.Facts().Replace("server", map[string]any{"off": off}, map[string]string{"off": note}, nil, clk.now(), time.Minute)
		e.Facts().Replace("laptop", map[string]any{}, nil, nil, clk.now(), time.Minute)
	}
	push("2", "offline: lamp 2, lamp 3")
	e.Cycle(context.Background())
	b := settle(t, e, "apps/SENSORS/ha", "apps/APP/page", "apps/APP/FAULT sync")

	sensors := rowOf(b, "apps/SENSORS")
	if sensors.State != GO || sensors.Value != "2" || !sensors.Note || sensors.Lead != "apps/SENSORS/sensors" {
		t.Errorf("SENSORS while GO: %+v", sensors)
	}
	app := rowOf(b, "apps/APP")
	if app.State != FAULT || app.Lead != "apps/APP/FAULT sync" || len(app.Parts) != 3 {
		t.Errorf("APP: %s lead %s", app.State, app.Lead)
	}
	if review := rowOf(b, "apps/APP/review"); !review.Off || review.Asleep {
		t.Errorf("an optional fact laptop doesn't send yet is off: %+v", review)
	}
	if len(b.Problems) != 1 {
		t.Fatalf("problems: %+v", b.Problems)
	}
	p := b.Problems[0]
	if p.Head != "The laptop's copy of the files isn't answering (connection refused)." || p.Body != "" {
		t.Errorf("APP's panel: %q / %q", p.Head, p.Body)
	}

	push("9", "offline: a, b")
	clk.add(30 * time.Second)
	e.Cycle(context.Background())
	answeredAt(t, e, clk.now(), "apps/SENSORS/ha")
	b = e.Board()
	if p := problemOf(b, "apps/SENSORS"); p.Head != "9 sensors aren't answering (offline: a, b)." || p.State != HOLD {
		t.Errorf("SENSORS' panel: %+v", p)
	}
	if sensors := rowOf(b, "apps/SENSORS"); sensors.Value != "9" || sensors.State != HOLD {
		t.Errorf("SENSORS on HOLD: %+v", sensors)
	}
	if b.Counts["FAULT"] != 1 || b.Counts["HOLD"] != 1 || b.Rows != 2 || b.Checks != 5 {
		t.Errorf("counts are rows: %v, %d rows, %d checks", b.Counts, b.Rows, b.Checks)
	}
}

// A failed fact program's panel names the exit and the error, not the check's problem: text,
// which would read "exit 2" as a count.
func TestFailedFactPanel(t *testing.T) {
	e, clk, _ := newEngine(t, `
- name: JOBS
  group: apps
  checks:
    - {name: collector, from: pc, fact: c, warn_above: 0, about: the job queue reader, problem: "The collector failed {value|check|checks} ({note})"}
`, probeBy(nil, nil))
	e.Facts().Replace("pc", map[string]any{"c": "exit 3"}, map[string]string{"c": "queue-read: refused"}, nil, clk.now(), time.Minute)
	e.Cycle(context.Background())
	b := e.Board()
	p := problemOf(b, "apps/JOBS")
	if p.State != FAULT || p.Head != "The job queue reader can't be read: its program failed (exit 3): queue-read: refused." {
		t.Errorf("panel: %+v", p)
	}
}

func problemOf(b Board, row string) Problem {
	for _, p := range b.Problems {
		if p.Row == row {
			return p
		}
	}
	return Problem{}
}

// laptop off: its reach check fails and its pushes stop, so its checks read ASLEEP and
// leave the roll-up, while a backup's age keeps counting from its last value.
func TestAsleep(t *testing.T) {
	down := map[string]bool{}
	probe := func(_ context.Context, c config.Check) Result {
		if down[c.Machine] {
			return Result{State: FAULT, Detail: "timed out"}
		}
		return Result{State: GO}
	}
	e, clk, _ := newEngine(t, `
- name: LAPTOP
  group: machines
  checks:
    - {name: answers, tcp: "laptop.tail0000.ts.net:22", sleeps: true}
    - {name: reporting, pushes: laptop}
    - {name: cache, from: laptop, fact: cache, expect: active}
- name: BACKUPS
  group: backups
  checks:
    - {name: laptop, from: laptop, fact: backup.last_ok, warn_above: 36h, fault_above: 74h, about: laptop's backup, keeps_counting: true}
    - {name: sync, from: laptop, fact: sync.last_ok, warn_above: 15m}
`, probe)
	start := clk.now()
	e.Facts().Replace("laptop", map[string]any{"cache": "active", "backup.last_ok": start.Add(-2 * time.Hour).Format(time.RFC3339),
		"sync.last_ok": start.Format(time.RFC3339)},
		nil, nil, start, time.Minute)
	e.Cycle(context.Background())
	answeredAt(t, e, start, "machines/LAPTOP/answers")
	if b := e.Board(); rowOf(b, "machines/LAPTOP").State != GO || b.State != GO {
		t.Fatalf("awake: %+v", rowOf(b, "machines/LAPTOP"))
	}

	// laptop goes to sleep. The first cycle sees the failed connect, the next one (pushes
	// now stale too) calls it asleep.
	down["laptop"] = true
	clk.add(10 * time.Minute)
	e.Cycle(context.Background())
	answeredAt(t, e, clk.now(), "machines/LAPTOP/answers")
	clk.add(30 * time.Second)
	e.Cycle(context.Background())
	answeredAt(t, e, clk.now(), "machines/LAPTOP/answers")
	b := e.Board()
	laptop := rowOf(b, "machines/LAPTOP")
	if !laptop.Asleep || !laptop.Off {
		t.Errorf("laptop asleep: %+v", laptop)
	}
	for _, id := range []string{"machines/LAPTOP/answers", "machines/LAPTOP/reporting", "machines/LAPTOP/cache"} {
		if p := rowOf(b, id); !p.Asleep {
			t.Errorf("%s: %s %q, want ASLEEP", id, p.State, p.Detail)
		}
	}
	if bk := rowOf(b, "backups/BACKUPS"); bk.State != GO || bk.Asleep {
		t.Errorf("backup age while asleep: %+v", bk)
	}
	if b.State != GO || len(b.Problems) != 0 || b.Counts["ASLEEP"] != 1 {
		t.Errorf("an asleep laptop is no problem: %s %v %+v", b.State, b.Counts, b.Problems)
	}

	// Two days on, the backup's age has kept counting past its warning. (Cycles come
	// every 30s; the jump needs one to refresh the probe before laptop reads asleep again.)
	clk.add(48 * time.Hour)
	e.Cycle(context.Background())
	answeredAt(t, e, clk.now(), "machines/LAPTOP/answers")
	clk.add(30 * time.Second)
	e.Cycle(context.Background())
	answeredAt(t, e, clk.now(), "machines/LAPTOP/answers")
	b = e.Board()
	if bk := rowOf(b, "backups/BACKUPS"); bk.State != HOLD || !strings.HasPrefix(bk.Value, "2d") {
		t.Errorf("backup age two days later: %+v", bk)
	}
	if s := rowOf(b, "backups/BACKUPS/sync"); !s.Asleep {
		t.Errorf("a sync that runs only while laptop is on reads ASLEEP, not late: %+v", s)
	}
	if p := problemOf(b, "backups/BACKUPS"); p.Head != "Laptop's backup is late." || !p.At.Equal(start.Add(-2*time.Hour)) {
		t.Errorf("panel: %q, went wrong at %v, want when it last worked (%v)", p.Head, p.At, start.Add(-2*time.Hour))
	}
}

// A closed laptop: its push job still reports from dark wakes, but SSH doesn't answer.
// With asleep_when_down its answers check reads ASLEEP, not FAULT, and makes no problem.
func TestAsleepWhenDown(t *testing.T) {
	down := false
	probe := func(_ context.Context, c config.Check) Result {
		if down {
			return Result{State: FAULT, Detail: "timed out"}
		}
		return Result{State: GO}
	}
	e, clk, _ := newEngine(t, `
- name: LAPTOP
  group: machines
  checks:
    - {name: answers, tcp: "laptop.tail0000.ts.net:22", sleeps: true, asleep_when_down: true}
    - {name: reporting, pushes: laptop}
    - {name: failed, from: laptop, fact: launchd.failed, warn_above: 0}
`, probe)
	push := func() {
		e.Facts().Replace("laptop", map[string]any{"launchd.failed": "0"}, nil, nil, clk.now(), time.Minute)
	}
	push()
	e.Cycle(context.Background())
	answeredAt(t, e, clk.now(), "machines/LAPTOP/answers")
	if b := e.Board(); rowOf(b, "machines/LAPTOP").State != GO {
		t.Fatalf("awake: %+v", rowOf(b, "machines/LAPTOP"))
	}

	down = true
	clk.add(time.Minute)
	push()
	e.Cycle(context.Background())
	answeredAt(t, e, clk.now(), "machines/LAPTOP/answers")
	b := e.Board()
	if a := rowOf(b, "machines/LAPTOP/answers"); !a.Asleep || !a.Off {
		t.Errorf("answers with fresh pushes: %s %q, want ASLEEP", a.State, a.Detail)
	}
	if r := rowOf(b, "machines/LAPTOP/reporting"); r.State != GO || r.Asleep {
		t.Errorf("reporting: %+v", r)
	}
	if m := rowOf(b, "machines/LAPTOP"); m.State != GO {
		t.Errorf("row: %s %q, want GO", m.State, m.Detail)
	}
	if b.State != GO || len(b.Problems) != 0 {
		t.Errorf("a closed laptop is no problem: %s %+v", b.State, b.Problems)
	}
}

// A machine that answers but stopped pushing is not asleep: its facts are UNKNOWN and
// its reporting check is a FAULT.
func TestAwakeButSilent(t *testing.T) {
	e, clk, _ := newEngine(t, `
- name: LAPTOP
  group: machines
  checks:
    - {name: answers, tcp: "laptop.tail0000.ts.net:22", sleeps: true}
    - {name: reporting, pushes: laptop, about: laptop's reports to the cockpit, urgent: true}
    - {name: cache, from: laptop, fact: cache, expect: active}
`, probeBy(nil, nil))
	e.Facts().Replace("laptop", map[string]any{"cache": "active"}, nil, nil, clk.now(), time.Minute)
	clk.add(10 * time.Minute)
	e.Cycle(context.Background())
	answeredAt(t, e, clk.now(), "machines/LAPTOP/answers")
	b := e.Board()
	if r := rowOf(b, "machines/LAPTOP/reporting"); r.State != FAULT {
		t.Errorf("reporting: %+v", r)
	}
	if r := rowOf(b, "machines/LAPTOP/cache"); r.State != UNKNOWN || r.Asleep {
		t.Errorf("cache: %+v", r)
	}
	p := problemOf(b, "machines/LAPTOP")
	if p.Head != "Laptop stopped reporting to the cockpit 10 minutes ago." || !p.Urgent {
		t.Errorf("panel: %+v", p)
	}
}

// A machine that stops answering takes the rows that broke with it into its own panel.
func TestMachineDownFoldsItsRows(t *testing.T) {
	probe := func(_ context.Context, c config.Check) Result {
		if c.Machine == "gamebox" {
			return Result{State: FAULT, Detail: "timed out"}
		}
		return Result{State: GO}
	}
	e, _, _ := newEngine(t, `
- name: GAME
  group: games
  checks:
    - {name: server, minecraft: "gamebox.tail0000.ts.net:25565", about: the main server}
    - {name: from the internet, tcp: "mc.example.com:25565", on: gamebox}
- name: WEBSITES
  group: apps
  checks:
    - {name: site, http: "https://example.com/"}
    - {name: map, http: "http://gamebox.tail0000.ts.net:8080/"}
- name: GAMEBOX
  group: machines
  checks:
    - {name: answers, tcp: "gamebox.tail0000.ts.net:22", reach: true, about: gamebox}
`, probe)
	e.Cycle(context.Background())
	b := settle(t, e, "games/GAME/server", "games/GAME/from the internet", "apps/WEBSITES/site", "apps/WEBSITES/map", "machines/GAMEBOX/answers")
	if len(b.Problems) != 1 {
		t.Fatalf("one panel for one outage, got %+v", b.Problems)
	}
	p := b.Problems[0]
	if p.Row != "machines/GAMEBOX" || strings.Join(p.Affects, ",") != "GAME,WEBSITES" ||
		!strings.HasSuffix(p.Body, "Down with it: GAME and WEBSITES.") {
		t.Errorf("panel: %+v", p)
	}
	if rowOf(b, "games/GAME").State != FAULT {
		t.Error("the folded rows still read FAULT on the board")
	}
}

func TestPushesVerb(t *testing.T) {
	c := factCheck(t, `[{name: R, group: g, pushes: server}]`)
	s := NewFactStore()
	now := time.Now()
	if r := evalPushes(c, s, now); r.State != UNKNOWN {
		t.Errorf("never pushed: %+v", r)
	}
	s.Replace("server", map[string]any{}, nil, nil, now, time.Minute)
	if r := evalPushes(c, s, now.Add(2*time.Minute)); r.State != GO {
		t.Errorf("fresh: %+v", r)
	}
	if r := evalPushes(c, s, now.Add(4*time.Minute)); r.State != FAULT || r.Detail != "last push from server 4m ago" {
		t.Errorf("stopped: %+v", r)
	}
}

func TestHTTPFieldCountdown(t *testing.T) {
	c := factCheck(t, `[{name: L, group: g, http: "http://h/", field: auth.expires, countdown: true, warn_below: 1d, fault_below: 4h, about: the certificate}]`)
	soon := time.Now().Add(20 * time.Hour).UTC().Format(time.RFC3339)
	r := judgeField(c, []byte(`{"auth": {"expires": "`+soon+`"}}`), time.Millisecond)
	if r.State != HOLD || !strings.HasPrefix(r.Value, "19h") && !strings.HasPrefix(r.Value, "20h") {
		t.Errorf("20h left: %+v", r)
	}
	if s := sentence(Row{About: c.About, State: HOLD, Detail: r.Detail, Value: r.Value, measure: r.Measure, Kind: "http"}); !strings.HasPrefix(s, "The certificate runs out in 2") {
		t.Errorf("sentence: %q", s)
	}
	if r := judgeField(c, []byte(`{"auth": {}}`), 0); r.State != UNKNOWN {
		t.Errorf("missing field: %+v", r)
	}
	if r := judgeField(c, []byte(`<html>`), 0); r.State != UNKNOWN {
		t.Errorf("not JSON: %+v", r)
	}
}

// An app's health endpoint: a 503 already faults the plain checks when its data or its
// queue is stale; these judge what a 200 can still hide.
func TestAppAlertSamples(t *testing.T) {
	queue := factCheck(t, `[{name: A, group: g, http: "http://h/", field: oldest_job_queued_at, null_ok: true, warn_above: 10m, fault_above: 30m, about: the job queue}]`)
	cert := factCheck(t, `[{name: L, group: g, http: "http://h/", field: cert_expires_at, countdown: true, warn_below: 2d, fault_below: 1d, about: the certificate}]`)
	ago := func(d time.Duration) string { return time.Now().Add(-d).UTC().Format(time.RFC3339) }
	ahead := func(d time.Duration) string { return time.Now().Add(d).UTC().Format(time.RFC3339) }
	cases := []struct {
		name string
		c    config.Check
		body string
		want State
	}{
		{"queue empty", queue, `{"queue_length": 0, "oldest_job_queued_at": null}`, GO},
		{"job 5m old", queue, `{"oldest_job_queued_at": "` + ago(5*time.Minute) + `"}`, GO},
		{"job 20m old", queue, `{"oldest_job_queued_at": "` + ago(20*time.Minute) + `"}`, HOLD},
		{"job stuck 45m", queue, `{"oldest_job_queued_at": "` + ago(45*time.Minute) + `"}`, FAULT},
		{"field missing", queue, `{"queue_length": 0}`, UNKNOWN},
		{"cert 5 days", cert, `{"cert_expires_at": "` + ahead(120*time.Hour) + `"}`, GO},
		{"cert 20h", cert, `{"cert_expires_at": "` + ahead(20*time.Hour) + `"}`, FAULT},
	}
	for _, tc := range cases {
		if r := judgeField(tc.c, []byte(tc.body), 0); r.State != tc.want {
			t.Errorf("%s: got %v, want %v (%+v)", tc.name, r.State, tc.want, r)
		}
	}
}

func TestBackupsPage(t *testing.T) {
	e, clk, _ := newEngine(t, `
- backup_columns: [backed-up, cloud]
- name: BACKUPS
  group: backups
  checks:
    - {name: tool-a, from: laptop, fact: tool-a, warn_above: 36h, covers: [LAPTOP HOME], column: backed-up}
    - {name: tool-b, from: laptop, fact: tool-b, warn_above: 36h, covers: [LAPTOP HOME], column: backed-up}
    - {name: cloud, from: server, fact: cloud, warn_above: 30h, covers: [LAPTOP HOME, APP], column: cloud}
`, probeBy(nil, nil))
	now := clk.now()
	ago := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }
	e.Facts().Replace("laptop", map[string]any{"tool-a": ago(40 * time.Hour), "tool-b": ago(6 * time.Hour)}, nil, nil, now, time.Minute)
	e.Facts().Replace("server", map[string]any{"cloud": ago(45 * time.Hour)}, nil, nil, now, time.Minute)
	e.Cycle(context.Background())
	b := e.Board()
	if len(b.Backups) != 2 || b.Backups[0].Name != "LAPTOP HOME" || b.Backups[1].Name != "APP" {
		t.Fatalf("lines: %+v", b.Backups)
	}
	home := b.Backups[0]
	if c := home.Cells["backed-up"]; c.Value != "6h" || c.State != GO {
		t.Errorf("the fresher copy wins: %+v", c)
	}
	if c := home.Cells["cloud"]; c.Value != "1d21h" || c.State != HOLD || home.State != HOLD || home.From != "laptop" {
		t.Errorf("cloud: %+v, line %+v", c, home)
	}
	if _, ok := home.Cells["tested"]; ok {
		t.Error("no check covers tested")
	}
}

func TestNextRun(t *testing.T) {
	// A Saturday, noon in the board's zone (UTC in tests).
	now := time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC)
	for runs, want := range map[string]string{
		"13:30":         "1:30 PM",
		"05:30":         "tomorrow 5:30 AM",
		"Wed 06:30":     "Wed 6:30 AM",
		"Mon-Fri 08:00": "Mon 8:00 AM",
		"Sun 09:00":     "tomorrow 9:00 AM",
		"monthly":       "",
		"":              "",
	} {
		if got := nextRun(runs, now); got != want {
			t.Errorf("nextRun(%q) = %q, want %q", runs, got, want)
		}
	}
}

func TestServices(t *testing.T) {
	e, clk, _ := newEngine(t, `
- name: APP
  group: apps
  checks:
    - {name: page, from: server, fact: x, units: [app, worker]}
`, probeBy(nil, nil))
	e.Facts().Replace("server", map[string]any{"x": "1", "units": "3"}, nil,
		map[string][]string{"units": {"app\tup\t2026-10-16T20:00:00Z", "worker\tup\t", "stray\tup\t", "old\toff\t"}}, clk.now(), time.Minute)
	s := e.Services()
	if len(s.Machines) != 1 || s.NoRow != 1 || s.Machines[0].Units[2].Row != "" || s.Machines[0].Units[0].Row != "APP" {
		t.Errorf("services: %+v", s)
	}
	if e.Board().NoRow != 1 {
		t.Error("the board carries the count for the tab")
	}
}

// A unit a check names that a whole push left out reads "missing" under its row; a cut list
// (the count is more than its lines) and a name with a unit type suffix add nothing (code
// review 2026-12-07, finding 7).
func TestServicesMissingUnits(t *testing.T) {
	e, clk, _ := newEngine(t, `
- name: APP
  group: apps
  checks:
    - {name: page, from: server, fact: x, units: [app, worker, db, app.socket]}
`, probeBy(nil, nil))
	for _, c := range []struct {
		why   string
		count any
		note  string
		lines []string
		want  string // name:state:row, in order
	}{
		{"all listed", "3", "services and jobs", []string{"app\tup\t", "db\tup\t", "worker\tup\t"}, "app:up:APP db:up:APP worker:up:APP"},
		{"docker's units dropped", "2", "services and jobs; docker ps: exit status 1", []string{"app\tup\t", "stray\tup\t"}, "app:up:APP db:missing:APP stray:up: worker:missing:APP"},
		{"a count as a JSON number", float64(1), "services and jobs; docker ps: exit status 1", []string{"app\tup\t"}, "app:up:APP db:missing:APP worker:missing:APP"},
		{"a cut list", "50", "services and jobs; docker ps: exit status 1", []string{"app\tup\t"}, "app:up:APP"},
		{"a package unit the push never lists, nothing failed", "1", "services and jobs", []string{"app\tup\t"}, "app:up:APP"},
	} {
		e.Facts().Replace("server", map[string]any{"x": "1", "units": c.count}, map[string]string{"units": c.note}, map[string][]string{"units": c.lines}, clk.now(), time.Minute)
		s := e.Services()
		var got []string
		for _, u := range s.Machines[0].Units {
			got = append(got, u.Name+":"+u.State+":"+u.Row)
		}
		if strings.Join(got, " ") != c.want {
			t.Errorf("%s: got %q, want %q", c.why, strings.Join(got, " "), c.want)
		}
		if c.why == "docker's units dropped" && s.NoRow != 1 {
			t.Errorf("%s: no row %d, want 1 (a missing unit has its row)", c.why, s.NoRow)
		}
	}
}

// A health reply that is stale or can't deliver answers 503, and the plain checks fault
// on the status.
func TestAppAlertStatus(t *testing.T) {
	c := factCheck(t, `[{name: acct, group: g, http: "http://h/health/acct", about: the app's health}]`)
	for _, tc := range []struct {
		status int
		body   string
		want   State
	}{
		{503, `{"stale": false, "queue_stale": true, "error": "jobs waiting to go out"}`, FAULT},
		{503, `{"stale": true, "queue_stale": false}`, FAULT},
		{200, `{"stale": false, "queue_stale": false, "error": null}`, GO},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			w.Write([]byte(tc.body))
		}))
		c.Target = srv.URL
		if r := probeHTTP(context.Background(), srv.Client(), c); r.State != tc.want {
			t.Errorf("%d %s: got %v, want %v", tc.status, tc.body, r.State, tc.want)
		}
		srv.Close()
	}
}

func TestPlurals(t *testing.T) {
	const text = "{value|change waits|changes wait} to be deployed"
	for value, want := range map[string]string{
		"1":  "{value} change waits to be deployed",
		"2":  "{value} changes wait to be deployed",
		"0":  "{value} changes wait to be deployed",
		"11": "{value} changes wait to be deployed",
	} {
		if got := plurals(text, value); got != want {
			t.Errorf("plurals(%q) = %q, want %q", value, got, want)
		}
	}
}
