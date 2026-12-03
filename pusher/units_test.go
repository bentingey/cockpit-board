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
