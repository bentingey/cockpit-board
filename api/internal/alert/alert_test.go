package alert

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"cockpit/api/internal/engine"
)

type phone struct {
	mu   sync.Mutex
	sent []Message
}

func (p *phone) send(_ context.Context, m Message) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sent = append(p.sent, m)
	return nil
}

func (p *phone) titles() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, m := range p.sent {
		out = append(out, m.Title+": "+m.Body)
	}
	return strings.Join(out, " | ")
}

func open(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+t.TempDir()+"/a.db")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

func board(state engine.State, urgent bool, affects ...string) engine.Board {
	b := engine.Board{Groups: []engine.Group{{Name: "apps", Rows: []engine.Row{{ID: "apps/APP", Name: "APP", State: state}}}}}
	if state != engine.GO {
		b.Problems = []engine.Problem{{Row: "apps/APP", Name: "APP", State: state, Urgent: urgent, Affects: affects}}
	}
	return b
}

// Saturday noon, in the tests' zone (UTC).
var noon = time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC)

// The tests run with quiet hours from 22:00 to 07:00, UTC.
func TestMain(m *testing.M) {
	QuietHours = Hours{From: 22, Until: 7, On: true}
	os.Exit(m.Run())
}

// Without quiet_hours nothing is held, and the zone is the board's.
func TestQuietHoursSetting(t *testing.T) {
	defer func(q Hours, z *time.Location) { QuietHours, engine.Zone = q, z }(QuietHours, engine.Zone)
	late := time.Date(2026, 10, 17, 23, 0, 0, 0, time.UTC)
	if !Quiet(late) {
		t.Error("23:00 UTC with 22-07 is quiet")
	}
	engine.Zone = time.FixedZone("X", 2*3600) // 01:00 there
	if !Quiet(late) || Quiet(late.Add(7*time.Hour)) {
		t.Error("quiet hours follow the board's zone")
	}
	QuietHours = Hours{From: 1, Until: 5, On: true}
	if !Quiet(late) || Quiet(late.Add(-2*time.Hour)) {
		t.Error("a window that doesn't cross midnight")
	}
	QuietHours = Hours{}
	if Quiet(late) {
		t.Error("no quiet_hours, but quiet")
	}
	if remindDue(false, late, late.Add(23*time.Hour)) || !remindDue(false, late, late.Add(24*time.Hour)) {
		t.Error("without quiet hours a reminder comes a day after the last")
	}
}

func TestAlertAfterWaitThenRecovery(t *testing.T) {
	now := noon
	ph := &phone{}
	a, err := New(open(t), ph.send, "https://cockpit.example", func() time.Time { return now }, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	a.Observe(board(engine.FAULT, false))
	a.Wait()
	now = now.Add(4 * time.Minute)
	a.Observe(board(engine.FAULT, false))
	a.Wait()
	if ph.titles() != "" {
		t.Fatalf("alerted before %s: %s", Wait, ph.titles())
	}
	now = now.Add(time.Minute)
	a.Observe(board(engine.FAULT, false))
	a.Wait()
	a.Observe(board(engine.FAULT, false))
	a.Wait()
	if got := ph.titles(); got != "Cockpit: APP: Problem since 12:00 PM." {
		t.Errorf("first alert: %q", got)
	}
	if m := ph.sent[0]; m.Ack != "https://cockpit.example/#/ack/apps%2FAPP" || m.Priority != "" || m.Click != "https://cockpit.example/" {
		t.Errorf("message: %+v", m)
	}
	var b engine.Board = board(engine.FAULT, false)
	a.Annotate(&b)
	if !b.Problems[0].Alerted || b.Problems[0].Acked || b.Alerts != "ON" {
		t.Errorf("annotate: %+v %s", b.Problems[0], b.Alerts)
	}

	// UNKNOWN isn't a recovery; GO is, once.
	now = now.Add(10 * time.Minute)
	a.Observe(board(engine.UNKNOWN, false))
	a.Wait()
	now = now.Add(5 * time.Minute)
	a.Observe(board(engine.GO, false))
	a.Wait()
	a.Observe(board(engine.GO, false))
	a.Wait()
	if got := ph.titles(); !strings.HasSuffix(got, " | Cockpit: APP: Back after 20 minutes.") || strings.Count(got, "|") != 1 {
		t.Errorf("recovery: %q", got)
	}
}

func TestBlipNeverAlerts(t *testing.T) {
	now := noon
	ph := &phone{}
	a, _ := New(open(t), ph.send, "", func() time.Time { return now }, t.Logf)
	a.Observe(board(engine.FAULT, false))
	a.Wait()
	now = now.Add(2 * time.Minute)
	a.Observe(board(engine.GO, false))
	a.Wait()
	now = now.Add(10 * time.Minute)
	a.Observe(board(engine.GO, false))
	a.Wait()
	if ph.titles() != "" {
		t.Errorf("a two-minute blip alerted: %s", ph.titles())
	}
}

func TestQuietHoursAndUrgent(t *testing.T) {
	// 23:00.
	now := time.Date(2026, 10, 17, 23, 0, 0, 0, time.UTC)
	ph := &phone{}
	a, _ := New(open(t), ph.send, "", func() time.Time { return now }, t.Logf)
	a.Observe(board(engine.FAULT, false))
	a.Wait()
	now = now.Add(30 * time.Minute)
	a.Observe(board(engine.FAULT, false))
	a.Wait()
	if ph.titles() != "" {
		t.Fatalf("alerted in quiet hours: %s", ph.titles())
	}
	// Held until 07:00.
	now = time.Date(2026, 10, 18, 7, 0, 0, 0, time.UTC)
	a.Observe(board(engine.FAULT, false))
	a.Wait()
	if got := ph.titles(); got != "Cockpit: APP: Problem since Sat 11:00 PM." {
		t.Errorf("morning: %q", got)
	}

	now = time.Date(2026, 10, 18, 23, 0, 0, 0, time.UTC)
	ph2 := &phone{}
	b, _ := New(open(t), ph2.send, "", func() time.Time { return now }, t.Logf)
	b.Observe(board(engine.FAULT, true, "GAME", "LOBBY"))
	b.Wait()
	now = now.Add(5 * time.Minute)
	b.Observe(board(engine.FAULT, true, "GAME", "LOBBY"))
	b.Wait()
	if got := ph2.titles(); got != "Cockpit: APP: Problem since 11:00 PM. Also affected: GAME, LOBBY." || ph2.sent[0].Priority != "high" {
		t.Errorf("urgent in quiet hours: %q %+v", got, ph2.sent)
	}
}

func TestRemindUnlessAcked(t *testing.T) {
	now := noon
	ph := &phone{}
	db := open(t)
	a, _ := New(db, ph.send, "", func() time.Time { return now }, t.Logf)
	a.Observe(board(engine.FAULT, true))
	a.Wait()
	now = now.Add(Wait)
	a.Observe(board(engine.FAULT, true))
	a.Wait()
	now = now.Add(Remind)
	a.Observe(board(engine.FAULT, true))
	a.Wait()
	if n := strings.Count(ph.titles(), "Cockpit"); n != 2 || !strings.Contains(ph.titles(), "Still a problem") {
		t.Fatalf("reminder: %s", ph.titles())
	}
	if err := a.Ack("apps/APP"); err != nil {
		t.Fatal(err)
	}
	if err := a.Ack("apps/NOPE"); err != ErrNoIncident {
		t.Errorf("ack without incident: %v", err)
	}
	// A restart keeps the incident and the ack.
	a2, _ := New(db, ph.send, "", func() time.Time { return now }, t.Logf)
	now = now.Add(Remind)
	a2.Observe(board(engine.FAULT, true))
	a2.Wait()
	if n := strings.Count(ph.titles(), "Cockpit"); n != 2 {
		t.Errorf("reminded after the ack: %s", ph.titles())
	}
	a2.Observe(board(engine.GO, false))
	a2.Wait()
	if !strings.HasSuffix(ph.titles(), "Back after 8 hours.") {
		t.Errorf("recovery after restart: %s", ph.titles())
	}
}

func TestOffSendsNothing(t *testing.T) {
	now := noon
	a, _ := New(open(t), nil, "", func() time.Time { return now }, t.Logf)
	a.Observe(board(engine.FAULT, false))
	a.Wait()
	now = now.Add(Wait)
	a.Observe(board(engine.FAULT, false))
	a.Wait()
	b := board(engine.FAULT, false)
	a.Annotate(&b)
	if a.On() || b.Alerts != "OFF" {
		t.Errorf("off: %v %s", a.On(), b.Alerts)
	}
}

// A failed send isn't an alert: it's tried again next cycle, and the board doesn't say
// Alerted. A recovery that fails keeps the incident until it gets through.
func TestFailedSendRetries(t *testing.T) {
	now := noon
	var mu sync.Mutex
	fail := true
	var sent []string
	send := func(_ context.Context, m Message) error {
		mu.Lock()
		defer mu.Unlock()
		if fail {
			return errors.New("ntfy down")
		}
		sent = append(sent, m.Body)
		return nil
	}
	a, _ := New(open(t), send, "", func() time.Time { return now }, t.Logf)
	a.Observe(board(engine.FAULT, false))
	now = now.Add(Wait)
	a.Observe(board(engine.FAULT, false))
	a.Wait()
	b := board(engine.FAULT, false)
	a.Annotate(&b)
	if b.Problems[0].Alerted {
		t.Error("a failed send counted as an alert")
	}
	mu.Lock()
	fail = false
	mu.Unlock()
	now = now.Add(30 * time.Second)
	a.Observe(board(engine.FAULT, false))
	a.Wait()
	mu.Lock()
	fail = true
	mu.Unlock()
	a.Observe(board(engine.GO, false))
	a.Wait()
	mu.Lock()
	fail = false
	mu.Unlock()
	a.Observe(board(engine.GO, false))
	a.Wait()
	a.Observe(board(engine.GO, false))
	a.Wait()
	if got := strings.Join(sent, " | "); got != "Problem since 12:00 PM. | Back after 6 minutes." {
		t.Errorf("sent: %q", got)
	}
}

func TestDismiss(t *testing.T) {
	now := noon
	ph := &phone{}
	db := open(t)
	a, err := New(db, ph.send, "https://cockpit.example", func() time.Time { return now }, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	a.Observe(board(engine.FAULT, false))
	a.Wait()
	if err := a.Dismiss(board(engine.FAULT, false).Problems[0]); err != nil {
		t.Fatal(err)
	}
	// Dismissed before it alerted: nothing goes out, and the board shows it gone.
	now = now.Add(10 * time.Minute)
	a.Observe(board(engine.FAULT, false))
	a.Wait()
	if ph.titles() != "" {
		t.Errorf("a dismissed panel alerted: %s", ph.titles())
	}
	b := board(engine.FAULT, false)
	a.Annotate(&b)
	if len(b.Problems) != 0 || len(b.Dismissed) != 1 || !b.Groups[0].Rows[0].Dismissed ||
		b.State != engine.GO || b.Groups[0].State != engine.GO {
		t.Errorf("dismissed board: %+v", b)
	}

	// It survives a restart.
	a, err = New(db, ph.send, "https://cockpit.example", func() time.Time { return now }, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	b = board(engine.FAULT, false)
	a.Annotate(&b)
	if len(b.Problems) != 0 {
		t.Error("the dismissal didn't survive a restart")
	}

	// A changed problem comes back, and alerts once more.
	changed := board(engine.FAULT, false)
	changed.Problems[0].Head = "APP has stopped (another reason)."
	a.Observe(changed)
	a.Wait()
	a.Annotate(&changed)
	if len(changed.Problems) != 1 || changed.Groups[0].Rows[0].Dismissed {
		t.Errorf("a changed problem stayed dismissed: %+v", changed)
	}

	// Numbers don't count as a change.
	if err := a.Dismiss(changed.Problems[0]); err != nil {
		t.Fatal(err)
	}
	disk := board(engine.FAULT, false)
	disk.Problems[0].Head = "APP has stopped (another reason)."
	a.Observe(disk)
	a.Wait()
	disk.Problems[0].Head = "APP has stopped (another reason)."
	if err := a.Dismiss(disk.Problems[0]); err != nil {
		t.Fatal(err)
	}
	disk.Problems[0].Head = "APP is at 91%."
	if err := a.Dismiss(disk.Problems[0]); err != nil {
		t.Fatal(err)
	}
	disk.Problems[0].Head = "APP is at 92%."
	a.Observe(disk)
	a.Wait()
	a.Annotate(&disk)
	if len(disk.Problems) != 0 {
		t.Error("a number changing brought the panel back")
	}

	// Recovery ends the dismissal.
	a.Observe(board(engine.GO, false))
	a.Wait()
	b = board(engine.FAULT, false)
	b.Problems[0].Head = "APP is at 92%."
	a.Annotate(&b)
	if len(b.Problems) != 1 {
		t.Error("the dismissal outlived the recovery")
	}
	if err := a.Restore("apps/APP"); !errors.Is(err, ErrNotDismissed) {
		t.Errorf("restore with nothing dismissed: %v", err)
	}
}

// many is a board with the named rows at FAULT and every other row of all at GO.
func many(all []string, urgent bool, down ...string) engine.Board {
	b := engine.Board{Groups: []engine.Group{{Name: "apps"}}}
	for _, name := range all {
		r := engine.Row{ID: "apps/" + name, Name: name, State: engine.GO}
		if slices.Contains(down, name) {
			r.State = engine.FAULT
			b.Problems = append(b.Problems, engine.Problem{Row: r.ID, Name: name, State: engine.FAULT, Urgent: urgent})
		}
		b.Groups[0].Rows = append(b.Groups[0].Rows, r)
	}
	return b
}

// run observes a board and waits for what it sent.
func run(a *Alerter, b engine.Board) {
	a.Observe(b)
	a.Wait()
}

// A row that isn't urgent repeats once a day at 07:00, not every four hours.
func TestDailyReminder(t *testing.T) {
	now := noon
	ph := &phone{}
	a, _ := New(open(t), ph.send, "", func() time.Time { return now }, t.Logf)
	run(a, board(engine.FAULT, false))
	now = now.Add(Wait)
	run(a, board(engine.FAULT, false))
	// 21:59 the same day, then 06:59 the next.
	for _, at := range []time.Time{noon.Add(Remind + time.Hour), noon.Add(10*time.Hour - time.Minute), noon.Add(19*time.Hour - time.Minute)} {
		now = at
		run(a, board(engine.FAULT, false))
	}
	if len(ph.sent) != 1 {
		t.Fatalf("reminded before 07:00: %s", ph.titles())
	}
	for _, at := range []time.Time{noon.Add(19 * time.Hour), noon.Add(30 * time.Hour), noon.Add(43*time.Hour - time.Minute)} {
		now = at
		run(a, board(engine.FAULT, false))
	}
	if len(ph.sent) != 2 || !strings.Contains(ph.sent[1].Body, "Still a problem") {
		t.Fatalf("one reminder at 07:00: %s", ph.titles())
	}
	now = noon.Add(43 * time.Hour)
	run(a, board(engine.FAULT, false))
	if len(ph.sent) != 3 {
		t.Errorf("the next morning: %s", ph.titles())
	}
}

// Three or more rows failing together are one summary and one recovery.
func TestSummaryAndOneRecovery(t *testing.T) {
	now := noon
	ph := &phone{}
	db := open(t)
	clk := func() time.Time { return now }
	a, _ := New(db, ph.send, "https://cockpit.example", clk, t.Logf)
	all := []string{"A", "B", "C", "D"}
	run(a, many(all, false, "A", "B"))
	now = now.Add(time.Minute)
	run(a, many(all, false, "A", "B", "C"))
	now = noon.Add(Wait)
	run(a, many(all, false, "A", "B", "C"))
	if got := ph.titles(); got != "Cockpit: 3 problems: Problem since 12:00 PM: A, B, C." {
		t.Fatalf("summary: %q", got)
	}
	if m := ph.sent[0]; m.Click != "https://cockpit.example/" || m.Ack != "" || m.Tags != "rotating_light" || m.Priority != "" {
		t.Errorf("summary message: %+v", m)
	}
	// Two come back: nothing yet, even across a restart.
	now = now.Add(time.Minute)
	run(a, many(all, false, "C"))
	a, _ = New(db, ph.send, "https://cockpit.example", clk, t.Logf)
	run(a, many(all, false, "C"))
	if len(ph.sent) != 1 {
		t.Fatalf("a partial recovery pushed: %s", ph.titles())
	}
	now = now.Add(time.Minute)
	run(a, many(all, false))
	run(a, many(all, false))
	if len(ph.sent) != 2 {
		t.Fatalf("one recovery: %s", ph.titles())
	}
	if m := ph.sent[1]; m.Title != "Cockpit: 3 rows back" || m.Body != "Back after 7 minutes: A, B, C." ||
		m.Priority != "low" || m.Tags != "white_check_mark" || m.Click != "https://cockpit.example/" {
		t.Errorf("recovery message: %+v", m)
	}
}

// A summary's row that came back and breaks again later alerts again, and a dismissed
// row doesn't hold the recovery back.
func TestSummaryRefailAndDismiss(t *testing.T) {
	now := noon
	ph := &phone{}
	a, _ := New(open(t), ph.send, "", func() time.Time { return now }, t.Logf)
	all := []string{"A", "B", "C"}
	run(a, many(all, true, all...))
	now = now.Add(Wait)
	run(a, many(all, true, all...))
	// Urgent reminders stay one message.
	now = now.Add(Remind)
	run(a, many(all, true, all...))
	if len(ph.sent) != 2 || ph.sent[1].Title != "Cockpit: 3 problems" || ph.sent[1].Priority != "high" {
		t.Fatalf("summary reminder: %s", ph.titles())
	}
	run(a, many(all, true, "B", "C"))
	now = now.Add(Rejoin)
	run(a, many(all, true, all...))
	now = now.Add(Wait)
	run(a, many(all, true, all...))
	if len(ph.sent) != 3 || ph.sent[2].Title != "Cockpit: A" {
		t.Fatalf("a row that broke again: %s", ph.titles())
	}
	if err := a.Dismiss(many(all, true, "C").Problems[0]); err != nil {
		t.Fatal(err)
	}
	run(a, many(all, true, "A", "C"))
	if len(ph.sent) != 4 || ph.sent[3].Title != "Cockpit: B" || !strings.HasPrefix(ph.sent[3].Body, "Back after") {
		t.Errorf("the last row of a summary: %s", ph.titles())
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The token signs the post; a refused one doesn't silence the alert.
func TestNtfyToken(t *testing.T) {
	var auth []string
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		auth = append(auth, r.Header.Get("Authorization"))
		code := 200
		if r.Header.Get("Authorization") == "Bearer old" {
			code = 401
		}
		return &http.Response{StatusCode: code, Body: http.NoBody}, nil
	})}
	for _, token := range []string{"good", "old", ""} {
		if err := Ntfy("topic", token, client)(context.Background(), Message{Title: "t"}); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(auth, ","); got != "Bearer good,Bearer old,," {
		t.Errorf("authorization headers: %q", got)
	}
}

// A refused token is logged once and shows in the footer word; a token that works again clears it.
func TestRefusedTokenShows(t *testing.T) {
	t.Cleanup(func() { tokenRefused.Store(false) })
	token, fail := "old", 0
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		code := 200
		if r.Header.Get("Authorization") == "Bearer old" {
			code = 401
		}
		if fail != 0 {
			code = fail
		}
		return &http.Response{StatusCode: code, Body: http.NoBody}, nil
	})}
	var logs []string
	logf := func(f string, v ...any) { logs = append(logs, fmt.Sprintf(f, v...)) }
	now := noon
	a, err := New(open(t), func(ctx context.Context, m Message) error {
		return Ntfy("topic", token, client)(ctx, m)
	}, "", func() time.Time { return now }, logf)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // the first alert
		a.Observe(board(engine.FAULT, true))
		a.Wait()
		now = now.Add(Wait)
	}
	now = now.Add(2 * Remind)
	a.Observe(board(engine.FAULT, true))
	a.Wait()
	var b engine.Board = board(engine.FAULT, true)
	a.Annotate(&b)
	if b.Alerts != "ON, no token" {
		t.Errorf("footer word %q", b.Alerts)
	}
	n := 0
	for _, l := range logs {
		if strings.Contains(l, "refused the access token") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("refused-token line logged %d times, want once: %q", n, logs)
	}
	fail = 503 // a server error is no answer about the token
	now = now.Add(2 * Remind)
	a.Observe(board(engine.FAULT, true))
	a.Wait()
	a.Annotate(&b)
	if b.Alerts != "ON, no token" {
		t.Errorf("footer word %q after a 503", b.Alerts)
	}
	fail = 0
	token = "good"
	now = now.Add(2 * Remind)
	a.Observe(board(engine.FAULT, true))
	a.Wait()
	a.Annotate(&b)
	if b.Alerts != "ON" {
		t.Errorf("footer word %q after the token worked", b.Alerts)
	}
}

// Maintenance sends nothing, ends the wait of an incident that hadn't alerted, and keeps
// one that had open until its row is really back.
func TestMaintenance(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	ph := &phone{}
	a, err := New(open(t), ph.send, "https://cockpit", func() time.Time { return now }, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	faulty := board(engine.FAULT, false)
	id := faulty.Problems[0].Row
	held := faulty
	covered := faulty.Problems[0]
	covered.Rows = []string{id}
	held.Maintenance, held.Problems = []engine.Problem{covered}, nil
	step := func(d time.Duration, b engine.Board, sent int) {
		t.Helper()
		now = now.Add(d)
		a.Observe(b)
		a.Wait()
		if n := len(ph.sent); n != sent {
			t.Fatalf("%s: %d messages, want %d: %s", now.Format("15:04"), n, sent, ph.titles())
		}
	}
	step(0, faulty, 0)
	step(time.Minute, held, 0)
	if a.incidents[id] != nil {
		t.Fatal("an unsent incident survived maintenance")
	}
	step(time.Hour, held, 0)
	// The window closes: the wait starts over.
	step(time.Minute, faulty, 0)
	step(Wait-time.Second, faulty, 0)
	step(time.Second, faulty, 1)
	// A sent incident stays open and unreminded, then recovers.
	step(2*Remind, held, 1)
	if a.incidents[id] == nil {
		t.Fatal("a sent incident was ended by maintenance")
	}
	step(time.Minute, board(engine.GO, false), 2)
}

// A dismissal silences only the panel it was made on. A row half under maintenance keeps
// it, and still pages for a different, uncovered FAULT.
func TestDismissalDoesNotSilenceAnotherPanel(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	ph := &phone{}
	a, err := New(open(t), ph.send, "https://cockpit", func() time.Time { return now }, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	held := board(engine.HOLD, false)
	covered := held.Problems[0]
	covered.Rows = []string{covered.Row}
	held.Maintenance = []engine.Problem{covered}
	if err := a.Dismiss(held.Problems[0]); err != nil {
		t.Fatal(err)
	}
	faulty := board(engine.FAULT, false)
	faulty.Maintenance = held.Maintenance
	for range 2 {
		a.Observe(faulty)
		a.Wait()
		now = now.Add(Wait)
	}
	if len(ph.sent) != 1 {
		t.Errorf("%d messages, want 1: %s", len(ph.sent), ph.titles())
	}
}

// An alerted fault that eases to HOLD says nothing and stays open; the message comes once the row is GO.
func TestHoldIsNotARecovery(t *testing.T) {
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
	step(0, board(engine.FAULT, false))
	step(Wait, board(engine.FAULT, false))
	step(time.Minute, board(engine.HOLD, false))
	step(10*time.Minute, board(engine.HOLD, false))
	if got := ph.titles(); got != "Cockpit: APP: Problem since 12:00 PM." {
		t.Fatalf("HOLD spoke: %q", got)
	}
	if a.incidents["apps/APP"] == nil {
		t.Fatal("the incident closed on HOLD")
	}
	step(time.Minute, board(engine.GO, false))
	if got := ph.titles(); !strings.HasSuffix(got, " | Cockpit: APP: Back after 17 minutes.") || strings.Count(got, "|") != 1 {
		t.Errorf("recovery: %q", got)
	}
}

// A fault that eases to HOLD before it alerted ends quietly: the 5 minutes start over.
func TestHoldBeforeAlertStartsOver(t *testing.T) {
	now := noon
	ph := &phone{}
	a, err := New(open(t), ph.send, "", func() time.Time { return now }, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []engine.Board{board(engine.FAULT, false), board(engine.HOLD, false), board(engine.FAULT, false)} {
		a.Observe(b)
		a.Wait()
		now = now.Add(3 * time.Minute)
	}
	if got := ph.titles(); got != "" {
		t.Errorf("alerted on 6 minutes of FAULT with a HOLD between: %q", got)
	}
}

// A row removed from checks.yaml ends its incident without a message, and the log says so.
func TestRemovedRowSendsNothing(t *testing.T) {
	now := noon
	ph := &phone{}
	var logs []string
	logf := func(f string, v ...any) { logs = append(logs, fmt.Sprintf(f, v...)) }
	a, err := New(open(t), ph.send, "", func() time.Time { return now }, logf)
	if err != nil {
		t.Fatal(err)
	}
	a.Observe(board(engine.FAULT, false))
	now = now.Add(Wait)
	a.Observe(board(engine.FAULT, false))
	a.Wait()
	now = now.Add(time.Minute)
	gone := engine.Board{Groups: []engine.Group{{Name: "apps", Rows: []engine.Row{{ID: "apps/OTHER", Name: "OTHER", State: engine.GO}}}}}
	a.Observe(gone)
	a.Wait()
	a.Observe(gone)
	a.Wait()
	if got := ph.titles(); got != "Cockpit: APP: Problem since 12:00 PM." {
		t.Errorf("messages: %q", got)
	}
	if a.incidents["apps/APP"] != nil {
		t.Error("the incident is still open")
	}
	if !strings.Contains(strings.Join(logs, "\n"), "apps/APP is no longer on the board") {
		t.Errorf("no log line: %q", logs)
	}
}

// The cockpit's own panels (config, heartbeat) stand on no row of the board: when one clears it is Back, not removed.
func TestOwnPanelRecovers(t *testing.T) {
	for _, row := range []string{engine.ConfigRow, engine.SwitchRow} {
		now := noon
		ph := &phone{}
		a, err := New(open(t), ph.send, "", func() time.Time { return now }, t.Logf)
		if err != nil {
			t.Fatal(err)
		}
		panel := engine.Board{Problems: []engine.Problem{{Row: row, Name: "OWN", State: engine.FAULT}}}
		a.Observe(panel)
		now = now.Add(Wait)
		a.Observe(panel)
		a.Wait()
		now = now.Add(time.Minute)
		a.Observe(engine.Board{})
		a.Wait()
		if got := ph.titles(); got != "Cockpit: OWN: Problem since 12:00 PM. | Cockpit: OWN: Back after 6 minutes." {
			t.Errorf("%s: %q", row, got)
		}
	}
}
