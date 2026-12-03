// Package config reads checks.yaml into rows and their checks.
//
// A row is one line on the board. It names a group (what the thing is for) and holds one
// or more checks, each with exactly one verb: tcp, http, minecraft, exec (pulled or run by
// the cockpit), fact (pushed by a machine) or pushes (whether a machine still reports).
// A row written as a single check, with no checks: list, is a row of one.
// See docs/design.md, "Defining a check".
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Kind is a check's verb.
type Kind string

const (
	TCP  Kind = "tcp"
	HTTP Kind = "http"
	Exec Kind = "exec"
	Fact Kind = "fact"
	// Minecraft is a pull: the server list ping (status protocol) on host:port.
	Minecraft Kind = "minecraft"
	// Pushes is whether a machine's pushes still arrive: GO while they're fresh.
	Pushes Kind = "pushes"
)

// Row is one line on the board: one or more checks rolled up into a state.
type Row struct {
	ID     string // group/name
	Name   string
	Group  string
	Where  string
	Action string
	Checks []Check
	Gauges []Gauge // the meters under a row with checks:
}

// Default per-check timeouts, used when a check sets none.
const (
	DefaultTimeout     = 5 * time.Second
	DefaultExecTimeout = 10 * time.Second
)

// Check is one validated check definition.
type Check struct {
	ID    string // group/name for a row of one; group/row/part for a check in a row
	Name  string // the check's own name: the row's for a row of one, else the part's
	Group string
	RowID string // the row it belongs to
	Where string // the board's "where" slot: ":25565", "attic", "03:00"
	Kind  Kind

	Target string   // tcp host:port, http URL, or the fact key
	Argv   []string // exec only
	Status int      // http only: the expected status code
	// TLS (tcp only) also completes a TLS handshake, without checking the certificate, and
	// closes cleanly. A bare connect makes some TLS servers log a handshake error every
	// cycle.
	TLS bool

	From string // fact only: the machine that pushes it
	// Node (pushes only) is the stable Tailscale node ID of that machine (tailscale status --json,
	// Self or Peer "ID"). /api/push files a machine's facts only for a caller with this ID.
	Node      string
	Expect    string     // fact only: the exact value that means GO ("" = none)
	HasExpect bool       //
	Limits    Thresholds // fact only

	Timeout time.Duration // pull and exec only
	// Optional: a failed probe means "off", not FAULT. On a fact, a machine that pushes
	// but doesn't send it means "not running yet": a job that hasn't had its first run.
	Optional bool

	// Quiet keeps a fact's number off the board while the row is GO: DISK at 40% says
	// nothing, and at 86% the row is HOLD and shows it.
	Quiet bool

	// Note prints the fact's note under the row while it is GO: which devices are off.
	// Without it the note is kept for the detail view and the fault band.
	Note bool

	// Display names a second fact from the same machine whose number the row prints in
	// place of the judged one, in grey until the row leaves GO. A row can count everything
	// that waits but hold only on what the owner can act on now.
	Display string

	// Action names something the owner can start from the row's detail view when it isn't GO:
	// a link the owner's device opens in a terminal. The cockpit itself runs nothing.
	Action string

	// About says what the check watches in plain words, for the problem panel: "the
	// cloud copy of the backups". Problem replaces the panel's first sentence when this
	// check is the one that broke; {value}, {note} and {machine} are filled in.
	About   string
	Problem string
	// Runs is when a scheduled job runs ("04:30", "Wed 06:30", "Sun 09:00"), so the
	// panel can say when it tries next.
	Runs string
	// Units names the services and jobs this check covers on its machine, as the
	// SERVICES page lists them (systemd units without .service, launchd labels without
	// the owner's label prefix). The agent brief points at their logs.
	Units []string
	// Machine is where the thing runs: the pushing machine, the tailnet host, or on:.
	Machine string
	// Reach marks the check that says whether its machine answers at all. When it fails,
	// the machine's problem panel names the other rows that broke with it, and they get
	// no panel or phone alert of their own.
	Reach bool
	// Sleeps marks the reachability check of a machine that is often off (a desktop): when it
	// fails and the machine's pushes have stopped, the machine is asleep, and its checks
	// read ASLEEP instead of UNKNOWN. It implies Reach.
	Sleeps bool
	// AsleepWhenDown: a sleeps check whose failure always reads ASLEEP, even while the
	// machine still pushes. A closed Mac laptop wakes for moments (dark wakes): its push job
	// reports but SSH doesn't answer, and that is not a fault. Needs sleeps.
	AsleepWhenDown bool
	// KeepsCounting: a "last OK" fact whose age keeps being judged on its last value while
	// its machine is asleep (a desktop's backups). Without it, an asleep machine's facts read
	// ASLEEP: a sync that only runs while a desktop is on shouldn't go late overnight.
	KeepsCounting bool
	// Urgent: a FAULT here pushes to the phone even in quiet hours.
	Urgent bool
	// FailAfter holds a check that was GO at GO until its fault has lasted this long, so a
	// service restarting through a deploy doesn't flash red. omitempty keeps the saved
	// fingerprint of every check without it (engine.definition).
	FailAfter time.Duration `json:",omitempty"`
	// Show: the row prints this check's value while the row is GO. With several, the
	// lowest number wins (the soonest login expiry).
	Show bool
	// Field reads one field of an http check's JSON reply as the value, judged by the
	// thresholds like a fact. Countdown reads a timestamp as the time left until it.
	Field     string
	Countdown bool
	// NullOK: a null (not a missing) field is the healthy answer and reads GO. A reply
	// that lacks the field is still UNKNOWN. On a fact the healthy answer is the value
	// "none" (nothing to count down to), and "unknown: why" is UNKNOWN with that reason.
	NullOK bool
	// Covers and Column place the check on the BACKUPS page: which data it protects and
	// which copy of it the check is about.
	Covers []string
	Column string
}

// Thresholds on a fact. Any may be nil.
type Thresholds struct {
	WarnBelow, FaultBelow, WarnAbove, FaultAbove *Quantity
}

func (t Thresholds) Any() bool {
	return t.WarnBelow != nil || t.FaultBelow != nil || t.WarnAbove != nil || t.FaultAbove != nil
}

// Quantity is a threshold: a duration ("3d", "12h") or a plain number ("85", "85%").
type Quantity struct {
	IsDuration bool
	Duration   time.Duration
	Number     float64
}

// MaxFailAfter bounds fail_after: it delays the phone alert's own wait by as much.
const MaxFailAfter = 5 * time.Minute

var actionName = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// nodeID is the shape of a stable Tailscale node ID: "n", letters and digits, then CNTRL.
var nodeID = regexp.MustCompile(`^n[A-Za-z0-9]+CNTRL$`)

// rawCheck mirrors one entry of checks.yaml as written.
type rawCheck struct {
	Name      string   `yaml:"name"`
	Group     string   `yaml:"group"`
	Where     string   `yaml:"where"`
	TCP       string   `yaml:"tcp"`
	TLS       bool     `yaml:"tls"`
	Minecraft string   `yaml:"minecraft"`
	HTTP      string   `yaml:"http"`
	Status    int      `yaml:"status"`
	Exec      execSpec `yaml:"exec"`
	From      string   `yaml:"from"`
	Fact      string   `yaml:"fact"`
	Expect    any      `yaml:"expect"`
	Timeout   string   `yaml:"timeout"`
	Optional  bool     `yaml:"optional"`
	Quiet     bool     `yaml:"quiet"`
	Note      bool     `yaml:"note"`
	Display   string   `yaml:"display"`
	Action    string   `yaml:"action"`
	Pushes    string   `yaml:"pushes"`
	Node      string   `yaml:"node"`

	About          string   `yaml:"about"`
	Problem        string   `yaml:"problem"`
	Runs           string   `yaml:"runs"`
	Units          []string `yaml:"units"`
	On             string   `yaml:"on"`
	Reach          bool     `yaml:"reach"`
	Sleeps         bool     `yaml:"sleeps"`
	AsleepWhenDown bool     `yaml:"asleep_when_down"`
	Urgent         bool     `yaml:"urgent"`
	FailAfter      string   `yaml:"fail_after"`
	Keeps          bool     `yaml:"keeps_counting"`
	Show           bool     `yaml:"show"`
	Field          string   `yaml:"field"`
	Countdown      bool     `yaml:"countdown"`
	NullOK         bool     `yaml:"null_ok"`
	Covers         []string `yaml:"covers"`
	Column         string   `yaml:"column"`

	// BackupColumns is an entry of its own, not a row: the BACKUPS page's columns, which a check's column: names.
	// Only validated for now: the BACKUPS page still draws a fixed list (web/src/Backups.svelte, COLUMNS:
	// backed-up, offsite, tested), and the engine takes a line's "From" from its backed-up cell.
	BackupColumns []string `yaml:"backup_columns"`
	// Timezone and QuietHours are entries of their own too (Settings).
	Timezone   string `yaml:"timezone"`
	QuietHours string `yaml:"quiet_hours"`

	Checks []rawCheck `yaml:"checks"`
	Gauges []rawGauge `yaml:"gauges"`

	WarnBelow  string `yaml:"warn_below"`
	FaultBelow string `yaml:"fault_below"`
	WarnAbove  string `yaml:"warn_above"`
	FaultAbove string `yaml:"fault_above"`
}

// execSpec accepts either a shell string or an argv list.
type execSpec []string

func (e *execSpec) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.ScalarNode:
		*e = execSpec{"/bin/sh", "-c", n.Value}
		return nil
	case yaml.SequenceNode:
		var argv []string
		if err := n.Decode(&argv); err != nil {
			return err
		}
		*e = argv
		return nil
	}
	return fmt.Errorf("line %d: exec must be a string or a list", n.Line)
}

// Load reads and validates a checks.yaml file.
func Load(path string) ([]Row, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

// Checks lists every check of every row, in board order.
func Checks(rows []Row) []Check {
	var out []Check
	for _, r := range rows {
		out = append(out, r.Checks...)
	}
	return out
}

// Parse validates checks.yaml content. Unknown keys are errors, so a typo like
// "warn_bellow" can't silently drop a threshold.
func Parse(data []byte) ([]Row, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var raws []rawCheck
	if err := dec.Decode(&raws); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}

	var errs []error
	var columns []string
	if _, err := settings(raws); err != nil {
		errs = append(errs, err)
	}
	for _, r := range raws {
		if r.BackupColumns != nil {
			columns = r.BackupColumns
		}
	}
	rows := make([]Row, 0, len(raws))
	seen := map[string]bool{}
	for i, r := range raws {
		if r.setting() {
			continue
		}
		label := r.Name
		if label == "" {
			label = fmt.Sprintf("#%d", i+1)
		}
		row, err := r.row()
		if err == nil {
			for _, c := range row.Checks {
				if c.Column != "" && !slices.Contains(columns, c.Column) {
					err = fmt.Errorf("column %q: want one of backup_columns (%s)", c.Column, strings.Join(columns, ", "))
					break
				}
			}
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("row %s: %w", label, err))
			continue
		}
		dup := seen[row.ID]
		seen[row.ID] = true
		for _, c := range row.Checks {
			if c.ID != row.ID {
				dup = dup || seen[c.ID]
				seen[c.ID] = true
			}
		}
		if dup {
			errs = append(errs, fmt.Errorf("row %s: duplicate", row.ID))
			continue
		}
		rows = append(rows, row)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return rows, nil
}

// Settings are checks.yaml's board-wide entries besides backup_columns, each an entry of its own,
// read at start (a change needs a restart):
//
//   - timezone: Europe/Berlin    the board's clock (an IANA name); UTC without one
//   - quiet_hours: "22-07"       phone alerts that aren't urgent wait from 22:00 to 07:00; none without one
type Settings struct {
	Zone                  *time.Location
	Quiet                 bool
	QuietFrom, QuietUntil int
}

// LoadSettings reads the settings of a checks.yaml file.
func LoadSettings(path string) (Settings, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Settings{Zone: time.UTC}, err
	}
	var raws []rawCheck
	if err := yaml.Unmarshal(data, &raws); err != nil {
		return Settings{Zone: time.UTC}, err
	}
	return settings(raws)
}

// setting reports whether an entry is a board-wide setting rather than a row.
func (r rawCheck) setting() bool {
	return r.BackupColumns != nil || r.Timezone != "" || r.QuietHours != ""
}

// settings reads the setting entries: each alone in its entry, and each once.
func settings(raws []rawCheck) (Settings, error) {
	out := Settings{Zone: time.UTC}
	var errs []error
	seen := map[string]bool{}
	for i, r := range raws {
		if !r.setting() {
			continue
		}
		key, alone := "backup_columns", rawCheck{BackupColumns: r.BackupColumns}
		switch {
		case r.Timezone != "":
			key, alone = "timezone", rawCheck{Timezone: r.Timezone}
			loc, err := time.LoadLocation(r.Timezone)
			if err != nil {
				errs = append(errs, fmt.Errorf("#%d: timezone %q: %w", i+1, r.Timezone, err))
			} else {
				out.Zone = loc
			}
		case r.QuietHours != "":
			key, alone = "quiet_hours", rawCheck{QuietHours: r.QuietHours}
			from, until, err := hours(r.QuietHours)
			if err != nil {
				errs = append(errs, fmt.Errorf("#%d: quiet_hours %q: %w", i+1, r.QuietHours, err))
			} else {
				out.Quiet, out.QuietFrom, out.QuietUntil = true, from, until
			}
		}
		if seen[key] || !reflect.DeepEqual(r, alone) {
			errs = append(errs, fmt.Errorf("#%d: %s is an entry of its own, once", i+1, key))
		}
		seen[key] = true
	}
	return out, errors.Join(errs...)
}

// hours reads "22-07" or "22:00-07:00": whole hours, two different ones.
func hours(s string) (int, int, error) {
	a, b, ok := strings.Cut(s, "-")
	if !ok {
		return 0, 0, errors.New(`want "FROM-UNTIL" in whole hours, such as "22-07"`)
	}
	parse := func(v string) (int, error) {
		v = strings.TrimSuffix(strings.TrimSpace(v), ":00")
		h, err := strconv.Atoi(v)
		if err != nil || h < 0 || h > 23 {
			return 0, fmt.Errorf("%q is not a whole hour (0-23)", v)
		}
		return h, nil
	}
	from, err := parse(a)
	if err != nil {
		return 0, 0, err
	}
	until, err := parse(b)
	if err != nil {
		return 0, 0, err
	}
	if from == until {
		return 0, 0, errors.New("from and until are the same hour")
	}
	return from, until, nil
}

// row reads one entry: a single check (a row of one) or a row with a checks: list.
func (r rawCheck) row() (Row, error) {
	if r.Name == "" {
		return Row{}, errors.New("no name")
	}
	if r.Group == "" {
		return Row{}, errors.New("no group")
	}
	if strings.Contains(r.Name, "/") || strings.Contains(r.Group, "/") {
		return Row{}, errors.New("name and group may not contain /")
	}
	if r.Action != "" && !actionName.MatchString(r.Action) {
		return Row{}, fmt.Errorf("action %q: want lowercase letters, digits and dashes", r.Action)
	}
	row := Row{ID: r.Group + "/" + r.Name, Name: r.Name, Group: r.Group, Where: r.Where, Action: r.Action}
	if r.Checks == nil {
		if r.Gauges != nil {
			return Row{}, errors.New("gauges: goes on a row with checks:")
		}
		c, err := r.check(row.ID, row.ID)
		if err != nil {
			return Row{}, err
		}
		row.Where = c.Where
		row.Checks = []Check{c}
		return row, nil
	}

	// A row with checks: carries only what the board shows for the row as a whole.
	only := rawCheck{Name: r.Name, Group: r.Group, Where: r.Where, Action: r.Action, Checks: r.Checks, Gauges: r.Gauges}
	if !reflect.DeepEqual(r, only) {
		return Row{}, errors.New("a row with checks: takes only name, group, where, action and gauges; the rest goes on its checks")
	}
	if len(r.Checks) == 0 {
		return Row{}, errors.New("checks: is empty")
	}
	for i, p := range r.Checks {
		label := p.Name
		if label == "" {
			label = fmt.Sprintf("#%d", i+1)
		}
		if p.Group != "" || p.Action != "" || p.Checks != nil || p.Gauges != nil {
			return Row{}, fmt.Errorf("check %s: group, action, checks and gauges belong on the row", label)
		}
		if p.Name == "" {
			return Row{}, fmt.Errorf("check %s: no name", label)
		}
		if strings.Contains(p.Name, "/") {
			return Row{}, fmt.Errorf("check %s: name may not contain /", label)
		}
		p.Group = r.Group
		c, err := p.check(row.ID, row.ID+"/"+p.Name)
		if err != nil {
			return Row{}, fmt.Errorf("check %s: %w", label, err)
		}
		row.Checks = append(row.Checks, c)
	}
	if row.Where == "" {
		row.Where = row.Checks[0].Where
	}
	var err error
	if row.Gauges, err = gauges(r.Gauges); err != nil {
		return Row{}, err
	}
	return row, nil
}

func (r rawCheck) check(rowID, id string) (Check, error) {
	c := Check{
		ID:             id,
		Name:           r.Name,
		Group:          r.Group,
		RowID:          rowID,
		Where:          r.Where,
		Optional:       r.Optional,
		Quiet:          r.Quiet,
		Note:           r.Note,
		Display:        r.Display,
		Action:         r.Action,
		About:          r.About,
		Problem:        r.Problem,
		Runs:           r.Runs,
		Units:          r.Units,
		Reach:          r.Reach || r.Sleeps,
		Sleeps:         r.Sleeps,
		AsleepWhenDown: r.AsleepWhenDown,
		Urgent:         r.Urgent,
		KeepsCounting:  r.Keeps,
		Show:           r.Show,
		Field:          r.Field,
		Countdown:      r.Countdown,
		NullOK:         r.NullOK,
		Covers:         r.Covers,
		Column:         r.Column,
	}
	if c.About == "" {
		c.About = strings.ToLower(r.Name)
	}
	if (len(r.Covers) == 0) != (r.Column == "") {
		return Check{}, errors.New("covers and column go together")
	}

	verbs := 0
	for _, set := range []bool{r.TCP != "", r.Minecraft != "", r.HTTP != "", len(r.Exec) > 0, r.Fact != "", r.Pushes != ""} {
		if set {
			verbs++
		}
	}
	if verbs != 1 {
		return Check{}, errors.New("needs exactly one of tcp, minecraft, http, exec, fact, pushes")
	}
	if r.AsleepWhenDown && !r.Sleeps {
		return Check{}, errors.New("asleep_when_down needs sleeps")
	}
	if (r.Sleeps || r.Reach || r.TLS) && r.TCP == "" {
		return Check{}, errors.New("reach, sleeps and tls apply only to a tcp check")
	}
	if r.Field == "" && r.Fact == "" && r.NullOK {
		return Check{}, errors.New("null_ok needs field or fact")
	}
	if r.Field == "" && r.Fact == "" && r.Countdown {
		return Check{}, errors.New("countdown needs field or fact")
	}

	judged := r.Expect != nil || r.WarnBelow != "" || r.FaultBelow != "" || r.WarnAbove != "" || r.FaultAbove != ""
	if r.Node != "" && r.Pushes == "" {
		return Check{}, errors.New("node applies only to a pushes check")
	}
	pushedOnly := r.From != "" || r.Note || r.Display != "" || (judged && r.Field == "")

	switch {
	case r.TCP != "":
		c.Kind, c.Target, c.TLS = TCP, r.TCP, r.TLS
		host, port, err := net.SplitHostPort(r.TCP)
		if err != nil || host == "" || port == "" {
			return Check{}, fmt.Errorf("tcp %q: want host:port", r.TCP)
		}
		if c.Where == "" {
			c.Where = ":" + port
		}
	case r.Minecraft != "":
		c.Kind, c.Target = Minecraft, r.Minecraft
		host, port, err := net.SplitHostPort(r.Minecraft)
		if err != nil || host == "" || port == "" {
			return Check{}, fmt.Errorf("minecraft %q: want host:port", r.Minecraft)
		}
		if c.Where == "" {
			c.Where = ":" + port
		}
	case r.HTTP != "":
		c.Kind, c.Target = HTTP, r.HTTP
		if !strings.HasPrefix(r.HTTP, "http://") && !strings.HasPrefix(r.HTTP, "https://") {
			return Check{}, fmt.Errorf("http %q: want an http:// or https:// URL", r.HTTP)
		}
		c.Status = r.Status
		if c.Status == 0 {
			c.Status = 200
		}
		if c.Where == "" {
			c.Where = "http"
		}
	case len(r.Exec) > 0:
		c.Kind, c.Argv = Exec, r.Exec
		c.Target = strings.Join(r.Exec, " ")
		if c.Where == "" {
			c.Where = "exec"
		}
	case r.Fact != "":
		c.Kind, c.Target, c.From = Fact, r.Fact, r.From
		if c.From == "" {
			return Check{}, errors.New("fact needs from: (the machine that pushes it)")
		}
		if c.Where == "" {
			c.Where = c.From
		}
	case r.Pushes != "":
		c.Kind, c.Target, c.Node = Pushes, r.Pushes, r.Node
		if c.Where == "" {
			c.Where = r.Pushes
		}
	}
	c.Machine = r.On
	if c.Machine == "" {
		c.Machine = machineOf(c)
	}
	if len(c.Units) > 0 && c.Machine == "" {
		return Check{}, errors.New("units need a machine: a tailnet host, from: or on:")
	}
	if c.Reach && c.Machine == "" {
		return Check{}, errors.New("reach and sleeps need a tailnet host or on:")
	}
	if r.FailAfter != "" {
		d, err := ParseDuration(r.FailAfter)
		if err != nil {
			return Check{}, fmt.Errorf("fail_after: %w", err)
		}
		if d <= 0 || d > MaxFailAfter {
			return Check{}, fmt.Errorf("fail_after: want more than 0 and at most %s", FormatDuration(MaxFailAfter))
		}
		// A reach check's FAULT is what says a machine is down or asleep.
		if c.Reach {
			return Check{}, errors.New("fail_after doesn't apply to a reach or sleeps check")
		}
		c.FailAfter = d
	}
	if r.Field != "" && c.Kind != HTTP {
		return Check{}, errors.New("field applies only to http")
	}

	if r.Keeps && c.Kind != Fact {
		return Check{}, errors.New("keeps_counting applies only to a fact")
	}
	if c.Kind == Fact || r.Field != "" {
		if c.Kind == Fact && (r.Timeout != "" || r.Status != 0) {
			return Check{}, errors.New("timeout and status don't apply to a fact")
		}
		if err := c.judging(r); err != nil {
			return Check{}, err
		}
		if c.Kind == Fact {
			// Urgent acts on FAULT only, and a fact has no other way to one: without these
			// it could only ever HOLD (an urgent fact with only warn limits would).
			if c.Urgent && !c.HasExpect && c.Limits.FaultAbove == nil && c.Limits.FaultBelow == nil {
				return Check{}, errors.New("urgent needs expect, fault_above or fault_below: urgent pages only on FAULT")
			}
			return c, nil
		}
	} else if c.Kind == Pushes {
		if r.Node != "" && !nodeID.MatchString(r.Node) {
			return Check{}, fmt.Errorf("node %q: want a stable Tailscale node ID such as nEXAMPLE001CNTRL", r.Node)
		}
		if r.Timeout != "" || r.Status != 0 || r.Optional || pushedOnly || judged {
			return Check{}, errors.New("pushes takes no timeout, status, optional, from or thresholds")
		}
		return c, nil
	}

	if pushedOnly {
		return Check{}, errors.New("from, note and display apply only to a fact; expect and thresholds to a fact or an http field")
	}
	if r.Status != 0 && c.Kind != HTTP {
		return Check{}, errors.New("status applies only to http")
	}
	c.Timeout = DefaultTimeout
	if c.Kind == Exec {
		c.Timeout = DefaultExecTimeout
	}
	if r.Timeout != "" {
		d, err := ParseDuration(r.Timeout)
		if err != nil {
			return Check{}, fmt.Errorf("timeout: %w", err)
		}
		if d <= 0 {
			return Check{}, errors.New("timeout must be positive")
		}
		c.Timeout = d
	}
	return c, nil
}

// judging reads expect: or the thresholds.
func (c *Check) judging(r rawCheck) error {
	if r.Expect != nil {
		c.Expect, c.HasExpect = fmt.Sprint(r.Expect), true
	}
	var err error
	for _, t := range []struct {
		raw string
		dst **Quantity
	}{
		{r.WarnBelow, &c.Limits.WarnBelow}, {r.FaultBelow, &c.Limits.FaultBelow},
		{r.WarnAbove, &c.Limits.WarnAbove}, {r.FaultAbove, &c.Limits.FaultAbove},
	} {
		if t.raw == "" {
			continue
		}
		if *t.dst, err = ParseQuantity(t.raw); err != nil {
			return err
		}
	}
	if c.HasExpect && c.Limits.Any() {
		return errors.New("use expect or thresholds, not both")
	}
	return c.Limits.consistent()
}

// machineOf names the machine a check is about: the one that pushes a fact, the one
// whose pushes are watched, or a tailnet host's short name (name.tailnet.ts.net, Tailscale's MagicDNS). Public
// names have none.
func machineOf(c Check) string {
	switch c.Kind {
	case Fact:
		return c.From
	case Pushes:
		return c.Target
	case Exec:
		return ""
	}
	host := c.Target
	if c.Kind == HTTP {
		u, err := url.Parse(c.Target)
		if err != nil {
			return ""
		}
		host = u.Hostname()
	} else if h, _, err := net.SplitHostPort(c.Target); err == nil {
		host = h
	}
	name, tailnet, _ := strings.Cut(host, ".")
	if t, ok := strings.CutSuffix(tailnet, ".ts.net"); ok && t != "" && !strings.Contains(t, ".") {
		return name
	}
	return ""
}

// consistent rejects thresholds that mix durations and numbers, or whose warn and
// fault levels are the wrong way round.
func (t Thresholds) consistent() error {
	var kinds []bool
	for _, q := range []*Quantity{t.WarnBelow, t.FaultBelow, t.WarnAbove, t.FaultAbove} {
		if q != nil {
			kinds = append(kinds, q.IsDuration)
		}
	}
	for _, k := range kinds {
		if k != kinds[0] {
			return errors.New("thresholds mix durations and numbers")
		}
	}
	if t.WarnBelow != nil && t.FaultBelow != nil && t.FaultBelow.value() > t.WarnBelow.value() {
		return errors.New("fault_below is above warn_below")
	}
	if t.WarnAbove != nil && t.FaultAbove != nil && t.FaultAbove.value() < t.WarnAbove.value() {
		return errors.New("fault_above is below warn_above")
	}
	return nil
}

func (q Quantity) value() float64 {
	if q.IsDuration {
		return q.Duration.Seconds()
	}
	return q.Number
}

// ParseQuantity reads a threshold: a duration with a unit, or a number with an
// optional trailing %.
func ParseQuantity(s string) (*Quantity, error) {
	s = strings.TrimSpace(s)
	if n, err := strconv.ParseFloat(strings.TrimSuffix(s, "%"), 64); err == nil {
		return &Quantity{Number: n}, nil
	}
	d, err := ParseDuration(s)
	if err != nil {
		return nil, fmt.Errorf("threshold %q: not a number or a duration", s)
	}
	return &Quantity{IsDuration: true, Duration: d}, nil
}

// ParseDuration reads durations like "90s", "5m", "12h", "3d" and "1d12h". Days are
// allowed because thresholds on backups and tokens are naturally in days. A leading
// minus is allowed so an expired token's "-1h" reads as below every threshold.
func ParseDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errors.New("empty duration")
	}
	neg := strings.HasPrefix(s, "-")
	rest := strings.TrimPrefix(s, "-")
	if rest == "" {
		return 0, fmt.Errorf("duration %q: want e.g. 90s, 5m, 12h, 3d", s)
	}
	var total time.Duration
	for rest != "" {
		i := 0
		for i < len(rest) && (rest[i] >= '0' && rest[i] <= '9' || rest[i] == '.') {
			i++
		}
		j := i
		for j < len(rest) && (rest[j] < '0' || rest[j] > '9') && rest[j] != '.' {
			j++
		}
		if i == 0 || j == i {
			return 0, fmt.Errorf("duration %q: want e.g. 90s, 5m, 12h, 3d", s)
		}
		n, err := strconv.ParseFloat(rest[:i], 64)
		if err != nil {
			return 0, fmt.Errorf("duration %q: %w", s, err)
		}
		var unit time.Duration
		switch rest[i:j] {
		case "ms":
			unit = time.Millisecond
		case "s":
			unit = time.Second
		case "m":
			unit = time.Minute
		case "h":
			unit = time.Hour
		case "d":
			unit = 24 * time.Hour
		default:
			return 0, fmt.Errorf("duration %q: unknown unit %q", s, rest[i:j])
		}
		total += time.Duration(n * float64(unit))
		rest = rest[j:]
	}
	if neg {
		total = -total
	}
	return total, nil
}

// FormatDuration renders a duration the way the board shows it: the two largest
// units, "3d04h", "41m", "9s".
func FormatDuration(d time.Duration) string {
	neg := d < 0
	if neg {
		d = -d
	}
	var s string
	switch {
	case d >= 24*time.Hour:
		days, hours := int(d/(24*time.Hour)), int(d%(24*time.Hour)/time.Hour)
		s = fmt.Sprintf("%dd%02dh", days, hours)
		if hours == 0 {
			s = fmt.Sprintf("%dd", days)
		}
	case d >= time.Hour:
		hours, mins := int(d/time.Hour), int(d%time.Hour/time.Minute)
		s = fmt.Sprintf("%dh%02dm", hours, mins)
		if mins == 0 {
			s = fmt.Sprintf("%dh", hours)
		}
	case d >= time.Minute:
		s = fmt.Sprintf("%dm", int(d/time.Minute))
	default:
		s = fmt.Sprintf("%ds", int(d/time.Second))
	}
	if neg {
		return "-" + s
	}
	return s
}
