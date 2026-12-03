package main

import (
	"io"
	"os"
	"regexp"
	"strings"
	"testing"
)

// stderrOf returns what f writes to stderr.
func stderrOf(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = old }()
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	f()
	w.Close()
	return <-done
}

// A fact that is off because its file isn't there logs nothing; any other empty fact is
// logged once, with the time.
func TestCollectLog(t *testing.T) {
	b := newBox(t)
	t.Setenv("HOME", b.home)
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("COCKPIT_PUSH_TEST_MAIN", "1")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var facts map[string]string
	log := stderrOf(t, func() {
		cmds := map[string]string{"broken": "$COCKPIT_PUSH last-log /nowhere x"}
		for k, v := range offWhenMissing {
			cmds[k] = v
		}
		facts, _, _ = collect(cmds, self)
	})
	if len(facts) != 0 {
		t.Errorf("facts = %v, want none", facts)
	}
	line := regexp.MustCompile(`^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d broken: no value \(exit status 1\) cockpit-push: .*\n$`)
	if !line.MatchString(log) || strings.Count(log, "\n") != 1 {
		t.Errorf("log = %q, want one dated line, for broken", log)
	}
}
