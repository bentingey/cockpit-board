package engine

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	_ "time/tzdata" // any timezone: in checks.yaml loads wherever the binary runs

	"cockpit/api/internal/config"
)

// Problem is one panel at the top of the board: a row that isn't GO, said in plain
// sentences the owner can read cold. What broke, what else broke, when it tries next, and how
// long ago it went wrong. A machine that stops answering takes the rows that broke with
// it into its own panel (Affects), so one outage is one panel and one phone alert.
type Problem struct {
	Row   string    `json:"row"`
	Name  string    `json:"name"`
	Group string    `json:"group"`
	State State     `json:"state"`
	Head  string    `json:"head"`
	Body  string    `json:"body"`
	Since time.Time `json:"since"` // when the row left GO
	// At is when the thing went wrong as the owner would put it: for a job that's late, when it
	// last worked; otherwise when the row left GO. The panel says "37 MINUTES AGO".
	At      time.Time  `json:"at"`
	Action  string     `json:"action,omitempty"`  // the row's terminal action, if any
	Affects []string   `json:"affects,omitempty"` // rows down because this machine is
	Checks  []string   `json:"checks"`            // the checks that aren't GO
	Urgent  bool       `json:"urgent,omitempty"`  // a FAULT that pushes through quiet hours
	Alerted bool       `json:"alerted,omitempty"` // a phone alert went out for it
	Acked   bool       `json:"acked,omitempty"`   // and the owner acknowledged it
	Until   *time.Time `json:"until,omitempty"`   // under maintenance: when the window ends
	// Rows are the rows the panel stands for: its own, then the ones folded into it.
	Rows []string `json:"-"`
	// mark is more for Print to hold on to, where the head says too little.
	mark string
}

var digits = regexp.MustCompile(`[0-9]+`)

// Print is what a dismissal holds on to: the state, the failing checks, the rows folded
// in and the head with its numbers blanked, so "DISK is at 91%" stays dismissed at 92%
// but a different unit failing, or a new check failing, brings the panel back.
func (p Problem) Print() string {
	s := strings.Join([]string{string(p.State), strings.Join(p.Checks, ","), strings.Join(p.Rows, ","),
		digits.ReplaceAllString(p.Head, "#")}, "|")
	if p.mark != "" {
		s += "|" + p.mark
	}
	return s
}

// Zone is the board's clock: checks.yaml's timezone: setting, UTC without one. It is set once at
// start, before the engine runs. Runs: times, alert times and briefs are in it, and the page shows it.
var Zone = time.UTC

// problems writes a panel for every row that isn't GO and isn't off.
func problems(rows []Row, now time.Time) []Problem {
	down := map[string]string{} // machine -> the row whose reach check says it doesn't answer
	for _, r := range rows {
		for _, p := range partsOf(r) {
			if p.reach && p.State == FAULT && !p.Off && p.Maintenance == nil {
				down[p.Machine] = r.ID
			}
		}
	}
	out := []Problem{}
	folded := map[string][]string{}
	foldedIDs := map[string][]string{}
	for _, r := range rows {
		if r.State == GO || r.Off || r.Maintenance != nil {
			continue
		}
		bad := failing(r)
		if len(bad) == 0 {
			continue
		}
		if m := sameMachine(bad); m != "" && down[m] != "" && down[m] != r.ID {
			folded[down[m]] = append(folded[down[m]], r.Name)
			foldedIDs[down[m]] = append(foldedIDs[down[m]], r.ID)
			continue
		}
		out = append(out, describe(r, bad, now))
	}
	for i := range out {
		out[i].Rows = append([]string{out[i].Row}, foldedIDs[out[i].Row]...)
		if names := folded[out[i].Row]; len(names) > 0 {
			out[i].Affects = names
			out[i].Body = strings.TrimSpace(out[i].Body + " Down with it: " + joinAnd(names) + ".")
		}
	}
	sortProblems(out)
	return out
}

func partsOf(r Row) []Row {
	if r.Parts == nil {
		return []Row{r}
	}
	return r.Parts
}

// failing lists a row's checks that aren't GO and aren't off, worst first. A check still
// waiting for its first answer isn't a problem yet: its row reads UNKNOWN, with no panel.
func failing(r Row) []Row {
	var bad []Row
	for _, s := range []State{FAULT, UNKNOWN, HOLD} {
		for _, p := range partsOf(r) {
			if !p.Off && !p.pending && p.Maintenance == nil && p.State == s {
				bad = append(bad, p)
			}
		}
	}
	return bad
}

// sameMachine is the machine every failing check is on, or "".
func sameMachine(bad []Row) string {
	if len(bad) == 0 {
		return ""
	}
	m := bad[0].Machine
	for _, p := range bad {
		if p.Machine != m {
			return ""
		}
	}
	return m
}

func describe(r Row, bad []Row, now time.Time) Problem {
	p := Problem{Row: r.ID, Name: r.Name, Group: r.Group, State: r.State, Since: r.Since, Action: r.Action}
	for _, b := range bad {
		p.Checks = append(p.Checks, b.ID)
		if b.urgent && b.State == FAULT {
			p.Urgent = true
		}
	}
	lead := bad[0]
	p.Head = sentence(lead)
	p.At = r.Since
	if isAge(lead) {
		p.At = now.Add(-time.Duration(*lead.measure * float64(time.Second))).UTC()
	}

	var body []string
	for i, b := range bad[1:] {
		if i == 3 {
			body = append(body, fmt.Sprintf("And %d more.", len(bad)-4))
			break
		}
		body = append(body, sentence(b))
	}
	if next := nextRun(lead.Runs, now); next != "" && lead.Kind == string(config.Fact) {
		body = append(body, "Next try: "+next+".")
	}
	p.Body = strings.Join(body, " ")
	return p
}

// sentence says what is wrong with one check, in plain words.
func sentence(p Row) string {
	about := capital(p.About)
	if p.State == UNKNOWN {
		return "The cockpit can't see " + p.About + ": " + unknownReason(p) + "."
	}
	if p.Kind == string(config.Fact) && FailedExit(p.Value) {
		return about + " can't be read: " + strings.TrimRight(p.Detail, ".") + "."
	}
	if p.problem != "" {
		s := strings.NewReplacer("{value}", p.Value, "{note}", p.note(), "{machine}", p.Machine).Replace(plurals(p.problem, p.Value))
		return capital(strings.TrimRight(s, ".")) + "."
	}
	switch {
	case p.Kind == string(config.Pushes):
		return capital(p.Machine) + " stopped reporting to the cockpit" + agoIn(p.Detail) + "."
	case isAge(p):
		if p.State == HOLD {
			return about + " is late."
		}
		return about + " has stopped."
	case p.expect:
		return about + " has stopped (" + p.Value + ")."
	case strings.HasPrefix(p.Detail, "less than") && p.measure != nil && looksLikeDuration(p.Value):
		return about + " runs out in " + human(*p.measure) + "."
	case p.measure != nil:
		return about + " is at " + p.Value + " (" + p.Detail + ")."
	case p.Kind == string(config.TCP) || p.Kind == string(config.HTTP) || p.Kind == string(config.Minecraft):
		return about + " isn't answering (" + p.Detail + ")."
	}
	return about + ": " + strings.TrimRight(p.Detail, ".") + "."
}

var pluralRE = regexp.MustCompile(`\{value\|([^|{}]*)\|([^|{}]*)\}`)

// plurals turns each {value|one|many} in a problem: text into {value} and the words
// that agree with it: "1 change waits", "3 changes wait".
func plurals(text, value string) string {
	form := "${2}"
	if value == "1" {
		form = "${1}"
	}
	return pluralRE.ReplaceAllString(text, "{value} "+form)
}

// isAge: a "last OK" time, judged by how long ago it was.
func isAge(p Row) bool {
	return p.Kind == string(config.Fact) && strings.HasSuffix(p.Target, "last_ok") && p.measure != nil
}

var agoRE = regexp.MustCompile(`(\S+) ago`)

// agoIn turns "last push from the cockpit's host 6m ago" into " 6 minutes ago".
func agoIn(detail string) string {
	m := agoRE.FindStringSubmatch(detail)
	if m == nil {
		return ""
	}
	d, err := config.ParseDuration(m[1])
	if err != nil {
		return ""
	}
	return " " + human(d.Seconds()) + " ago"
}

func unknownReason(p Row) string {
	d := p.Detail
	switch {
	case strings.HasPrefix(d, "stale: last push from"):
		return p.From + " stopped reporting" + agoIn(d)
	case strings.HasPrefix(d, "no push from"):
		return p.From + " hasn't reported since the cockpit started"
	case strings.HasPrefix(d, "stale: no result"):
		return "the check stopped running"
	case strings.HasPrefix(d, "hung"):
		return "the check is stuck"
	case d == "not checked yet":
		return "not checked yet"
	case strings.Contains(d, "tailnet name"):
		return "its tailnet name didn't look up"
	}
	return strings.TrimRight(d, ".")
}

func looksLikeDuration(v string) bool {
	_, err := config.ParseDuration(v)
	return err == nil
}

// human says a span of seconds the way a person would: "12 minutes", "45 hours", "3 days".
func human(secs float64) string {
	if secs < 0 {
		secs = -secs
	}
	n, unit := int(secs/60+0.5), "minute"
	switch {
	case secs >= 48*3600:
		n, unit = int(secs/86400+0.5), "day"
	case secs >= 90*60:
		n, unit = int(secs/3600+0.5), "hour"
	case n < 1:
		n = 1
	}
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

func capital(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func joinAnd(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

var days = map[string]time.Weekday{"Sun": time.Sunday, "Mon": time.Monday, "Tue": time.Tuesday,
	"Wed": time.Wednesday, "Thu": time.Thursday, "Fri": time.Friday, "Sat": time.Saturday}

// nextRun says when a job with runs: tries next, in the board's Zone: "5:30 AM" later today,
// "tomorrow 5:30 AM", or "Wed 6:30 AM". It understands "HH:MM", "Mon-Fri HH:MM" and "Wed
// HH:MM"; anything else ("monthly", "5m") says nothing.
func nextRun(runs string, now time.Time) string {
	f := strings.Fields(runs)
	if len(f) == 0 || len(f) > 2 {
		return ""
	}
	at, err := time.Parse("15:04", f[len(f)-1])
	if err != nil {
		return ""
	}
	allowed := func(time.Weekday) bool { return true }
	if len(f) == 2 {
		switch d, ok := days[f[0]]; {
		case ok:
			allowed = func(w time.Weekday) bool { return w == d }
		case f[0] == "Mon-Fri":
			allowed = func(w time.Weekday) bool { return w != time.Saturday && w != time.Sunday }
		default:
			return ""
		}
	}
	local := now.In(Zone)
	today := time.Date(local.Year(), local.Month(), local.Day(), at.Hour(), at.Minute(), 0, 0, Zone)
	for i := 0; i < 8; i++ {
		t := today.AddDate(0, 0, i)
		if !t.After(local) || !allowed(t.Weekday()) {
			continue
		}
		switch i {
		case 0:
			return t.Format("3:04 PM")
		case 1:
			return "tomorrow " + t.Format("3:04 PM")
		}
		return t.Format("Mon 3:04 PM")
	}
	return ""
}
