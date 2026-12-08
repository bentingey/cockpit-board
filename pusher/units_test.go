package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A unit file linked in from a repo is the owner's; a package's unit aliased into the same
// directory is not.
func TestFromShowLinkedUnits(t *testing.T) {
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "user") + "/"
	repo := filepath.Join(tmp, "repo")
	for _, d := range []string{dir, repo} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"own.service", "drain.service", "drain.timer"} {
		path := filepath.Join(dir, f)
		if f != "own.service" {
			if err := os.WriteFile(filepath.Join(repo, f), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(repo, f), path); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Any file under /usr stands in for a package's unit; a masked unit links to /dev/null.
	if err := os.Symlink("/usr/bin/env", filepath.Join(dir, "alias.service")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", filepath.Join(dir, "masked.service")); err != nil {
		t.Fatal(err)
	}
	show := "Id=own.service\nFragmentPath=" + dir + "own.service\nActiveState=active\nSubState=running\nUnitFileState=enabled\n\n" +
		"Id=drain.service\nFragmentPath=" + dir + "drain.service\nActiveState=inactive\nResult=success\nUnitFileState=linked\nExecMainExitTimestamp=@1761400000\n\n" +
		"Id=drain.timer\nFragmentPath=" + dir + "drain.timer\nActiveState=active\nUnitFileState=enabled\n\n" +
		"Id=alias.service\nFragmentPath=" + dir + "alias.service\nActiveState=active\nUnitFileState=enabled\n\n" +
		"Id=masked.service\nFragmentPath=" + dir + "masked.service\nActiveState=inactive\nUnitFileState=masked\n"
	got := map[string]string{}
	for _, u := range fromShow([]byte(show), []string{dir}) {
		got[u.name] = u.state
	}
	want := map[string]string{"own": "up", "drain": "ok"}
	if len(got) != len(want) || got["own"] != want["own"] || got["drain"] != want["drain"] {
		t.Errorf("fromShow = %v, want %v", got, want)
	}
}

func TestLaunchdUnitsNamesVendorAgents(t *testing.T) {
	out := []byte("\tservices = {\n" +
		"\t\t       0      0 \tcom.vendor.hostwatch\n" +
		"\t\t     412      - \tcom.example.minecraft\n" +
		"\t\t       0      1 \tcom.example.ddns\n" +
		"\t\t       0      0 \tcom.apple.Finder\n" +
		"\t}\n")
	got := map[string]string{}
	for _, u := range launchdUnits(out) {
		got[u.name] = u.state
	}
	want := map[string]string{"vendor-hostwatch": "ok", "minecraft": "up", "ddns": "failed"}
	if len(got) != len(want) {
		t.Fatalf("launchdUnits = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
}

func TestJudgeUnitBootOneshot(t *testing.T) {
	never := judgeUnit("boot", map[string]string{"Type": "oneshot", "ActiveState": "inactive", "UnitFileState": "enabled"}, nil, false)
	ran := judgeUnit("boot", map[string]string{"Type": "oneshot", "ActiveState": "inactive", "Result": "success",
		"UnitFileState": "enabled", "ExecMainExitTimestamp": "@1761400000"}, nil, false)
	bad := judgeUnit("boot", map[string]string{"Type": "oneshot", "ActiveState": "failed", "Result": "exit-code", "UnitFileState": "enabled"}, nil, false)
	long := judgeUnit("svc", map[string]string{"Type": "simple", "ActiveState": "inactive", "UnitFileState": "enabled"}, nil, false)
	if never.state != "idle" || ran.state != "ok" || bad.state != "failed" || long.state != "down" {
		t.Errorf("got never=%s ran=%s bad=%s long=%s, want idle ok failed down", never.state, ran.state, bad.state, long.state)
	}
}

func TestDockerCommandSudo(t *testing.T) {
	t.Setenv("COCKPIT_DOCKER", "")
	if got := dockerCommand("ps", "-a").Args; strings.Join(got, " ") != "docker ps -a" {
		t.Errorf("plain: %v", got)
	}
	t.Setenv("COCKPIT_DOCKER", "sudo")
	if got := dockerCommand("ps", "-a").Args; strings.Join(got, " ") != "sudo -n docker ps -a" {
		t.Errorf("sudo: %v", got)
	}
}

// onlyTools makes PATH hold only the given stand-ins, so a real docker or systemctl on the
// machine running the tests is not found.
func onlyTools(t *testing.T, tools map[string]string) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range tools {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
}

// A Docker that is here but fails is an error; no docker, or one that refuses this user
// without COCKPIT_DOCKER=sudo, is no containers (code review 2026-12-07, finding 7).
func TestDockerUnitsFailures(t *testing.T) {
	const inspectOK = `printf '/a\trunning\t2026-12-01T00:00:00Z\t0001-01-01T00:00:00Z\t0\tfalse\n'`
	const ps = `[ "$1" = ps ] && { echo a; echo b; exit 0; }; `
	for _, c := range []struct {
		why    string
		tools  map[string]string
		sudo   bool
		units  int
		failed bool
	}{
		{"no docker", map[string]string{}, false, 0, false},
		{"this user may not ask it", map[string]string{"docker": "echo 'permission denied while trying to connect to the docker API at unix:///var/run/docker.sock' >&2; exit 1"}, false, 0, false},
		{"its daemon is down", map[string]string{"docker": "echo 'Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?' >&2; exit 1"}, false, 0, true},
		{"sudo refuses", map[string]string{"docker": "exit 0", "sudo": "echo 'sudo: a password is required' >&2; exit 1"}, true, 0, true},
		{"denied through sudo", map[string]string{"docker": "exit 0", "sudo": "echo 'permission denied' >&2; exit 1"}, true, 0, true},
		{"one container went between ps and inspect", map[string]string{"docker": ps + inspectOK + "; echo 'Error: No such object: b' >&2; exit 1"}, false, 1, false},
		{"inspect fails", map[string]string{"docker": ps + "echo 'Error response from daemon: boom' >&2; exit 1"}, false, 0, true},
		{"all answer", map[string]string{"docker": ps + inspectOK}, false, 1, false},
	} {
		onlyTools(t, c.tools)
		t.Setenv("COCKPIT_DOCKER", map[bool]string{true: "sudo", false: ""}[c.sudo])
		got, err := dockerUnits()
		if (err != nil) != c.failed || len(got) != c.units {
			t.Errorf("%s: %d units, error %v; want %d units, error %v", c.why, len(got), err, c.units, c.failed)
		}
	}
}

// systemctl failing is an error, except for a missing user manager (a server without linger)
// or no systemctl at all (code review 2026-12-07, finding 7).
func TestSystemdUnitsFailures(t *testing.T) {
	show := `printf 'Id=a.service\nFragmentPath=/etc/systemd/system/a.service\nActiveState=active\nUnitFileState=enabled\n'`
	script := func(listUnits, listFiles, showPart string) string {
		return `[ "$1" = --user ] && shift
case $1 in
list-units) ` + listUnits + ` ;;
list-unit-files) ` + listFiles + ` ;;
show) ` + showPart + ` ;;
esac`
	}
	ok := script("echo 'a.service loaded active running A'", "echo 'a.service enabled enabled'", show)
	for _, c := range []struct {
		why    string
		tools  map[string]string
		user   bool
		units  int
		failed bool
	}{
		{"no systemctl", map[string]string{}, false, 0, false},
		{"system, all answer", map[string]string{"systemctl": ok}, false, 1, false},
		{"no user manager", map[string]string{"systemctl": script("exit 1", "exit 1", "exit 1")}, true, 0, false},
		{"system list-units fails", map[string]string{"systemctl": script("exit 1", "exit 0", show)}, false, 0, true},
		{"user list-unit-files fails", map[string]string{"systemctl": script("echo 'a.service loaded active running A'", "exit 1", show)}, true, 0, true},
		{"show fails", map[string]string{"systemctl": script("echo 'a.service loaded active running A'", "exit 0", "exit 1")}, false, 0, true},
	} {
		onlyTools(t, c.tools)
		got, err := systemdUnits(c.user, t.TempDir())
		if (err != nil) != c.failed || len(got) != c.units {
			t.Errorf("%s: %d units, error %v; want %d units, error %v", c.why, len(got), err, c.units, c.failed)
		}
	}
}

// With Docker down, units still prints the systemd units it read, says what failed in its
// note, and exits with the error (code review 2026-12-07, finding 7).
func TestUnitsPrintsWhatAnsweredAndFails(t *testing.T) {
	onlyTools(t, map[string]string{
		"systemctl": `[ "$1" = --user ] && exit 1
case $1 in
list-units) echo 'a.service loaded active running A' ;;
list-unit-files) echo 'a.service enabled enabled' ;;
show) printf 'Id=a.service\nFragmentPath=/etc/systemd/system/a.service\nActiveState=active\nUnitFileState=enabled\n' ;;
esac`,
		"docker": "echo 'Cannot connect to the Docker daemon' >&2; exit 1",
	})
	t.Setenv("COCKPIT_DOCKER", "")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	got, err := capture(t, func() error { return units(nil) })
	lines := strings.Split(got, "\n")
	if err == nil || !strings.Contains(err.Error(), "docker ps") {
		t.Errorf("err = %v, want docker ps's failure", err)
	}
	if len(lines) != 3 || lines[0] != "1" || !strings.Contains(lines[1], "docker ps") || !strings.HasPrefix(lines[2], "a\tup") {
		t.Errorf("printed %q", got)
	}
}
