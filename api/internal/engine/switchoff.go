package engine

import "slices"

// SwitchRow is the problem panel a cockpit with no dead-man's switch puts up: a fresh
// install has an empty healthchecks_url, and then nobody hears that the cockpit died. Like
// ConfigRow it stands on no row of checks.yaml. It is FAULT, so it pages the phone once it has
// lasted: a missing switch must not sit as a quiet HOLD. It stands only while
// there is no ping URL; a URL on file that hasn't answered yet is not this panel (heartbeat.off).
const SwitchRow = "cockpit/HEARTBEAT"

const (
	switchHead = "The dead-man's switch is off, so nobody would be told if the cockpit died."
)

// withSwitch adds the panel while there is no ping URL.
func (b *Board) withSwitch(ps []Problem) []Problem {
	if b.switchOffSince.IsZero() {
		return ps
	}
	ps = append(ps, Problem{
		Row: SwitchRow, Name: "HEARTBEAT", Group: "cockpit", State: FAULT,
		Head: switchHead, Body: "Put the Healthchecks.io ping URL in the file -healthchecks names (default: the systemd credential \"healthchecks\") on " + Self + ", then restart cockpit.",
		Since: b.switchOffSince, At: b.switchOffSince,
		Checks: []string{}, Rows: []string{SwitchRow},
	})
	sortProblems(ps)
	return ps
}

// SwitchPanelRow stands in for the panel's row, for the brief.
func (b Board) SwitchPanelRow() (Row, bool) {
	if b.switchOffSince.IsZero() {
		return Row{}, false
	}
	return Row{
		ID: SwitchRow, Group: "cockpit", Name: "HEARTBEAT", State: FAULT, Since: b.switchOffSince,
		Kind: "heartbeat", Target: "healthchecks_url", Machine: Self, Units: []string{"cockpit"},
		About: "whether the dead-man's switch is on", Detail: "no Healthchecks.io ping URL",
		Dismissed: slices.ContainsFunc(b.Dismissed, func(p Problem) bool { return p.Row == SwitchRow }),
	}, true
}
