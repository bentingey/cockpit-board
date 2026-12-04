package main

import (
	"errors"
	"os/exec"
	"path/filepath"
	"testing"
)

// strict passes on a clean run, turns a failed one into "exit N" and its error, and leaves
// out a program that isn't installed.
func TestStrict(t *testing.T) {
	for _, c := range []struct {
		name, body, value, note string
		code                    int // the helper's own exit status
	}{
		{"clean", "echo 0", "0", "", 0},
		{"clean with names", "printf '2\\na, b\\n'", "2", "a, b", 0},
		{"fails after a count", "echo 0; echo 'permission denied' >&2; exit 1", "exit 1", "permission denied", 0},
		{"fails with no error output", "printf '3\\nx\\n'; exit 2", "exit 2", "3", 0},
		{"fails silently", "exit 4", "exit 4", "no output", 0},
		{"killed", "echo 0; kill -9 $$", "exit -1", "0", 0},
		{"its own program missing", "exit 127", "", "", exitAbsent},
		{"not executable inside", "exit 126", "", "", exitAbsent},
		{"127 with output is a failure", "echo 0; exit 127", "exit 127", "0", 0},
	} {
		b := newBox(t)
		b.pusher()
		b.tool("prog", c.body)
		value, note, code := b.strict(filepath.Join(b.home, "bin", "prog"))
		if value != c.value || note != c.note || code != c.code {
			t.Errorf("%s: %q %q exit %d, want %q %q exit %d", c.name, value, note, code, c.value, c.note, c.code)
		}
	}
	b := newBox(t)
	b.pusher()
	if value, _, code := b.strict(filepath.Join(b.home, "bin", "absent")); value != "" || code != exitAbsent {
		t.Errorf("a program not installed: %q exit %d, want nothing and exit %d", value, code, exitAbsent)
	}
}

func (b *box) strict(prog string) (value, note string, code int) {
	b.t.Helper()
	cmd := exec.Command("/bin/sh", "-c", `"$COCKPIT_PUSH" strict "$0"`, prog)
	cmd.Env = append([]string{"PATH=" + filepath.Join(b.home, "bin") + ":/usr/bin:/bin", "HOME=" + b.home}, b.env...)
	out, err := cmd.Output()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		b.t.Fatal(err)
	}
	value, note, _ = firstLines(out)
	return value, note, code
}
