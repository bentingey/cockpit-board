package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func capture(t *testing.T, f func() error) (string, error) {
	t.Helper()
	r, w, _ := os.Pipe()
	old := os.Stdout
	os.Stdout = w
	err := f()
	w.Close()
	os.Stdout = old
	var b bytes.Buffer
	io.Copy(&b, r)
	return strings.TrimSpace(b.String()), err
}

func TestLastLog(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "backup.log")
	os.WriteFile(path, []byte(`2024-09-29 03:00:01 starting
2024-09-29 03:41:10 === backup run OK ===
2024-09-30 03:00:02 starting
2024-09-30 03:12:55 === backup run OK ===
2024-09-30 03:12:56 some trailing noise
`), 0o644)

	got, err := capture(t, func() error { return lastLog([]string{path, "=== backup run OK ==="}) })
	want := time.Date(2024, 9, 30, 3, 12, 55, 0, time.Local).Format(time.RFC3339)
	if err != nil || got != want {
		t.Errorf("got %q %v, want %q", got, err, want)
	}

	got, err = capture(t, func() error { return lastLog([]string{path, "all records already current|DNS updated"}) })
	if err == nil || got != "" {
		t.Errorf("no match: got %q %v, want an error and no output", got, err)
	}
}

// A job that has failed for long enough keeps its last success on the board, so it ages
// into a fault instead of dropping out as UNKNOWN.
func TestLastLogKeepsTheLastSuccess(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := t.TempDir()
	path := filepath.Join(dir, "job.log")
	write := func(p, text string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	at := func(day int) string { return time.Date(2024, 9, day, 3, 0, 0, 0, time.Local).Format(time.RFC3339) }
	is := func(name string, args []string, want string) {
		t.Helper()
		got, err := capture(t, func() error { return lastLog(args) })
		if got != want || (want == "") != (err != nil) {
			t.Errorf("%s: got %q %v, want %q", name, got, err, want)
		}
	}
	args := []string{path, "run OK"}
	failures := strings.Repeat("2024-09-30 03:00:00 run FAILED, again and again\n", 100_000) // over 4 MB

	write(path, "2024-09-01 03:00:00 run OK\n"+failures)
	is("beyond 4 MB on the first look", args, at(1))
	write(path, "2024-09-02 03:00:00 run OK\n")
	is("a newer success", args, at(2))
	write(path, "2024-09-02 03:00:00 run OK\n"+failures)
	is("pushed out of the last 4 MB", args, at(2))
	write(path, "2024-09-30 03:00:00 run FAILED\n")
	is("rotated away", args, at(2))
	os.Remove(path)
	is("log gone", args, at(2))
	write(path, "2024-09-03 03:00:00 run OK\n"+strings.Repeat("x", 3<<20)+"\n")
	is("a line over 1 MB", args, at(3))

	// Rotated before the first look.
	other := filepath.Join(dir, "other.log")
	write(other, "2024-09-30 03:00:00 run FAILED\n")
	write(other+".1", "2024-09-04 03:00:00 run OK\n")
	is("only in FILE.1", []string{other, "run OK"}, at(4))
	is("never succeeded", []string{other, "no such line"}, "")
}

func TestCollect(t *testing.T) {
	facts, notes, _ := collect(map[string]string{
		"plain":    "echo active",
		"first":    "printf '\\n  64%%  \\nsecond\\n'",
		"inactive": "echo inactive; exit 3", // systemctl is-active's way of saying no
		"empty":    "true",
		"failed":   "exit 1",
		"helper":   `echo "$COCKPIT_PUSH"`,
	}, "/opt/cockpit-push")
	want := map[string]string{"plain": "active", "first": "64%", "inactive": "inactive", "helper": "/opt/cockpit-push"}
	if len(facts) != len(want) {
		t.Errorf("got %v, want %v", facts, want)
	}
	for k, v := range want {
		if facts[k] != v {
			t.Errorf("%s = %q, want %q", k, facts[k], v)
		}
	}
	if len(notes) != 1 || notes["first"] != "second" {
		t.Errorf("notes = %v, want only first: second", notes)
	}
}

func TestMissedWeekdayRuns(t *testing.T) {
	zone := time.FixedZone("X", 2*3600)
	at := func(day, hh, mm int) time.Time { return time.Date(2026, 10, day, hh, mm, 0, 0, zone) }
	fri := at(2, 9, 2) // Friday's run finished cleanly
	for _, c := range []struct {
		name string
		now  time.Time
		want int
	}{
		{"friday evening", at(2, 13, 0), 0},
		{"sunday", at(4, 10, 51), 0},
		{"monday, not due yet", at(5, 9, 15), 0},
		{"monday, past the grace", at(5, 9, 31), 1},
		{"wednesday, three missed", at(7, 11, 0), 3},
	} {
		if got := missedWeekdayRuns(fri, c.now, 9, 0); got != c.want {
			t.Errorf("%s: %d missed, want %d", c.name, got, c.want)
		}
	}
}

func TestFailedUnitsSkipsAppLaunches(t *testing.T) {
	out := []byte(`app-org.example.editor@1f2e3d4c5b6a.service loaded failed failed Editor
pull-copy.service loaded failed failed Pull a read-only copy
run-u12.service loaded failed failed /usr/bin/false
backup-sync.timer loaded failed failed Backup sync
`)
	got := strings.Join(failedUnits(out), " ")
	if want := "pull-copy run-u12 backup-sync.timer"; got != want {
		t.Errorf("failedUnits = %q, want %q", got, want)
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestIgnoredGlob(t *testing.T) {
	pats := []string{"fwupd-refresh", "myapp-*-test"}
	for n, want := range map[string]bool{"fwupd-refresh": true, "myapp-voice-test": true, "myapp": false, "backup-sync": false} {
		if got := ignored(pats, n); got != want {
			t.Errorf("ignored(%q) = %v, want %v", n, got, want)
		}
	}
}

// server's push carries the secret from its credential; a named credential that is missing stops the push;
// a config without one sends no header.
func TestPushSecretHeader(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "cockpit-push-secret"), []byte("s3cret\n"), 0o600)
	t.Setenv("CREDENTIALS_DIRECTORY", dir)
	c := &config{URL: "https://cockpit.example/api/push", SecretCredential: "cockpit-push-secret"}
	req, err := pushRequest(context.Background(), c, []byte("{}"))
	if err != nil || req.Header.Get("X-Cockpit-Push-Secret") != "s3cret" {
		t.Fatalf("with the credential: %v %v", err, req)
	}
	c.SecretCredential = "missing"
	if _, err := pushRequest(context.Background(), c, []byte("{}")); err == nil {
		t.Error("a missing credential was not an error")
	}
	c.SecretCredential = ""
	req, err = pushRequest(context.Background(), c, []byte("{}"))
	if err != nil || req.Header.Get("X-Cockpit-Push-Secret") != "" {
		t.Errorf("without a credential: %v %v", err, req.Header)
	}
}

func TestUpdatesGetALongerTimeout(t *testing.T) {
	files, err := filepath.Glob("hosts/*.yaml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no host configs: %v", err)
	}
	seen := 0
	for _, f := range files {
		c, err := loadConfig(f)
		if err != nil {
			t.Fatal(err)
		}
		for key, command := range c.Facts {
			want := commandTimeout
			if key == "updates.pending" || key == "updates.security" || key == "updates.reboot" {
				want = updatesTimeout
				seen++
			}
			if got := timeoutFor(command); got != want {
				t.Errorf("%s %s: timeout %s, want %s", f, key, got, want)
			}
		}
	}
	if seen == 0 {
		t.Error("no host config pushes an updates fact")
	}
}
