package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// standInLaunchctl puts a launchctl on PATH. The system domain always answers; the GUI
// session's answers only when gui is its output, and otherwise fails as it does on a Mac
// just after boot, before anyone has logged in.
func standInLaunchctl(t *testing.T, gui string) {
	t.Helper()
	script := `#!/bin/sh
case "$2" in
system) printf '\t 412 - \tcom.example.minecraft\n' ;;
*) `
	if gui == "" {
		script += `echo 'Bad request. Could not find domain for user gui: 501' >&2; exit 125 ;;`
	} else {
		script += "printf '" + gui + "' ;;"
	}
	script += "\nesac\n"
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "launchctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// Without a GUI session the installed agents stay on the list, as down.
func TestLaunchdJobsKeepsUnlistedAgents(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	agents := filepath.Join(home, "Library/LaunchAgents")
	if err := os.MkdirAll(agents, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"com.vendor.hostwatch.plist", "com.example.notify.plist", "com.apple.other.plist"} {
		if err := os.WriteFile(filepath.Join(agents, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name, gui string
		want      map[string]string
	}{
		{"no GUI session", "", map[string]string{"minecraft": "up", "vendor-hostwatch": "down", "notify": "down"}},
		{"one booted out", `\t 0 0 \tcom.vendor.hostwatch\n`, map[string]string{"minecraft": "up", "vendor-hostwatch": "ok", "notify": "down"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			standInLaunchctl(t, c.gui)
			jobs, err := launchdJobs()
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]string{}
			for _, u := range jobs {
				got[u.name] = u.state
			}
			if len(jobs) != len(c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
			for name, state := range c.want {
				if got[name] != state {
					t.Errorf("%s = %q, want %q", name, got[name], state)
				}
			}
		})
	}
}

// --label wins over $COCKPIT_LAUNCHD_LABELS, which wins over the build's list; a bad one is refused.
func TestLabelArgs(t *testing.T) {
	saved := launchdLabels
	t.Cleanup(func() { launchdLabels = saved })
	t.Setenv(launchdLabelsEnv, "org.env.")
	rest, err := labelArgs([]string{"--ignore", "x", "--label", "com.vendor.=vendor-", "--label", "com.example."})
	if err != nil || len(rest) != 2 || rest[0] != "--ignore" {
		t.Fatalf("rest %v, err %v", rest, err)
	}
	if name, ok := launchdName("com.vendor.hostwatch"); !ok || name != "vendor-hostwatch" {
		t.Errorf("vendor: %q %v", name, ok)
	}
	if _, ok := launchdName("org.env.x"); ok {
		t.Error("the environment's label was used over --label")
	}
	launchdLabels = saved
	if _, err := labelArgs(nil); err != nil {
		t.Fatal(err)
	}
	if name, ok := launchdName("org.env.x"); !ok || name != "x" {
		t.Errorf("env: %q %v", name, ok)
	}
	if _, err := labelArgs([]string{"--label", "=x"}); err == nil {
		t.Error("an empty prefix was taken")
	}
}

// With no labels named a Mac can't list its jobs: units and failed must fail, not print 0.
func TestLaunchdJobsWithoutLabels(t *testing.T) {
	saved := launchdLabels
	t.Cleanup(func() { launchdLabels = saved })
	launchdLabels = nil
	if _, err := launchdJobs(); err == nil || !strings.Contains(err.Error(), "launchd_labels") {
		t.Errorf("err = %v", err)
	}
}

// push.yaml's launchd_labels must parse.
func TestConfigLaunchdLabels(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		labels string
		ok     bool
	}{{`["com.example.", "com.vendor.=vendor-"]`, true}, {`["=vendor-"]`, false}} {
		path := filepath.Join(dir, "push.yaml")
		yaml := "url: https://cockpit.example.com/api/push\ninterval: 1m\nlaunchd_labels: " + c.labels + "\nfacts:\n  a: echo 1\n"
		if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := checkConfig(path); (err == nil) != c.ok {
			t.Errorf("%s: err %v", c.labels, err)
		}
	}
}
