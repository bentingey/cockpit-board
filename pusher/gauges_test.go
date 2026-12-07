package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParseStat(t *testing.T) {
	// A Linux server's line. guest and guest_nice are already inside user and nice.
	got, err := parseStat([]byte("cpu  2518784 822054 1435182 78706678 377411 0 46699 0 500 500\ncpu0 1 2 3 4 5 6 7 8 9 10\n"))
	want := cpuTimes{busy: 2518784 + 822054 + 1435182 + 46699, total: 2518784 + 822054 + 1435182 + 78706678 + 377411 + 46699}
	if err != nil || got != want {
		t.Errorf("got %+v %v, want %+v", got, err, want)
	}
	for _, bad := range []string{"", "intr 1 2 3 4 5", "cpu 1 2 3", "cpu 1 2 x 4 5"} {
		if _, err := parseStat([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestBusyBetween(t *testing.T) {
	for _, c := range []struct {
		name string
		a, b cpuTimes
		want float64
		ok   bool
	}{
		{"a quarter busy", cpuTimes{100, 1000}, cpuTimes{350, 2000}, 25, true},
		{"idle", cpuTimes{100, 1000}, cpuTimes{100, 2000}, 0, true},
		{"flat out", cpuTimes{100, 1000}, cpuTimes{1100, 2000}, 100, true},
		{"iowait stepped back", cpuTimes{100, 1000}, cpuTimes{1120, 2000}, 100, true},
		{"busy stepped back", cpuTimes{100, 1000}, cpuTimes{90, 2000}, 0, true},
		{"rebooted", cpuTimes{100, 1000}, cpuTimes{10, 90}, 0, false},
		{"no time passed", cpuTimes{100, 1000}, cpuTimes{100, 1000}, 0, false},
	} {
		if got, ok := busyBetween(c.a, c.b); got != c.want || ok != c.ok {
			t.Errorf("%s: %v %v, want %v %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

func TestCPUSinceTheLastPush(t *testing.T) {
	dir := t.TempDir()
	stat, state := filepath.Join(dir, "stat"), filepath.Join(dir, "cpu")
	start := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	at := func(name string, after time.Duration, line, want string) {
		t.Helper()
		if err := os.WriteFile(stat, []byte(line+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := capture(t, func() error { return cpuSince(stat, state, start.Add(after)) })
		if got != want || want == "" && err != errAbsent || want != "" && err != nil {
			t.Errorf("%s: got %q %v, want %q", name, got, err, want)
		}
	}
	at("the first push", 0, "cpu 100 0 0 900 0 0 0 0", "")
	at("a minute on", time.Minute, "cpu 220 0 0 1780 0 0 0 0", "12%")
	at("the next", 2*time.Minute, "cpu 970 0 0 2030 0 0 0 0", "75%")
	at("after a sleep", time.Hour, "cpu 980 0 0 3020 0 0 0 0", "")
	at("the one after it", time.Hour+time.Minute, "cpu 1030 0 0 3970 0 0 0 0", "5%")
	at("after a reboot", time.Hour+2*time.Minute, "cpu 5 0 0 95 0 0 0 0", "")
	at("the clock stepped back", 0, "cpu 10 0 0 190 0 0 0 0", "")
}

func TestTopBusy(t *testing.T) {
	// A Mac's two samples.
	out := "Processes: 500\nCPU usage: 3.48% user, 15.11% sys, 81.39% idle \n\nProcesses: 500\nCPU usage: 4.76% user, 4.8% sys, 91.14% idle \n"
	if got, err := topBusy([]byte(out)); err != nil || got < 8.85 || got > 8.87 {
		t.Errorf("got %v %v, want 8.86 from the second sample", got, err)
	}
	for _, bad := range []string{"", "CPU usage: 3% user, 1% sys, 96% idle\n", "CPU usage: x\nCPU usage: y\n"} {
		if _, err := topBusy([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestReadTemp(t *testing.T) {
	b := newBox(t)
	b.write("hwmon/hwmon0/name", "nvme\n")
	b.write("hwmon/hwmon0/temp1_label", "Tctl\n")
	b.write("hwmon/hwmon0/temp1_input", "99000\n")
	b.write("hwmon/hwmon2/name", "k10temp\n")
	b.write("hwmon/hwmon2/temp1_label", "Tctl\n")
	b.write("hwmon/hwmon2/temp1_input", "66250\n")
	b.write("hwmon/hwmon2/temp3_label", "Tccd1\n")
	dir := filepath.Join(b.home, "hwmon")
	if got, err := readTemp(dir, "k10temp", "Tctl"); err != nil || got != 66.25 {
		t.Errorf("got %v %v, want k10temp's 66.25", got, err)
	}
	for _, c := range [][2]string{{"k10temp", "Tccd1"}, {"k10temp", "Tdie"}, {"coretemp", "Package id 0"}} {
		if got, err := readTemp(dir, c[0], c[1]); err == nil {
			t.Errorf("%v: got %v, want an error", c, got)
		}
	}
}

func TestMemInUse(t *testing.T) {
	// A Linux server's /proc/meminfo, shortened. In use is MemTotal less MemAvailable.
	got, err := memInUse([]byte("MemTotal:       16384000 kB\nMemFree:         1000000 kB\nMemAvailable:   10240000 kB\nBuffers:           10 kB\n"))
	if want := "38%\n5.9 of 15.6 GB in use"; err != nil || got != want {
		t.Errorf("got %q %v, want %q", got, err, want)
	}
	for _, bad := range []string{"", "MemTotal: 1000 kB\n", "MemAvailable: 1000 kB\n", "MemTotal: 0 kB\nMemAvailable: 0 kB\n", "MemTotal: x kB\nMemAvailable: 1 kB\n"} {
		if got, err := memInUse([]byte(bad)); err == nil {
			t.Errorf("accepted %q as %q", bad, got)
		}
	}
	if err := mem([]string{"x"}); err == nil {
		t.Error("mem accepted an argument")
	}
}
