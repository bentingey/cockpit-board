package engine

import (
	"time"

	"cockpit/api/internal/config"
)

// Maintenance is planned work the owner or an agent announced: for each target, a row ID or a
// machine, when it ends. While it runs, a covered check's FAULT or UNKNOWN is no
// problem. HOLD is never covered: it is passing, and it pages nobody.
type Maintenance map[string]time.Time

// until is when the last window over any of these targets ends, or nil if none is open.
func (m Maintenance) until(now time.Time, targets ...string) *time.Time {
	var out *time.Time
	for _, t := range targets {
		if end, ok := m[t]; ok && now.Before(end) && (out == nil || end.After(*out)) {
			end = end.UTC()
			out = &end
		}
	}
	return out
}

// Maintain applies the open windows to the board, before history and alerts read it.
// A row whose every problem is covered keeps its real state, is marked, and leaves the
// roll-up the way OFF does. A row with a problem that isn't covered is judged on what is
// left. The covered panels move to b.Maintenance. Call it once, before Dismiss.
func (b *Board) Maintain(m Maintenance) {
	now := b.GeneratedAt
	var rows, covered []Row
	ends := map[string]time.Time{} // row -> when its last covering window ends
	for gi := range b.Groups {
		for ri := range b.Groups[gi].Rows {
			r := &b.Groups[gi].Rows[ri]
			var masked, rest []Row
			for _, p := range partsOf(*r) {
				var end *time.Time
				if !p.Off && (p.State == FAULT || p.State == UNKNOWN) {
					end = m.until(now, r.ID, p.Machine)
				}
				if end == nil {
					rest = append(rest, p)
					continue
				}
				p.Maintenance = end
				if r.Parts != nil {
					for i := range r.Parts {
						if r.Parts[i].ID == p.ID {
							r.Parts[i].Maintenance = end
						}
					}
				}
				masked = append(masked, p)
				if end.After(ends[r.ID]) {
					ends[r.ID] = *end
				}
			}
			if len(masked) > 0 {
				// The covered checks alone, for the quiet panel.
				only := unmarked([]Row{*r})[0]
				if r.Parts != nil {
					only = rollUp(config.Row{ID: r.ID, Group: r.Group, Name: r.Name, Where: r.Where, Action: r.Action}, unmarked(masked))
					only.Since = r.Since
				}
				covered = append(covered, only)
				if r.Parts == nil {
					r.Maintenance = masked[0].Maintenance
				} else if len(failing(Row{Parts: rest})) == 0 {
					end := ends[r.ID]
					r.Maintenance = &end
				} else {
					left := rollUp(config.Row{ID: r.ID, Group: r.Group, Name: r.Name, Where: r.Where, Action: r.Action}, rest)
					left.Parts, left.Since, left.Strip = r.Parts, r.Since, r.Strip
					*r = left
				}
			}
			rows = append(rows, *r)
		}
	}
	if len(covered) == 0 {
		return
	}
	b.Problems = b.withSwitch(b.withConfig(problems(rows, now)))
	b.Maintenance = problems(covered, now)
	for i := range b.Maintenance {
		p := &b.Maintenance[i]
		for _, id := range p.Rows {
			if end := ends[id]; p.Until == nil || end.After(*p.Until) {
				p.Until = &end
			}
		}
	}
	b.Backups = backups(rows)
	b.rollGroups()
}

// unmarked copies the covered checks without their mark, so they describe as problems.
func unmarked(parts []Row) []Row {
	out := make([]Row, len(parts))
	for i, p := range parts {
		p.Maintenance = nil
		out[i] = p
	}
	return out
}
