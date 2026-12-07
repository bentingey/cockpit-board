package history

import "testing"

// A NaN sample would break the board's JSON and the charts: it is not a number to chart.
func TestNumberRefusesNaNAndInf(t *testing.T) {
	for _, v := range []string{"nan", "NaN", "inf", "-Inf", "+Inf%"} {
		if _, ok := number(v); ok {
			t.Errorf("number(%q) accepted it", v)
		}
	}
	if n, ok := number("64%"); !ok || n != 64 {
		t.Errorf("number(64%%) = %v, %v", n, ok)
	}
}
