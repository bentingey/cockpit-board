package engine

import (
	"math"
	"testing"
	"time"
)

// ParseFloat reads "nan" and "inf"; every comparison with NaN is false, so the check
// would read GO. Such a value must be unreadable, as gauges already treat it.
func TestMeasureRefusesNaNAndInf(t *testing.T) {
	now := time.Now()
	for _, v := range []any{"nan", "NaN", "inf", "-Inf", "+inf%", math.NaN(), math.Inf(1)} {
		for _, dur := range []bool{false, true} {
			if _, _, err := measure(v, dur, false, now); err == nil {
				t.Errorf("measure(%v, duration=%v) accepted it", v, dur)
			}
		}
	}
	if n, _, err := measure("42%", false, false, now); err != nil || n != 42 {
		t.Errorf("measure(42%%) = %v, %v", n, err)
	}
}
