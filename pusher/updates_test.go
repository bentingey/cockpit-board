package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestCountDnfPackages(t *testing.T) {
	out := `Upgrades
ImageMagick.x86_64                                1:7.1.2.35-1.fc44 updates
systemd-libs.i686                                 259.10-1.fc44     updates
tailscale.x86_64                                  1.104.5-1         tailscale-stable

Obsoleting packages
foo.x86_64                                        1.0-1.fc44        updates
`
	if n := countDnfPackages(out); n != 3 {
		t.Errorf("got %d, want 3", n)
	}
	if n := countDnfPackages(""); n != 0 {
		t.Errorf("empty: got %d", n)
	}
}

func TestKernelReboot(t *testing.T) {
	last := "kernel-core-7.2.15-200.fc44.x86_64            Tue 03 Nov 2026 02:14:44 PM UTC\nkernel-core-7.2.14-200.fc44.x86_64   Mon\n"
	if got := kernelReboot(last, "7.2.14-200.fc44.x86_64"); got != "kernel 7.2.15 installed, 7.2.14 running" {
		t.Errorf("got %q", got)
	}
	if got := kernelReboot(last, "7.2.15-200.fc44.x86_64"); got != "" {
		t.Errorf("running the newest: got %q", got)
	}
}

func TestParseAptCheck(t *testing.T) {
	if a, s, ok := parseAptCheck("16;2\n"); !ok || a != 16 || s != 2 {
		t.Errorf("got %d %d %v", a, s, ok)
	}
	if _, _, ok := parseAptCheck("E: oops"); ok {
		t.Error("garbage parsed")
	}
}

func TestMacUpdatesSkipsMajor(t *testing.T) {
	js := `[{"Identifier":"Safari27.2TahoeAuto","Display Name":"Safari","Display Version":"27.2"},
{"Identifier":"MSU_UPDATE_25G332_patch_26.7.2_minor","Display Name":"macOS Tahoe 26.7.2","Display Version":"26.7.2"},
{"Identifier":"MSU_UPDATE_26B123_patch_27.2_major","Display Name":"macOS 27.2","Display Version":"27.2"}]`
	got := macUpdates([]byte(js))
	if len(got) != 2 || got[0] != "Safari 27.2" || got[1] != "macOS Tahoe 26.7.2" {
		t.Errorf("got %q", got)
	}
}

func TestAdvanceKeepsStart(t *testing.T) {
	t0 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	t1 := t0.Add(48 * time.Hour)
	all := []string{"pending", "security", "reboot"}
	s := advance(updateState{}, updateReport{notes: map[string]string{"pending": "3 updates"}, measured: all}, t0)
	s = advance(s, updateReport{notes: map[string]string{"pending": "5 updates", "reboot": "r"}, measured: all}, t1)
	if !s.Since["pending"].Equal(t0) {
		t.Errorf("pending since %v, want the first sighting %v", s.Since["pending"], t0)
	}
	if !s.Since["reboot"].Equal(t1) {
		t.Errorf("reboot since %v, want %v", s.Since["reboot"], t1)
	}
	s = advance(s, updateReport{notes: map[string]string{}, measured: all}, t1.Add(time.Hour))
	if _, ok := s.Since["pending"]; ok {
		t.Error("pending should clear once nothing waits")
	}
}

func TestBehind(t *testing.T) {
	d := func(day int) time.Time { return time.Date(2026, 10, day, 0, 0, 0, 0, time.UTC) }
	rels := []ghRelease{
		{Tag: "2026.11.0b1", Prerelease: true, Published: d(30)},
		{Tag: "2026.10.4", Published: d(24)},
		{Tag: "2026.10.1", Published: d(10)},
		{Tag: "2026.10.0", Published: d(7)},
		{Tag: "2026.9.4", Published: d(1)},
	}
	since, newest, ok := behind(rels, "2026.9.4")
	if !ok || !since.Equal(d(7)) || newest != "2026.10.4" {
		t.Errorf("got %v %q %v, want the 7th and 2026.10.4", since, newest, ok)
	}
	if _, _, ok := behind(rels, "2026.10.4"); ok {
		t.Error("current: nothing should be newer (the beta doesn't count)")
	}
	if _, _, ok := behind([]ghRelease{{Tag: "v1.37.5", Published: d(1)}}, "1.37.5"); ok {
		t.Error("a v prefix should compare equal")
	}
}

// A saved state that won't parse is kept aside and fails all of that push's updates facts,
// then the next push measures afresh.
func TestUpdatesBadState(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the stand-ins are dnf's")
	}
	b := newBox(t)
	b.tool("dnf", "exit 0")
	b.tool("rpm", "exit 1")
	t.Setenv("PATH", filepath.Join(b.home, "bin")+":/usr/bin:/bin")
	t.Setenv("XDG_STATE_HOME", b.home)
	const half = `{"checked_at": "2026-11-`
	path := b.write("cockpit-push/updates.json", half)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for i, cond := range []string{"pending", "security", "reboot"} {
		if err := updates([]string{cond}, now.Add(time.Duration(i)*time.Second)); err == nil {
			t.Errorf("%s answered from an unreadable state", cond)
		}
	}
	if kept, err := os.ReadFile(path + ".bad"); err != nil || string(kept) != half {
		t.Errorf("kept = %q, %v; want the old file", kept, err)
	}
	if err := updates([]string{"pending"}, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	var s updateState
	data, _ := os.ReadFile(path)
	if err := json.Unmarshal(data, &s); err != nil || s.CheckedAt.IsZero() || !s.BrokenAt.IsZero() {
		t.Errorf("state after starting over = %s, %v", data, err)
	}
	if left, _ := filepath.Glob(path + ".tmp*"); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}
