package engine

import (
	"slices"
	"strings"
)

// ConfigRow is the problem panel a checks.yaml that failed to reload puts up. No row of
// checks.yaml stands behind it, so the board's groups don't hold it; alerts, DISMISS and
// the brief treat it as any FAULT panel.
const ConfigRow = "cockpit/CONFIG"

// configErrorMax is how much of the error the panel prints; the brief has all of it.
const configErrorMax = 400

// withConfig adds the config panel, first among the faults, while the file doesn't load.
func (b *Board) withConfig(ps []Problem) []Problem {
	if b.Config.Error == "" {
		return ps
	}
	body := strings.Join(strings.Fields(b.Config.Error), " ")
	if r := []rune(body); len(r) > configErrorMax {
		body = string(r[:configErrorMax]) + "…"
	}
	since := *b.Config.FailedAt
	ps = append([]Problem{{
		Row: ConfigRow, Name: "CONFIG", Group: "cockpit", State: FAULT,
		Head:  "checks.yaml didn't load, so the board is running the last good checks.",
		Body:  body,
		Since: since, At: since,
		Checks: []string{}, Rows: []string{ConfigRow},
		// A different error is a different problem: it brings a dismissed panel back.
		mark: b.Config.Error,
	}}, ps...)
	sortProblems(ps)
	return ps
}

// ConfigPanelRow stands in for the config panel's row, for the brief.
func (b Board) ConfigPanelRow() (Row, bool) {
	if b.Config.Error == "" {
		return Row{}, false
	}
	return Row{
		ID: ConfigRow, Group: "cockpit", Name: "CONFIG", State: FAULT, Since: *b.Config.FailedAt,
		Kind: "config", Target: "checks.yaml", Machine: Self, Units: []string{"cockpit"},
		About: "whether checks.yaml loads", Detail: b.Config.Error,
		Dismissed: slices.ContainsFunc(b.Dismissed, func(p Problem) bool { return p.Row == ConfigRow }),
	}, true
}
