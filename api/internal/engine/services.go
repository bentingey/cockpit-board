package engine

import (
	"sort"
	"strconv"
	"strings"
	"time"
)

// UnitsFact is the fact each machine pushes listing its own services and jobs, one per
// line of the fact's list: name, state, and when that state began (cockpit-push units).
// Only the SERVICES tab reads it.
const UnitsFact = "units"

// Services is the SERVICES tab: every service and job each machine reports, and the row
// that watches it. One that no row covers is how something new could break quietly, so
// they are counted on the tab.
type Services struct {
	Machines []MachineUnits `json:"machines"`
	NoRow    int            `json:"no_row"`
}

type MachineUnits struct {
	Name   string `json:"name"`
	Asleep bool   `json:"asleep,omitempty"`
	Stale  bool   `json:"stale,omitempty"` // its pushes stopped; the list is the last one
	Units  []Unit `json:"units"`
	NoRow  int    `json:"no_row"`
}

type Unit struct {
	Name  string     `json:"name"`
	State string     `json:"state"` // up, ok, failed, down, running, waiting, idle, off, or missing
	Since *time.Time `json:"since,omitempty"`
	Row   string     `json:"row"` // the row that covers it, "" for none
}

// Services builds the SERVICES tab.
func (e *Engine) Services() Services {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.services(e.now())
}

// services lists each machine's units in board order of the machines. Callers hold e.mu.
func (e *Engine) services(now time.Time) Services {
	names := map[string]string{}
	for _, r := range e.layout {
		names[r.ID] = r.Name
	}
	covered := map[string]map[string]string{} // machine -> unit -> row name
	var order []string
	// Machines in the MACHINES rows' order, then any other machine a check names.
	for _, c := range e.checks {
		if c.Reach && covered[c.Machine] == nil {
			covered[c.Machine] = map[string]string{}
			order = append(order, c.Machine)
		}
	}
	for _, c := range e.checks {
		if c.Machine == "" {
			continue
		}
		if covered[c.Machine] == nil {
			covered[c.Machine] = map[string]string{}
			order = append(order, c.Machine)
		}
		for _, u := range c.Units {
			if _, ok := covered[c.Machine][u]; !ok {
				covered[c.Machine][u] = names[c.RowID]
			}
		}
	}

	out := Services{Machines: []MachineUnits{}}
	for _, m := range order {
		f, ok := e.facts.Get(m, UnitsFact)
		if !ok {
			continue
		}
		mu := MachineUnits{Name: m, Asleep: e.asleep[m], Stale: !e.facts.fresh(m, now), Units: []Unit{}}
		listed := map[string]bool{}
		for _, line := range f.List {
			cells := strings.Split(line, "\t")
			if cells[0] == "" {
				continue
			}
			u := Unit{Name: cells[0], Row: covered[m][cells[0]]}
			if len(cells) > 1 {
				u.State = cells[1]
			}
			if len(cells) > 2 {
				if t, err := time.Parse(time.RFC3339, cells[2]); err == nil {
					u.Since = &t
				}
			}
			// Off (disabled) and idle (started only by something else: an OnFailure
			// handler) need no row of their own.
			if u.Row == "" && u.State != "off" && u.State != "idle" {
				mu.NoRow++
			}
			listed[u.Name] = true
			mu.Units = append(mu.Units, u)
		}
		// A unit a check names that the push left out reads "missing": a failed systemctl or
		// docker call drops units from the list, and they must not just vanish. Only a whole
		// list whose note names a failure says so: the push cuts a long one (its value is the
		// full count), it never lists a unit a package installed (smbd, dhcpcd), and a name with
		// a systemd type suffix (brain.socket) is one it never lists either.
		if n, err := strconv.Atoi(valueText(f.Value)); err == nil && n == len(f.List) && strings.Contains(f.Note, ";") {
			for name, row := range covered[m] {
				if !listed[name] && !hasUnitSuffix(name) {
					mu.Units = append(mu.Units, Unit{Name: name, State: "missing", Row: row})
				}
			}
			sort.SliceStable(mu.Units, func(i, j int) bool { return mu.Units[i].Name < mu.Units[j].Name })
		}
		out.NoRow += mu.NoRow
		out.Machines = append(out.Machines, mu)
	}
	return out
}

// hasUnitSuffix says a name carries a systemd unit type (brain.socket, apt-daily.timer). The
// push lists a service or timer by its bare name and a container by its own, so such a name
// is never in its list.
func hasUnitSuffix(name string) bool {
	for _, t := range []string{".service", ".timer", ".socket", ".path", ".mount", ".automount", ".target", ".slice", ".scope", ".swap", ".device"} {
		if strings.HasSuffix(name, t) {
			return true
		}
	}
	return false
}
