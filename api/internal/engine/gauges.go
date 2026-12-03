package engine

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"cockpit/api/internal/config"
)

// The bands a gauge's reading falls in.
const (
	Normal   = "normal"
	High     = "high"
	Critical = "critical"
)

// Gauge is one meter on a machine's row: a pushed reading and the bands it is read
// against. It never changes the row's state.
type Gauge struct {
	Name     string   `json:"name"`
	Unit     string   `json:"unit"`
	Value    *float64 `json:"value,omitempty"` // missing: there is no fresh reading
	Band     string   `json:"band,omitempty"`  // normal, high or critical; missing with no value
	High     float64  `json:"high"`
	Critical float64  `json:"critical"`
	Max      float64  `json:"max"`
	Note     string   `json:"note,omitempty"` // what the machine says about it: "3.9 of 15.5 GB in use"
	Why      string   `json:"why,omitempty"`  // why there is no value
}

// band is where v falls: a limit itself is already in the band it starts.
func band(v float64, g config.Gauge) string {
	switch {
	case v >= g.Critical:
		return Critical
	case v >= g.High:
		return High
	}
	return Normal
}

// reading parses a pushed gauge value: a number, or a string ending in the gauge's unit.
func reading(value any, unit string) (float64, bool) {
	var v float64
	switch x := value.(type) {
	case float64:
		v = x
	case string:
		s := strings.TrimSpace(x)
		if unit != "" {
			s = strings.TrimSpace(strings.TrimSuffix(s, unit))
		}
		n, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0, false
		}
		v = n
	default:
		return 0, false
	}
	// ParseFloat reads "nan" and "inf", which would break the board's JSON.
	return v, !math.IsNaN(v) && !math.IsInf(v, 0)
}

// gauge is one meter as the board shows it now. A reading that is missing, stale,
// unreadable or from a sleeping machine has no value: never an old one, never a zero.
func gauge(g config.Gauge, store *FactStore, now time.Time, asleep bool) Gauge {
	out := Gauge{Name: g.Name, Unit: g.Unit, High: g.High, Critical: g.Critical, Max: g.Max}
	f, ok := store.Get(g.From, g.Fact)
	switch {
	case asleep:
		out.Why = g.From + " is asleep"
	case !ok && store.fresh(g.From, now):
		out.Why = g.From + " does not send this reading"
	case !ok:
		out.Why = "no push from " + g.From
	case now.Sub(f.At) > StaleAfterPushes*f.Interval:
		out.Why = fmt.Sprintf("stale: last push from %s %s ago", g.From, config.FormatDuration(now.Sub(f.At)))
	default:
		v, ok := reading(f.Value, g.Unit)
		if !ok {
			out.Why = fmt.Sprintf("unreadable value %q", fmt.Sprint(f.Value))
			break
		}
		out.Value, out.Band, out.Note = &v, band(v, g), f.Note
	}
	return out
}
