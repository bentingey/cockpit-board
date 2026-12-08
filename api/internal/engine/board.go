package engine

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"cockpit/api/internal/config"
)

// Board is the JSON the board renders: every row, grouped by what it is for, in
// checks.yaml order, the problem panels, and what the BACKUPS and SERVICES tabs need.
type Board struct {
	GeneratedAt time.Time      `json:"generated_at"`
	CycledAt    *time.Time     `json:"cycled_at,omitempty"` // the last cycle; nil before the first
	State       State          `json:"state"`               // the worst row that isn't off
	Counts      map[string]int `json:"counts"`              // rows by state, plus OFF, ASLEEP, DISMISSED and MAINT
	Checks      int            `json:"checks"`
	Rows        int            `json:"rows"`
	IntervalS   float64        `json:"interval_seconds"`
	Config      ConfigStatus   `json:"config"`
	Heartbeat   string         `json:"heartbeat,omitempty"` // the Healthchecks.io ping: OK, FAILING, STALE (no good ping for three intervals) or OFF
	Alerts      string         `json:"alerts,omitempty"`    // the phone alerts: ON, ON, no token (ntfy refused the token) or OFF
	Problems    []Problem      `json:"problems"`            // one panel per incident, worst first
	Dismissed   []Problem      `json:"dismissed"`           // panels the owner dismissed, out of the roll-up
	Maintenance []Problem      `json:"maintenance"`         // panels under planned maintenance, out of the roll-up
	Groups      []Group        `json:"groups"`
	Backups     []BackupLine   `json:"backups"`
	NoRow       int            `json:"no_row"`   // services and jobs on the SERVICES tab that no row covers
	Timezone    string         `json:"timezone"` // the board's Zone, for the page's clocks
	// switchOffSince is set while there is no dead-man's switch (switchoff.go).
	switchOffSince time.Time
}

type ConfigStatus struct {
	LoadedAt time.Time `json:"loaded_at"`
	Error    string    `json:"error,omitempty"` // checks.yaml failed to reload; last good set in use
	// FailedAt is when it first failed to; nil while it loads.
	FailedAt *time.Time `json:"failed_at,omitempty"`
}

type Group struct {
	Name  string `json:"name"`
	State State  `json:"state"`
	Rows  []Row  `json:"rows"`
}

// Row is one line on the board, or one check inside it (Parts). Its fields fill the
// board's six slots: the state drives the rule, then name, where, value, the 24h strip
// and since. A row of several checks takes its state from the worst of them and its
// value and detail from its lead: the worst check, or while all is well the one marked
// show: (or none).
type Row struct {
	ID        string     `json:"id"`
	Group     string     `json:"group"`
	Name      string     `json:"name"`
	Kind      string     `json:"kind"`
	Target    string     `json:"target"`
	From      string     `json:"from,omitempty"`
	Where     string     `json:"where"`
	State     State      `json:"state"`
	Off       bool       `json:"off"`
	Asleep    bool       `json:"asleep,omitempty"`
	Dismissed bool       `json:"dismissed,omitempty"` // The owner dismissed its panel: it leaves the roll-up
	Value     string     `json:"value"`
	Detail    string     `json:"detail"`
	Since     time.Time  `json:"since"`
	CheckedAt *time.Time `json:"checked_at"`
	LatencyMS *int64     `json:"latency_ms,omitempty"`
	// Maintenance: its problem is covered by a window that ends then.
	Maintenance *time.Time `json:"maintenance,omitempty"`
	Strip       []State    `json:"strip,omitempty"` // the last 24 hours, oldest first (history)
	Action      string     `json:"action,omitempty"`
	Quiet       bool       `json:"quiet,omitempty"`   // the board leaves the value out while the row is GO
	Note        bool       `json:"note,omitempty"`    // the board prints the detail under the row while it is GO
	Plain       bool       `json:"plain,omitempty"`   // the value is grey until the row leaves GO
	List        []string   `json:"list,omitempty"`    // lines for the detail view, cells split by tabs
	Players     *Players   `json:"players,omitempty"` // minecraft rows: set only while the answer is fresh

	About   string   `json:"about,omitempty"`   // the check in plain words
	Machine string   `json:"machine,omitempty"` // where it runs
	Runs    string   `json:"runs,omitempty"`    // when a scheduled job runs
	Units   []string `json:"units,omitempty"`   // the services and jobs it covers
	Column  string   `json:"column,omitempty"`  // BACKUPS page: which copy
	Covers  []string `json:"covers,omitempty"`  // BACKUPS page: which data
	Lead    string   `json:"lead,omitempty"`    // the check the row's value and detail come from
	Parts   []Row    `json:"parts,omitempty"`   // a row of several checks: each of them
	Gauges  []Gauge  `json:"gauges,omitempty"`  // a machine row: its meters

	measure  *float64
	noteText string // a fact's note on its own
	problem  string // checks.yaml's problem: sentence
	expect   bool
	urgent   bool
	reach    bool
	show     bool
	pending  bool // its first run hasn't answered yet, and still may
}

// Board builds the current board. Every check's freshness is judged here, at read time,
// so a check that stopped reporting shows UNKNOWN even if nothing else notices.
func (e *Engine) Board() Board {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()

	b := Board{
		GeneratedAt: now.UTC(),
		Timezone:    Zone.String(),
		Counts:      map[string]int{"GO": 0, "HOLD": 0, "FAULT": 0, "UNKNOWN": 0, "OFF": 0, "ASLEEP": 0, "DISMISSED": 0, "MAINT": 0},
		Checks:      len(e.checks),
		Rows:        len(e.layout),
		IntervalS:   e.interval.Seconds(),
		Config:      ConfigStatus{LoadedAt: e.loadedAt.UTC()},
		Problems:    []Problem{},
		Dismissed:   []Problem{},
		Maintenance: []Problem{},
		Groups:      []Group{},
	}
	if !e.cycledAt.IsZero() {
		at := e.cycledAt.UTC()
		b.CycledAt = &at
	}
	if e.loadErr != nil {
		failed := e.failedAt.UTC()
		b.Config.Error, b.Config.FailedAt = e.loadErr.Error(), &failed
		b.Counts["FAULT"]++
	}

	index := map[string]int{}
	var all []State
	var rows []Row
	if !e.switchOffSince.IsZero() {
		b.switchOffSince = e.switchOffSince
		b.Counts["FAULT"]++
		all = append(all, FAULT)
	}
	for _, cr := range e.layout {
		parts := make([]Row, len(cr.Checks))
		for i, c := range cr.Checks {
			parts[i] = e.view(e.rows[c.ID], now)
		}
		r := rollUp(cr, parts)
		for _, g := range cr.Gauges {
			r.Gauges = append(r.Gauges, gauge(g, e.facts, now, e.asleep[g.From]))
		}
		if seen, ok := e.rowSeen[r.ID]; ok && seen.state == Label(r) {
			r.Since = seen.since
		} else if len(r.Parts) > 0 {
			e.rowSeen[r.ID] = seenAs{state: Label(r), since: now.UTC()}
			r.Since = now.UTC()
		}
		i, ok := index[cr.Group]
		if !ok {
			i = len(b.Groups)
			index[cr.Group] = i
			b.Groups = append(b.Groups, Group{Name: cr.Group})
		}
		b.Groups[i].Rows = append(b.Groups[i].Rows, r)
		rows = append(rows, r)
		switch {
		case r.Asleep:
			b.Counts["ASLEEP"]++
		case r.Off:
			b.Counts["OFF"]++
		default:
			b.Counts[string(r.State)]++
			all = append(all, r.State)
		}
	}
	for i := range b.Groups {
		var states []State
		for _, r := range b.Groups[i].Rows {
			if !r.Off {
				states = append(states, r.State)
			}
		}
		b.Groups[i].State = worst(states)
	}
	if e.loadErr != nil {
		all = append(all, FAULT)
	}
	b.State = worst(all)
	b.Problems = b.withSwitch(b.withConfig(problems(rows, now)))
	b.Backups = backups(rows)
	b.NoRow = e.services(now).NoRow
	return b
}

func (r Row) note() string { return r.noteText }

// Dismiss moves the panels dismissed says yes to into Dismissed and takes their rows
// out of the roll-up, the way OFF does: the rows keep their real state (history and the
// brief still see it) and are marked Dismissed; the groups, the board and the counts no
// longer count them. It works on the served board only; alerts and history read the
// board before this.
func (b *Board) Dismiss(dismissed func(Problem) bool) {
	hide := map[string]bool{}
	kept := b.Problems[:0:0]
	for _, p := range b.Problems {
		if !dismissed(p) {
			kept = append(kept, p)
			continue
		}
		b.Dismissed = append(b.Dismissed, p)
		hide[p.Row] = true
		for _, id := range p.Rows {
			hide[id] = true
		}
	}
	if len(hide) == 0 {
		return
	}
	b.Problems = kept
	for i := range b.Groups {
		for j := range b.Groups[i].Rows {
			r := &b.Groups[i].Rows[j]
			if !r.Off && r.Maintenance == nil && hide[r.ID] {
				r.Dismissed = true
			}
		}
	}
	b.rollGroups()
}

// rollGroups counts the rows and rolls up the groups and the board again, after rows
// were set aside (dismissed, or under maintenance). It reads only the rows' marks, so it
// can run twice. A group or board left with only set-aside rows reads GO, not UNKNOWN.
func (b *Board) rollGroups() {
	counts := map[string]int{"GO": 0, "HOLD": 0, "FAULT": 0, "UNKNOWN": 0, "OFF": 0, "ASLEEP": 0, "DISMISSED": 0, "MAINT": 0}
	var all []State
	for i := range b.Groups {
		var states []State
		for _, r := range b.Groups[i].Rows {
			switch {
			case r.Asleep:
				counts["ASLEEP"]++
			case r.Off:
				counts["OFF"]++
			case r.Maintenance != nil:
				counts["MAINT"]++
				states = append(states, GO)
			case r.Dismissed:
				counts["DISMISSED"]++
				states = append(states, GO)
			default:
				counts[string(r.State)]++
				states = append(states, r.State)
			}
		}
		b.Groups[i].State = worst(states)
		all = append(all, states...)
	}
	// The config panel has no row; it counts while it is neither dismissed nor fixed.
	if slices.ContainsFunc(b.Problems, func(p Problem) bool { return p.Row == ConfigRow }) {
		counts[string(FAULT)]++
		all = append(all, FAULT)
	}
	// So does the dead-man's switch panel.
	if slices.ContainsFunc(b.Problems, func(p Problem) bool { return p.Row == SwitchRow }) {
		counts[string(FAULT)]++
		all = append(all, FAULT)
	}
	b.State, b.Counts = worst(all), counts
}

// Label is how a row's state is recorded: its state, or OFF or ASLEEP.
func Label(r Row) string {
	switch {
	case r.Asleep:
		return "ASLEEP"
	case r.Off:
		return "OFF"
	case r.Maintenance != nil:
		return "MAINT"
	}
	return string(r.State)
}

// rollUp makes one board row from its checks' views.
func rollUp(cr config.Row, parts []Row) Row {
	if len(parts) == 1 && parts[0].ID == cr.ID {
		r := parts[0]
		r.Name, r.Where, r.Action, r.Lead = cr.Name, cr.Where, cr.Action, r.ID
		return r
	}
	r := Row{ID: cr.ID, Group: cr.Group, Name: cr.Name, Where: cr.Where, Action: cr.Action, Parts: parts}

	var live []Row
	for _, p := range parts {
		if !p.Off {
			live = append(live, p)
		}
	}
	var lead Row
	if len(live) == 0 {
		// Every check is off: the row is off, and asleep if any of them is.
		r.State, r.Off, lead = UNKNOWN, true, parts[0]
		for _, p := range parts {
			if p.Asleep {
				r.Asleep, lead = true, p
				break
			}
		}
	} else {
		states := make([]State, len(live))
		for i, p := range live {
			states[i] = p.State
		}
		r.State = worst(states)
		lead = live[0]
		if r.State != GO {
			for _, p := range live {
				if p.State == r.State {
					lead = p
					break
				}
			}
		} else if shown := showPart(live); shown != nil {
			lead = *shown
		}
	}

	r.Kind, r.Target, r.From, r.Machine = lead.Kind, lead.Target, lead.From, lead.Machine
	r.Detail, r.CheckedAt, r.LatencyMS, r.List = lead.Detail, lead.CheckedAt, lead.LatencyMS, lead.List
	r.Quiet, r.Note, r.Plain, r.Runs, r.About = lead.Quiet, lead.Note, lead.Plain, lead.Runs, lead.About
	r.Lead, r.measure = lead.ID, lead.measure
	// While all is well, only a show: check's value reaches the board, and a "last OK"
	// age for the since slot ("OK 7h").
	if r.State != GO || lead.show || strings.HasSuffix(lead.Target, ".last_ok") {
		r.Value = lead.Value
	}
	if r.State == GO && !lead.show {
		r.Note = false
	}
	for _, p := range parts {
		if p.Players != nil {
			r.Players = p.Players
			break
		}
	}
	return r
}

// showPart is the show: check whose value the row prints while it is GO. With several,
// the lowest number: the login that runs out soonest.
func showPart(parts []Row) *Row {
	var best *Row
	for i := range parts {
		p := &parts[i]
		if !p.show {
			continue
		}
		if best == nil || p.measure != nil && (best.measure == nil || *p.measure < *best.measure) {
			best = p
		}
	}
	return best
}

// worst rolls states up. No states at all is UNKNOWN: an empty group is not a GO.
func worst(states []State) State {
	if len(states) == 0 {
		return UNKNOWN
	}
	w := GO
	for _, s := range states {
		if s.severity() > w.severity() {
			w = s
		}
	}
	return w
}

// view turns a check's stored result into what the board shows now.
func (e *Engine) view(rw *row, now time.Time) Row {
	c := rw.check
	r := Row{
		ID:      c.ID,
		Group:   c.Group,
		Name:    c.Name,
		Kind:    string(c.Kind),
		Target:  c.Target,
		From:    c.From,
		Where:   c.Where,
		Action:  c.Action,
		Quiet:   c.Quiet,
		Note:    c.Note,
		Plain:   c.Display != "",
		About:   c.About,
		Machine: c.Machine,
		Runs:    c.Runs,
		Units:   c.Units,
		Column:  c.Column,
		Covers:  c.Covers,
		problem: c.Problem,
		expect:  c.HasExpect,
		urgent:  c.Urgent,
		reach:   c.Reach,
		show:    c.Show,
	}
	r.State, r.Since, r.Detail = UNKNOWN, rw.created.UTC(), "not checked yet"
	e.fill(&r, rw, now)
	// A sleeping machine's checks that can't answer are asleep, not unknown or down.
	// Facts sort this out themselves (evalFact), since an age keeps counting. An
	// asleep_when_down check (a laptop's SSH) reads asleep whenever it fails.
	if (e.asleep[c.Machine] || c.AsleepWhenDown) && c.Kind != config.Fact && !r.Off && (r.State == UNKNOWN || r.State == FAULT) {
		r.State, r.Off, r.Asleep = UNKNOWN, true, true
		r.Detail = c.Machine + " is asleep"
	}
	var source string
	switch c.Kind {
	case config.Fact:
		source = c.From
	case config.Pushes:
		source = c.Target
	}
	// A silent machine may only be asleep, and its sleeps check says which. Until that
	// has answered (a restart can drop its saved answer), the silence has no verdict.
	if c.Kind == config.Pushes && r.State == FAULT && !r.Off && e.reachUnasked(c.Target, now) {
		r.State, r.pending = UNKNOWN, true
		r.Detail = "waiting to learn whether " + c.Target + " is asleep"
	}
	if until, ok := e.held[source]; ok && now.Before(until) && !r.Off && r.State != GO {
		r.State, r.pending, r.Value, r.measure = UNKNOWN, true, "", nil
		r.Detail = "waiting for " + source + "'s first push since the cockpit started"
	}
	return r
}

// reachUnasked reports whether machine's sleeps check is still waiting for its first
// answer. One that never answers stops counting once it is overdue. Callers hold e.mu.
func (e *Engine) reachUnasked(machine string, now time.Time) bool {
	for _, c := range e.checks {
		if c.Sleeps && c.Machine == machine {
			if rw := e.rows[c.ID]; rw.last == nil && now.Sub(rw.created) <= e.staleAfter(c) {
				return true
			}
		}
	}
	return false
}

// fill copies a check's latest result into its view, unless it is too old to count.
func (e *Engine) fill(r *Row, rw *row, now time.Time) {
	c := rw.check
	if rw.last == nil {
		if rw.inFlight && now.Sub(rw.started) > c.Timeout+time.Second {
			r.Detail = "hung: running for " + config.FormatDuration(now.Sub(rw.started))
		} else {
			r.pending = now.Sub(rw.created) <= e.staleAfter(c)
		}
		return
	}
	last := *rw.last
	at := last.CheckedAt.UTC()
	r.CheckedAt = &at
	r.Value = last.Value
	if age := now.Sub(last.CheckedAt); age > e.staleAfter(c) {
		// The result is too old to stand for the present. Keep the value for context
		// but never the state: a check that stopped running is not a check that passed.
		r.Since = at
		r.Detail = "stale: no result for " + config.FormatDuration(age)
		if rw.inFlight {
			r.Detail += ", hung for " + config.FormatDuration(now.Sub(rw.started))
		}
		return
	}
	r.State, r.Off, r.Asleep, r.Detail, r.Since = last.State, last.Off, last.Asleep, last.Detail, rw.since.UTC()
	r.List, r.measure, r.noteText = last.List, last.Measure, last.Note
	if last.State != UNKNOWN {
		r.Players = last.Players
	}
	if c.Kind != config.Fact && c.Kind != config.Pushes {
		ms := last.Latency.Milliseconds()
		r.LatencyMS = &ms
	}
}

// BackupLine is one line of the BACKUPS page: a set of data and how fresh each copy of
// it is. Cells are keyed by checks.yaml's backup_columns; a missing key means no check covers it.
type BackupLine struct {
	Name  string          `json:"name"`
	From  string          `json:"from"`
	State State           `json:"state"`
	Cells map[string]Cell `json:"cells"`
}

// Cell is one copy of one set of data: the best of the checks that cover it.
type Cell struct {
	Value  string `json:"value"`
	State  State  `json:"state"`
	Off    bool   `json:"off,omitempty"` // not running yet, or asleep
	Asleep bool   `json:"asleep,omitempty"`
	Check  string `json:"check"`
	// Maintenance: the copy's problem is covered by a window.
	Maintenance bool `json:"maintenance,omitempty"`

	measure *float64
}

// backups lays the checks marked covers:/column: out as the BACKUPS page. Where several
// checks cover the same copy (two backup tools during a migration), the cell shows
// the best and freshest: the data is there if any of them put it there. The BACKUPS row
// still judges every one of them.
func backups(rows []Row) []BackupLine {
	out := []BackupLine{}
	at := map[string]int{}
	for _, r := range rows {
		parts := r.Parts
		if parts == nil {
			parts = []Row{r}
		}
		for _, p := range parts {
			for _, set := range p.Covers {
				i, ok := at[set]
				if !ok {
					i = len(out)
					at[set] = i
					out = append(out, BackupLine{Name: set, Cells: map[string]Cell{}})
				}
				line := &out[i]
				if p.Column == "backed-up" && line.From == "" {
					line.From = p.Machine
				}
				cell := Cell{Value: p.Value, State: p.State, Off: p.Off, Asleep: p.Asleep, Check: p.ID, Maintenance: p.Maintenance != nil, measure: p.measure}
				if old, ok := line.Cells[p.Column]; !ok || cell.beats(old) {
					line.Cells[p.Column] = cell
				}
			}
		}
	}
	for i := range out {
		var states []State
		for _, c := range out[i].Cells {
			switch {
			case c.Maintenance:
				states = append(states, GO) // set aside, like a dismissed row
			case !c.Off:
				states = append(states, c.State)
			}
		}
		out[i].State = worst(states)
	}
	return out
}

// beats: running over off or asleep, then the better state, then the fresher age.
func (c Cell) beats(old Cell) bool {
	if c.Off != old.Off {
		return !c.Off
	}
	if s, o := c.State.severity(), old.State.severity(); s != o {
		return s < o
	}
	return c.measure != nil && (old.measure == nil || *c.measure < *old.measure)
}

// sortProblems puts the worst first, keeping board order among equals.
func sortProblems(ps []Problem) {
	slices.SortStableFunc(ps, func(x, y Problem) int {
		return cmp.Compare(y.State.severity(), x.State.severity())
	})
}
