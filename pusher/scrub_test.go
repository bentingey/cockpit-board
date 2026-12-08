package main

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func scrubOutput(started, status, errs string) string {
	return "UUID:             d6a1\nScrub started:    " + started + "\nStatus:           " + status +
		"\nDuration:         0:02:47\nTotal to scrub:   1.21TiB\nError summary:    " + errs + "\n"
}

func TestScrubStatusTime(t *testing.T) {
	got, problem := scrubStatus(scrubOutput("Mon Nov  9 07:36:44 2026", "finished", "no errors found"))
	want := time.Date(2026, 11, 9, 7, 39, 31, 0, time.Local)
	if problem != "" || !got.Equal(want) {
		t.Errorf("got %v %q, want %v", got, problem, want)
	}
}

// A saved scrub stamp later than now (written while the clock was ahead) is dropped, so the
// disk does not read as freshly scrubbed (code review 2026-12-07, finding 12).
func TestScrubDropsAFutureStamp(t *testing.T) {
	const out = "UUID: d6a1\nScrub started:    Mon Nov  9 07:36:44 2026\nStatus:           finished\nDuration:         0:02:47\nError summary:    no errors found\n"
	finished, _ := scrubStatus(out)
	future := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	for _, c := range []struct {
		why, status, saved, want string
	}{
		{"a future stamp, a readable status", out, future, finished.UTC().Format(time.RFC3339)},
		{"a future stamp, no status", "", future, "1970-01-01T00:00:00Z"},
		{"a past stamp, no status", "", "2026-10-01T00:00:00Z", "2026-10-01T00:00:00Z"},
	} {
		dir := t.TempDir()
		script := "#!/bin/sh\nexit 1\n"
		if c.status != "" {
			script = "#!/bin/sh\nprintf '%s' '" + c.status + "'\n"
		}
		os.WriteFile(filepath.Join(dir, "sudo"), []byte(script), 0o755)
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		t.Setenv("XDG_STATE_HOME", t.TempDir())
		state, _ := stateDir()
		os.WriteFile(filepath.Join(state, "scrub-ok."+url.PathEscape("/")), []byte(c.saved+"\n"), 0o644)
		got, err := capture(t, func() error { return scrub([]string{"last-ok", "/"}) })
		if first, _, _ := strings.Cut(got, "\n"); err != nil || first != c.want {
			t.Errorf("%s: got %q %v, want %s", c.why, got, err, c.want)
		}
	}
}
