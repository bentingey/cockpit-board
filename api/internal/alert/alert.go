// Package alert pushes the board's problems to the owner's phone through ntfy.
//
// One alert per incident (a problem panel: a row, or a machine with the rows that went
// down with it), sent once the row has stayed FAULT for Wait. Quiet hours (Hours, from
// checks.yaml's quiet_hours: setting; none by default) hold an alert until they end unless one of
// the failing checks is urgent: monitoring loss and backup loss. An alert the owner hasn't
// acknowledged is repeated once a day (at the end of quiet hours when there are some), or every
// Remind when it is urgent; one the owner has acknowledged stays quiet until the row
// recovers. A recovery sends one low-priority message, and only for an incident that
// alerted. Rows that fail together (Together or more) share one summary and one
// recovery. HOLD and UNKNOWN never alert. The text stays low-detail, since ntfy.sh is
// public infrastructure: row names and a time.
//
// The owner can also dismiss a panel (any state, alerted or not). That acknowledges its
// incident, sends nothing more for it, and takes it off the served board until the
// problem changes (its Print) or the row recovers; then the dismissal ends.
// See docs/design.md, "Phone alerts" and "Dismissing a panel".
package alert

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"cockpit/api/internal/engine"
)

const (
	Wait = 5 * time.Minute
	// Remind is how often an urgent alert repeats; others repeat once a day.
	Remind = 4 * time.Hour
	// Together is how many alerts due at once become one summary.
	Together = 3
	// Rejoin: a row of a summary that was fine this long and fails again is a new
	// incident, so it isn't silent while the rest of its summary is still down.
	Rejoin = 15 * time.Minute
)

// Hours are quiet hours: from From to Until o'clock in the board's zone (engine.Zone). The zero
// value is none.
type Hours struct {
	From, Until int
	On          bool
}

// QuietHours is checks.yaml's quiet_hours: setting, set once at start. None by default.
var QuietHours Hours

const schema = `
CREATE TABLE IF NOT EXISTS incidents (
	row_id  TEXT    PRIMARY KEY,
	name    TEXT    NOT NULL,
	since   INTEGER NOT NULL,
	pushed  INTEGER NOT NULL DEFAULT 0,
	acked   INTEGER NOT NULL DEFAULT 0,
	batch   INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS dismissed (
	row_id  TEXT    PRIMARY KEY,
	print   TEXT    NOT NULL,
	at      INTEGER NOT NULL
);
`

// Message is one ntfy notification.
type Message struct {
	Title    string
	Body     string
	Priority string // "high" for urgent, "low" for a recovery, else ntfy's default
	Tags     string // ntfy tags: the emoji on the notification
	Click    string // opens the board
	Ack      string // a link to the panel and its DISMISS, shown as a button; "" for none
}

// Sender delivers a message.
type Sender func(ctx context.Context, m Message) error

type incident struct {
	name   string
	since  time.Time
	pushed time.Time // when the last alert or reminder was delivered; zero before the first
	acked  time.Time

	batch     int64     // the summary that alerted it, 0 for an alert of its own
	sending   bool      // a message for it is on its way; don't queue another
	recovered bool      // the row is fine again; the incident ends once the recovery is delivered
	back      time.Time // when it was first seen fine since it last failed
}

// job is one message on its way, for the incidents of one or more rows.
type job struct {
	rows     []string
	msg      Message
	recovery bool
	batch    int64 // set by a first alert that is a summary
}

const (
	alarmTag, recoveredTag = "rotating_light", "white_check_mark"
)

// Alerter is safe for concurrent use.
type Alerter struct {
	db   *sql.DB
	send Sender
	base string // the board's URL, for links
	now  func() time.Time
	logf func(string, ...any)

	mu        sync.Mutex
	incidents map[string]*incident
	dismissed map[string]string // row -> the Print of the problem the owner dismissed
	sends     sync.WaitGroup
	// warnedToken: the refused-token line is logged once per start.
	warnedToken bool
}

// New loads the incidents a restart left open, so they neither alert again nor lose
// their recovery message. send may be nil: then nothing is pushed (alerts OFF).
func New(db *sql.DB, send Sender, base string, now func() time.Time, logf func(string, ...any)) (*Alerter, error) {
	if _, err := db.Exec(schema); err != nil {
		return nil, fmt.Errorf("alert: %w", err)
	}
	a := &Alerter{db: db, send: send, base: strings.TrimRight(base, "/"), now: now, logf: logf,
		incidents: map[string]*incident{}, dismissed: map[string]string{}}
	drows, err := db.Query(`SELECT row_id, print FROM dismissed`)
	if err != nil {
		return nil, err
	}
	for drows.Next() {
		var id, print string
		if err := drows.Scan(&id, &print); err != nil {
			drows.Close()
			return nil, err
		}
		a.dismissed[id] = print
	}
	drows.Close()
	if err := drows.Err(); err != nil {
		return nil, err
	}
	rows, err := db.Query(`SELECT row_id, name, since, pushed, acked, batch FROM incidents`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		var since, pushed, acked, batch int64
		if err := rows.Scan(&id, &name, &since, &pushed, &acked, &batch); err != nil {
			return nil, err
		}
		a.incidents[id] = &incident{name: name, since: time.Unix(since, 0), pushed: unix(pushed), acked: unix(acked), batch: batch}
	}
	return a, rows.Err()
}

func unix(s int64) time.Time {
	if s == 0 {
		return time.Time{}
	}
	return time.Unix(s, 0)
}

func stamp(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

// On reports whether alerts can be sent.
func (a *Alerter) On() bool { return a.send != nil }

// Quiet reports whether t falls in quiet hours.
func Quiet(t time.Time) bool {
	q := QuietHours
	if !q.On {
		return false
	}
	h := t.In(engine.Zone).Hour()
	if q.From <= q.Until {
		return h >= q.From && h < q.Until
	}
	return h >= q.From || h < q.Until
}

// Observe looks at one cycle's board: opens incidents for FAULT problems, alerts once
// they have lasted Wait, reminds, and closes the ones that recovered. Messages go out
// on their own goroutines, so a slow ntfy never holds up a cycle, the board or an ack.
// An incident counts as alerted, and a recovery as done, only once ntfy took the
// message; a failed send is tried again next cycle.
func (a *Alerter) Observe(b engine.Board) {
	now := a.now()
	state := map[string]engine.State{}
	off := map[string]bool{} // off or asleep: no outage, and no recovery either
	for _, g := range b.Groups {
		for _, r := range g.Rows {
			state[r.ID] = r.State
			if r.Off {
				state[r.ID] = engine.GO // off or asleep is no outage
				off[r.ID] = true
			}
		}
	}

	// The config and heartbeat panels have no row in the groups; each is back when its panel is gone.
	for _, id := range []string{engine.ConfigRow, engine.SwitchRow} {
		if _, ok := state[id]; !ok {
			state[id] = engine.GO
		}
	}

	// Rows with a check under maintenance. Their problem is covered, not over.
	covered := map[string]bool{}
	for _, p := range b.Maintenance {
		for _, id := range p.Rows {
			covered[id] = true
		}
	}

	a.mu.Lock()
	// A dismissal lasts while its problem is the same; a changed or finished one ends it.
	current := map[string]string{}
	for _, p := range b.Problems {
		current[p.Row] = p.Print()
	}
	for id, print := range a.dismissed {
		if current[id] != print && !covered[id] {
			a.undismiss(id)
		}
	}
	open := map[string]bool{}
	for _, p := range b.Problems {
		open[p.Row] = p.State == engine.FAULT
	}
	// Maintenance ends the wait of an incident that hasn't alerted, so the 5 minutes
	// start over when the window closes. One that did alert stays open, unreminded, until
	// its row is really back.
	for id := range covered {
		if open[id] {
			continue
		}
		state[id] = engine.FAULT
		if in := a.incidents[id]; in != nil && in.pushed.IsZero() && !in.sending {
			a.end(id)
		}
	}
	// First alerts that are due, those close enough to share a summary, and reminders.
	var due, near, again []engine.Problem
	for _, p := range b.Problems {
		if p.State != engine.FAULT {
			continue
		}
		in := a.incidents[p.Row]
		switch {
		case in == nil:
			in = &incident{name: p.Name, since: now}
			a.incidents[p.Row] = in
			a.save(p.Row, in)
		case !in.back.IsZero() && in.batch != 0 && now.Sub(in.back) >= Rejoin:
			*in = incident{name: p.Name, since: now}
			a.save(p.Row, in)
		}
		in.recovered, in.back = false, time.Time{}
		// A dismissal kept through maintenance silences only the panel it was made on.
		if print, ok := a.dismissed[p.Row]; ok && print == p.Print() || in.sending || a.send == nil || Quiet(now) && !p.Urgent {
			continue
		}
		switch {
		case in.pushed.IsZero():
			if age := now.Sub(in.since); age >= Wait {
				due = append(due, p)
				near = append(near, p)
			} else if age >= Wait/2 {
				near = append(near, p)
			}
		case in.acked.IsZero() && remindDue(p.Urgent, in.pushed, now):
			again = append(again, p)
		}
	}
	var out []job
	if len(due) > 0 && len(near) >= Together {
		j := a.summary(near, "Problem since", now)
		j.batch = now.Unix()
		out = append(out, j)
	} else {
		for _, p := range due {
			out = append(out, job{rows: []string{p.Row},
				msg: a.message(p, "Problem since "+clock(a.incidents[p.Row].since, now)+".")})
		}
	}
	if len(again) >= Together {
		out = append(out, a.summary(again, "Still a problem, since", now))
	} else {
		for _, p := range again {
			out = append(out, job{rows: []string{p.Row},
				msg: a.message(p, "Still a problem, since "+clock(a.incidents[p.Row].since, now)+".")})
		}
	}
	for _, j := range out {
		for _, id := range j.rows {
			a.incidents[id].sending = true
		}
	}
	out = append(out, a.recoveries(open, off, state, now)...)
	a.mu.Unlock()
	for _, j := range out {
		a.sends.Add(1)
		go a.deliver(j)
	}
}

// remindDue: an urgent alert repeats every Remind, any other once a day: at the end of quiet
// hours when there are some, else a day after the last.
func remindDue(urgent bool, last, now time.Time) bool {
	if urgent {
		return now.Sub(last) >= Remind
	}
	if !QuietHours.On {
		return now.Sub(last) >= 24*time.Hour
	}
	local := now.In(engine.Zone)
	morning := time.Date(local.Year(), local.Month(), local.Day(), QuietHours.Until, 0, 0, 0, engine.Zone)
	if local.Before(morning) {
		morning = morning.AddDate(0, 0, -1)
	}
	return last.Before(morning)
}

// recoveries ends the incidents that never alerted, and those whose row left the board
// (logged, no message), and returns the messages for the others that are GO again: one per
// row, or one per summary once all its rows are. HOLD, UNKNOWN and off or asleep are not a recovery.
// Callers hold a.mu.
func (a *Alerter) recoveries(open, off map[string]bool, state map[string]engine.State, now time.Time) []job {
	groups := map[int64][]string{} // summary -> its rows; an alert of its own is alone under its row
	var alone []string
	for _, id := range slices.Sorted(maps.Keys(a.incidents)) {
		in := a.incidents[id]
		s, known := state[id]
		switch {
		case !open[id] && known && s == engine.HOLD && in.pushed.IsZero():
			// Eased to HOLD before it ever alerted: the wait starts over, as for a blip.
			a.end(id)
			continue
		case open[id] || known && s != engine.GO:
			// FAULT, HOLD or UNKNOWN, also under a machine's panel: not recovered, and not announced
			// until the row is GO (an alerted fault that eases to HOLD stays quiet and open).
			in.recovered = false
		case off[id]:
			// Its machine is off or asleep: that's not Back. One that never alerted ends quietly;
			// an alerted one stays open, silent, until its row is GO again.
			if in.pushed.IsZero() {
				a.end(id)
				continue
			}
			in.recovered = false
		case !known:
			// The row is gone from the board (renamed or deleted in checks.yaml): nothing to recover.
			a.logf("alert: %s is no longer on the board; its incident ended without a message", id)
			a.end(id)
			continue
		default:
			if in.pushed.IsZero() || a.send == nil {
				a.end(id)
				continue
			}
			in.recovered = true
			if in.back.IsZero() {
				in.back = now
			}
		}
		if in.batch != 0 {
			groups[in.batch] = append(groups[in.batch], id)
		} else {
			alone = append(alone, id)
		}
	}
	var sets [][]string
	for _, id := range alone {
		sets = append(sets, []string{id})
	}
	for _, b := range slices.Sorted(maps.Keys(groups)) {
		sets = append(sets, groups[b])
	}
	var out []job
	for _, ids := range sets {
		if a.send == nil || slices.ContainsFunc(ids, func(id string) bool {
			return !a.incidents[id].recovered || a.incidents[id].sending
		}) {
			continue
		}
		first := a.incidents[ids[0]]
		since, names := first.since, []string{}
		for _, id := range ids {
			in := a.incidents[id]
			in.sending = true
			names = append(names, in.name)
			if in.since.Before(since) {
				since = in.since
			}
		}
		m := Message{
			Title:    "Cockpit: " + first.name,
			Body:     "Back after " + span(now.Sub(since)) + ".",
			Priority: "low",
			Tags:     recoveredTag,
			Click:    a.base + "/",
		}
		if len(ids) > 1 {
			m.Title = fmt.Sprintf("Cockpit: %d rows back", len(ids))
			m.Body = "Back after " + span(now.Sub(since)) + ": " + strings.Join(names, ", ") + "."
		}
		out = append(out, job{rows: ids, recovery: true, msg: m})
	}
	return out
}

// summary is one message for several problems. It has no Dismiss button: that is per
// panel, on the board.
func (a *Alerter) summary(ps []engine.Problem, lead string, now time.Time) job {
	j := job{msg: Message{
		Title: fmt.Sprintf("Cockpit: %d problems", len(ps)),
		Tags:  alarmTag,
		Click: a.base + "/",
	}}
	since := a.incidents[ps[0].Row].since
	var names []string
	for _, p := range ps {
		j.rows = append(j.rows, p.Row)
		names = append(names, p.Name)
		if t := a.incidents[p.Row].since; t.Before(since) {
			since = t
		}
		if p.Urgent {
			j.msg.Priority = "high"
		}
	}
	j.msg.Body = lead + " " + clock(since, now) + ": " + strings.Join(names, ", ") + "."
	return j
}

// end closes an incident. Callers hold a.mu.
func (a *Alerter) end(id string) {
	delete(a.incidents, id)
	if _, err := a.db.Exec(`DELETE FROM incidents WHERE row_id = ?`, id); err != nil {
		a.logf("alert: %v", err)
	}
}

// Wait blocks until every message on its way has been delivered or has failed.
func (a *Alerter) Wait() { a.sends.Wait() }

func (a *Alerter) message(p engine.Problem, body string) Message {
	if len(p.Affects) > 0 {
		body += " Also affected: " + strings.Join(p.Affects, ", ") + "."
	}
	m := Message{
		Title: "Cockpit: " + p.Name,
		Body:  body,
		Tags:  alarmTag,
		Click: a.base + "/",
		Ack:   a.base + "/#/ack/" + url.PathEscape(p.Row),
	}
	if p.Urgent {
		m.Priority = "high"
	}
	return m
}

// deliver sends one message, then records it: an alert's time, or a recovery's end of
// the incident. A failure leaves the incident as it was, to be tried next cycle.
func (a *Alerter) deliver(j job) {
	defer a.sends.Done()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	err := a.send(ctx, j.msg)
	cancel()

	a.mu.Lock()
	defer a.mu.Unlock()
	if tokenRefused.Load() && !a.warnedToken {
		a.warnedToken = true
		a.logf("alert: ntfy refused the access token; posting without it (the anonymous daily limit applies)")
	}
	for _, id := range j.rows {
		if in := a.incidents[id]; in != nil {
			in.sending = false
		}
	}
	if err != nil {
		a.logf("alert: %s: %v (trying again next cycle)", j.msg.Title, err)
		return
	}
	a.logf("alert sent: %s: %s", j.msg.Title, j.msg.Body)
	for _, id := range j.rows {
		in := a.incidents[id]
		switch {
		case in == nil:
		case j.recovery:
			if in.recovered {
				a.end(id)
			}
		default:
			in.pushed = a.now()
			if j.batch != 0 {
				in.batch = j.batch
			}
			a.save(id, in)
		}
	}
}

func (a *Alerter) save(id string, in *incident) {
	if _, err := a.db.Exec(`INSERT INTO incidents (row_id, name, since, pushed, acked, batch) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (row_id) DO UPDATE SET name = excluded.name, since = excluded.since, pushed = excluded.pushed,
		acked = excluded.acked, batch = excluded.batch`,
		id, in.name, in.since.Unix(), stamp(in.pushed), stamp(in.acked), in.batch); err != nil {
		a.logf("alert: %v", err)
	}
}

// ErrNoIncident: there's nothing open for that row.
var ErrNoIncident = errors.New("no open incident for that row")

// Ack silences an incident's reminders until it recovers.
func (a *Alerter) Ack(row string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	in := a.incidents[row]
	if in == nil {
		return ErrNoIncident
	}
	if in.acked.IsZero() {
		in.acked = a.now()
		a.save(row, in)
	}
	return nil
}

// Dismiss takes p off the board until it changes or recovers, and acknowledges its
// incident, so no reminder follows it.
func (a *Alerter) Dismiss(p engine.Problem) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	print, now := p.Print(), a.now()
	if _, err := a.db.Exec(`INSERT INTO dismissed (row_id, print, at) VALUES (?, ?, ?)
		ON CONFLICT (row_id) DO UPDATE SET print = excluded.print, at = excluded.at`, p.Row, print, now.Unix()); err != nil {
		return err
	}
	a.dismissed[p.Row] = print
	// A dismissed row leaves its summary, so it doesn't hold the others' recovery back.
	if in := a.incidents[p.Row]; in != nil {
		if in.acked.IsZero() {
			in.acked = now
		}
		in.batch = 0
		a.save(p.Row, in)
	}
	return nil
}

// Restore puts a dismissed panel back on the board.
func (a *Alerter) Restore(row string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.dismissed[row]; !ok {
		return ErrNotDismissed
	}
	a.undismiss(row)
	return nil
}

// ErrNotDismissed: that row has no dismissed panel.
var ErrNotDismissed = errors.New("that row has no dismissed panel")

// undismiss ends a dismissal. Callers hold a.mu.
func (a *Alerter) undismiss(id string) {
	delete(a.dismissed, id)
	if _, err := a.db.Exec(`DELETE FROM dismissed WHERE row_id = ?`, id); err != nil {
		a.logf("alert: %v", err)
	}
}

// Annotate marks the board's problems that alerted and that the owner acknowledged, and moves
// the ones the owner dismissed off the board (engine.Board.Dismiss).
func (a *Alerter) Annotate(b *engine.Board) {
	a.mu.Lock()
	defer a.mu.Unlock()
	b.Dismiss(func(p engine.Problem) bool {
		print, ok := a.dismissed[p.Row]
		return ok && print == p.Print()
	})
	for _, ps := range [][]engine.Problem{b.Problems, b.Dismissed} {
		for i := range ps {
			if in := a.incidents[ps[i].Row]; in != nil {
				ps[i].Alerted = !in.pushed.IsZero()
				ps[i].Acked = !in.acked.IsZero()
			}
		}
	}
	b.Alerts = "OFF"
	if a.send != nil {
		b.Alerts = "ON"
		if tokenRefused.Load() {
			b.Alerts = "ON, no token"
		}
	}
}

func clock(t, now time.Time) string {
	t, now = t.In(engine.Zone), now.In(engine.Zone)
	if t.YearDay() != now.YearDay() || t.Year() != now.Year() {
		return t.Format("Mon 3:04 PM")
	}
	return t.Format("3:04 PM")
}

func span(d time.Duration) string {
	switch {
	case d < 90*time.Second:
		return "1 minute"
	case d < 90*time.Minute:
		return fmt.Sprintf("%d minutes", int(d.Minutes()+0.5))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d hours", int(d.Hours()+0.5))
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24+0.5))
}

const ntfyURL = "https://ntfy.sh/"

// tokenRefused is true from a signed post ntfy refused (401 or 403) until one is accepted: the alerts
// still go out, but on the anonymous daily limit. The footer says so ("ON, no token").
var tokenRefused atomic.Bool

// Ntfy sends to an ntfy.sh topic, signed with the account's access token when there is
// one (its own daily limit, and days of history). A refused token must not silence the
// alerts, so the message then goes without it. Topic and token are secrets: neither
// reaches a log.
func Ntfy(topic, token string, client *http.Client) Sender {
	return func(ctx context.Context, m Message) error {
		status, err := post(ctx, client, ntfyURL+topic, token, m)
		if err == nil && token != "" {
			switch status {
			case http.StatusUnauthorized, http.StatusForbidden:
				tokenRefused.Store(true)
				status, err = post(ctx, client, ntfyURL+topic, "", m)
			case http.StatusOK:
				tokenRefused.Store(false) // only an accepted signed post clears it; a 429 or 5xx says nothing
			}
		}
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			return fmt.Errorf("ntfy: %d %s", status, http.StatusText(status))
		}
		return nil
	}
}

func post(ctx context.Context, client *http.Client, target, token string, m Message) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewBufferString(m.Body))
	if err != nil {
		return 0, errors.New("bad request") // the URL holds the topic; don't echo it
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Title", m.Title)
	for k, v := range map[string]string{"Tags": m.Tags, "Priority": m.Priority, "Click": m.Click} {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	if m.Ack != "" {
		req.Header.Set("Actions", "view, Dismiss, "+m.Ack)
	}
	resp, err := client.Do(req)
	if err != nil {
		var ue interface{ Unwrap() error }
		if errors.As(err, &ue) {
			return 0, fmt.Errorf("ntfy: %w", ue.Unwrap())
		}
		return 0, errors.New("ntfy: request failed")
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

// Topic reads the ntfy topic from file, or from the systemd credential "ntfy" when file
// is empty. No file means alerts are off.
func Topic(file string) string { return secret(file, "ntfy") }

// Token reads the ntfy access token the same way (credential "ntfy-token"). No file
// means alerts are posted without one.
func Token(file string) string { return secret(file, "ntfy-token") }

func secret(file, credential string) string {
	if file == "" {
		dir := os.Getenv("CREDENTIALS_DIRECTORY")
		if dir == "" {
			return ""
		}
		file = dir + "/" + credential
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.SplitN(string(data), "\n", 2)[0])
}
