package main

// The shell commands in hosts/*.yaml, run against stand-ins: fake tools first on PATH, a
// temporary HOME, and hard-coded paths moved under it.

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type box struct {
	t     *testing.T
	home  string
	paths []string // old, new pairs rewritten into the command
	env   []string
}

func newBox(t *testing.T) *box {
	b := &box{t: t, home: t.TempDir()}
	// sudo -n [/path/]tool args: the stand-in named tool.
	b.tool("sudo", `[ "$1" = -n ] && shift; c=${1##*/}; shift; exec "$c" "$@"`)
	return b
}

// pusher points $COCKPIT_PUSH at this test binary acting as cockpit-push (TestMain).
func (b *box) pusher() {
	self, err := os.Executable()
	if err != nil {
		b.t.Fatal(err)
	}
	b.env = append(b.env, "COCKPIT_PUSH="+self, "COCKPIT_PUSH_TEST_MAIN=1")
}

// tool puts a stand-in shell script on the box's PATH.
func (b *box) tool(name, body string) {
	b.write("bin/"+name, "#!/bin/sh\n"+body+"\n")
	if err := os.Chmod(filepath.Join(b.home, "bin", name), 0o755); err != nil {
		b.t.Fatal(err)
	}
}

// write puts a file under the box's home and returns its path.
func (b *box) write(name, text string) string {
	b.t.Helper()
	p := filepath.Join(b.home, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		b.t.Fatal(err)
	}
	return p
}

// aged sets a file's modification time to ago in the past.
func (b *box) aged(path string, ago time.Duration) {
	b.t.Helper()
	at := time.Now().Add(-ago)
	if err := os.Chtimes(path, at, at); err != nil {
		b.t.Fatal(err)
	}
}

// saved lists the pusher's state files matching pattern, leaving out the locks.
func (b *box) saved(pattern string) []string {
	b.t.Helper()
	all, err := filepath.Glob(filepath.Join(b.home, ".local", "state", "cockpit-push", pattern))
	if err != nil {
		b.t.Fatal(err)
	}
	return slices.DeleteFunc(all, func(p string) bool { return strings.HasSuffix(p, ".lock") })
}

// forget drops the cached readings, so the next fact reads afresh.
func (b *box) forget() {
	b.t.Helper()
	for _, p := range b.saved("scrub-status.*") {
		if err := os.Remove(p); err != nil {
			b.t.Fatal(err)
		}
	}
}

// fact runs host's command for key as the pusher does and returns what it would send.
// An empty value means the fact is left out.
func (b *box) fact(host, key string) (value, note string) {
	b.t.Helper()
	cfg, err := loadConfig("hosts/" + host + ".yaml")
	if err != nil {
		b.t.Fatal(err)
	}
	command, ok := cfg.Facts[key]
	if !ok {
		b.t.Fatalf("%s sends no fact %s", host, key)
	}
	command = strings.NewReplacer(b.paths...).Replace(command)
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Env = append([]string{"PATH=" + filepath.Join(b.home, "bin") + ":/usr/bin:/bin", "HOME=" + b.home}, b.env...)
	out, _ := cmd.Output()
	value, note, _ = firstLines(out)
	return value, note
}

// is checks the value of a fact; "" means it must be left out.
func (b *box) is(host, key, want string) {
	b.t.Helper()
	if got, note := b.fact(host, key); got != want {
		b.t.Errorf("%s %s = %q (%q), want %q", host, key, got, note, want)
	}
}
