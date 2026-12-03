package history

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"cockpit/api/internal/engine"
)

// Every field of a push survives a restart, and a push that has already arrived isn't
// overwritten by the saved one.
func TestRestorePushes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cockpit.db")
	h, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	before := engine.NewFactStore()
	before.OnReplace(func(from string, p engine.Push, f map[string]engine.Fact) {
		if err := h.SavePush(from, p, f); err != nil {
			t.Fatal(err)
		}
	})
	if err := before.Replace("box", map[string]any{"s": "ok", "n": 4.5, "b": true},
		map[string]string{"s": "a note"}, map[string][]string{"s": {"one", "two"}}, at, 90*time.Second); err != nil {
		t.Fatal(err)
	}
	h.Close()

	h, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	after := engine.NewFactStore()
	if err := h.RestorePushes(after); err != nil {
		t.Fatal(err)
	}
	p, ok := after.LastPush("box")
	if !ok || !p.At.Equal(at) || p.Interval != 90*time.Second {
		t.Errorf("push %+v %v", p, ok)
	}
	for _, key := range []string{"s", "n", "b"} {
		want, _ := before.Get("box", key)
		got, ok := after.Get("box", key)
		if !ok || !got.At.Equal(want.At) {
			t.Errorf("%s: at %s %v, want %s", key, got.At, ok, want.At)
		}
		got.At, want.At = time.Time{}, time.Time{}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, want %+v", key, got, want)
		}
	}

	live := engine.NewFactStore()
	if err := live.Replace("box", map[string]any{"s": "newer"}, nil, nil, at.Add(time.Hour), time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := h.RestorePushes(live); err != nil {
		t.Fatal(err)
	}
	if f, _ := live.Get("box", "s"); f.Value != "newer" {
		t.Errorf("a live push was overwritten: %+v", f)
	}
}

func TestResultsRoundTrip(t *testing.T) {
	h, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	at := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	n := 4.0
	want := engine.Saved{Check: "g/A", Def: "d", Since: at.Add(-time.Hour), Result: engine.Result{State: engine.HOLD,
		Value: "4", Detail: "x", Note: "n", CheckedAt: at, Latency: time.Second, Off: true, Asleep: true, Measure: &n,
		List: []string{"l"}, Players: &engine.Players{Online: 1, Max: 10, Names: []string{"a"}}}}
	for _, s := range []engine.Saved{{Check: "g/A"}, want} { // the later one wins
		if err := h.SaveResult(s); err != nil {
			t.Fatal(err)
		}
	}
	got, err := h.Results()
	if err != nil || len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Errorf("%+v %v", got, err)
	}
}
