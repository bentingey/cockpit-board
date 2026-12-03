package main

import (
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
