// Package engine runs the checks and keeps each one's current state.
package engine

import "time"

// State is one of the board's four states. UNKNOWN is first-class: it means the
// cockpit has no fresh answer, and it must never be mistaken for GO.
type State string

const (
	GO      State = "GO"      // the check passed
	HOLD    State = "HOLD"    // passing, but trending wrong
	FAULT   State = "FAULT"   // the check failed
	UNKNOWN State = "UNKNOWN" // never asked, stopped being asked, or deliberately off
)

// severity orders states for roll-ups: a group shows its worst row. UNKNOWN ranks
// above HOLD because HOLD is a known, passing state and UNKNOWN might be anything.
func (s State) severity() int {
	switch s {
	case GO:
		return 0
	case HOLD:
		return 1
	case UNKNOWN:
		return 2
	case FAULT:
		return 3
	}
	return 2
}

// Result is what one run of one check found.
type Result struct {
	State     State
	Value     string        // the board's value slot: "12", "64%", "6d"
	Detail    string        // why, in a line: "connection refused", "no push from nas"
	Note      string        // facts only: the machine's own note, also at the end of Detail
	CheckedAt time.Time     // when the answer came in
	Latency   time.Duration // pull checks only
	Off       bool          // an optional check whose target is off, or a sleeping machine's
	Asleep    bool          // off because its machine is asleep (a desktop at night)
	Measure   *float64      // the number the thresholds judged: seconds for a duration
	List      []string      // facts only: the machine's lines for the detail view
	Players   *Players      // minecraft only: who the server says is online
}

// Players is what a Minecraft server's list ping reported. Names is only a sample: the
// server may send fewer names than Online.
type Players struct {
	Online int      `json:"online"`
	Max    int      `json:"max"`
	Names  []string `json:"names"`
}
