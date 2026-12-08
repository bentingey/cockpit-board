package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Golden tests: each file in testdata/ is hand-written in the shape each tool prints, so a
// parser that misreads the format fails here instead of showing as a calm row. When an OS
// changes its output, update the file to the new shape and read the diff.
func golden(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestGoldenDnfLinux(t *testing.T) {
	if got := countDnfPackages(string(golden(t, "dnf-check-update.linux.txt"))); got != 5 {
		t.Errorf("dnf packages = %d, want 5", got)
	}
}

func TestGoldenKernelLinux(t *testing.T) {
	last := string(golden(t, "rpm-last-kernel-core.linux.txt"))
	running := strings.TrimSpace(string(golden(t, "uname-r.linux.txt")))
	if got := kernelReboot(last, running); got != "" {
		t.Errorf("running the newest kernel, got reboot note %q", got)
	}
	if got := kernelReboot(last, "7.2.14-200.fc44.x86_64"); got != "kernel 7.2.15 installed, 7.2.14 running" {
		t.Errorf("older kernel running: %q", got)
	}
}

func TestGoldenAptCheck(t *testing.T) {
	for file, want := range map[string][2]int{"apt-check.server-a.txt": {12, 0}, "apt-check.server-b.txt": {7, 2}} {
		all, sec, ok := parseAptCheck(string(golden(t, file)))
		if !ok || all != want[0] || sec != want[1] {
			t.Errorf("%s = %d;%d ok=%v, want %v", file, all, sec, ok, want)
		}
	}
}

func TestGoldenMacUpdates(t *testing.T) {
	// The only update waiting on the Mac is a major macOS: not a backlog.
	if got, err := macUpdates(golden(t, "softwareupdate.mac.json")); err != nil || len(got) != 0 {
		t.Errorf("major upgrade counted: %v %v", got, err)
	}
}

func TestGoldenLaunchdMac(t *testing.T) {
	got := map[string]string{}
	for _, u := range launchdUnits(golden(t, "launchctl-print-system.mac.txt")) {
		got[u.name] = u.state
	}
	want := map[string]string{
		"ddns": "ok", "backup-cold": "waiting", "minecraft": "up", "minecraft-lobby": "up", "webmap": "up",
		"cockpit-push": "ok",
	}
	for name, state := range want {
		if got[name] != state {
			t.Errorf("%s = %q, want %q", name, got[name], state)
		}
	}
	if len(got) != 6 {
		t.Errorf("%d com.example jobs, want 6: %v", len(got), got)
	}
	for name := range got {
		if strings.HasPrefix(name, "apple") {
			t.Errorf("a job not the owner's was listed: %s", name)
		}
	}
}

func TestGoldenSystemctlShowUser(t *testing.T) {
	home := "/home/owner"
	dirs := []string{filepath.Join(home, ".config/systemd/user") + "/"}
	got := map[string]string{}
	for _, u := range fromShow(golden(t, "systemctl-show-user.linux.txt"), dirs) {
		got[u.name] = u.state
	}
	if got["nightly-cleanup"] != "idle" {
		t.Errorf("nightly-cleanup = %q, want idle (a one-shot with no timer)", got["nightly-cleanup"])
	}
	for name := range got {
		if strings.HasPrefix(name, "app-") || name == "at-spi-dbus-bus" {
			t.Errorf("a package unit was listed: %s", name)
		}
	}
}

func TestGoldenFailedUnits(t *testing.T) {
	// systemctl --failed prints nothing when nothing failed; the other lines are the
	// shapes it prints for a unit, a desktop app's scope and a one-off command.
	if got := failedUnits(golden(t, "systemctl-failed.linux.txt")); len(got) != 0 {
		t.Errorf("nothing failed, got %v", got)
	}
	out := "backup-sync.service loaded failed failed Backup sync\n" +
		"app-editor@1234.service loaded failed failed Editor\n" +
		"run-u17.service loaded failed failed run-u17.service\n"
	got := failedUnits([]byte(out))
	if len(got) != 2 || got[0] != "backup-sync" || got[1] != "run-u17" {
		t.Errorf("failedUnits = %v", got)
	}
}
