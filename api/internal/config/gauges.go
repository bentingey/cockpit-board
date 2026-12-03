package config

import (
	"errors"
	"fmt"
	"math"
	"slices"
)

// GaugeUnits are what a gauge's reading may be in: a share, degrees Celsius, or a bare
// number (load).
var GaugeUnits = []string{"%", "C", ""}

// Gauge is one reading a machine's row draws as a small meter (docs/design.md, "Defining a
// check"). It is information only: no gauge changes a row's state or pages.
type Gauge struct {
	Name string // what the board calls it: "CPU temp"
	From string // the machine that pushes it
	Fact string // the fact key; its value is a number, with the unit or without
	Unit string // one of GaugeUnits
	// High and Critical are where the bands start: below High is normal. Max is the meter's
	// full length.
	High, Critical, Max float64
}

type rawGauge struct {
	Name     string   `yaml:"name"`
	From     string   `yaml:"from"`
	Fact     string   `yaml:"fact"`
	Unit     string   `yaml:"unit"`
	High     *float64 `yaml:"high"`
	Critical *float64 `yaml:"critical"`
	Max      *float64 `yaml:"max"`
}

func gauges(raw []rawGauge) ([]Gauge, error) {
	var out []Gauge
	seen := map[string]bool{}
	for i, r := range raw {
		label := r.Name
		if label == "" {
			label = fmt.Sprintf("#%d", i+1)
		}
		g, err := r.gauge()
		if err == nil && seen[g.Name] {
			err = errors.New("duplicate")
		}
		if err != nil {
			return nil, fmt.Errorf("gauge %s: %w", label, err)
		}
		seen[g.Name] = true
		out = append(out, g)
	}
	return out, nil
}

func (r rawGauge) gauge() (Gauge, error) {
	if r.Name == "" || r.From == "" || r.Fact == "" {
		return Gauge{}, errors.New("needs name, from and fact")
	}
	if !slices.Contains(GaugeUnits, r.Unit) {
		return Gauge{}, fmt.Errorf(`unit %q: want %%, C or none`, r.Unit)
	}
	if r.High == nil || r.Critical == nil || r.Max == nil {
		return Gauge{}, errors.New("needs high, critical and max")
	}
	for _, v := range []float64{*r.High, *r.Critical, *r.Max} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return Gauge{}, errors.New("high, critical and max must be numbers")
		}
	}
	if !(0 < *r.High && *r.High < *r.Critical && *r.Critical <= *r.Max) {
		return Gauge{}, errors.New("want 0 < high < critical <= max")
	}
	return Gauge{Name: r.Name, From: r.From, Fact: r.Fact, Unit: r.Unit, High: *r.High, Critical: *r.Critical, Max: *r.Max}, nil
}
