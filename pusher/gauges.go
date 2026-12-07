package main

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// cpuSampleMaxAge is the oldest earlier reading cpu measures from. Past it (the first push
// after a sleep or an outage) the average would cover far more than a push interval.
const cpuSampleMaxAge = 5 * time.Minute

const procStat = "/proc/stat"

// cpu prints how busy this machine's processors are, all cores together, as a percentage.
// On Linux that is the share since the last push: /proc/stat's counters against the ones
// saved then. With no usable earlier reading (the first push, one after a sleep or a reboot)
// the fact is left out for that push.
//
// macOS keeps those counters out of a shell's reach, so there it is a 5-second sample.
func cpu(args []string, now time.Time) error {
	if len(args) != 0 {
		return errors.New("usage: cpu")
	}
	if runtime.GOOS == "darwin" {
		out, err := exec.Command("top", "-l", "2", "-n", "0", "-s", "5").Output()
		if err != nil {
			return fmt.Errorf("top: %w", err)
		}
		busy, err := topBusy(out)
		if err != nil {
			return err
		}
		fmt.Printf("%.0f%%\n", busy)
		return nil
	}
	dir, err := stateDir()
	if err != nil {
		return err
	}
	return cpuSince(procStat, filepath.Join(dir, "cpu"), now)
}

// procMeminfo is where Linux says how much memory there is and how much is free.
const procMeminfo = "/proc/meminfo"

// mem prints how much memory is in use: the share, then "6.5 of 15.6 GB in use". In use is
// MemTotal less MemAvailable, so cache the kernel can give back doesn't count. Linux only.
func mem(args []string) error {
	if len(args) != 0 {
		return errors.New("usage: mem")
	}
	data, err := os.ReadFile(procMeminfo)
	if err != nil {
		return err
	}
	out, err := memInUse(data)
	if err != nil {
		return fmt.Errorf("%s: %w", procMeminfo, err)
	}
	fmt.Println(out)
	return nil
}

// memInUse reads MemTotal and MemAvailable (in kB) from /proc/meminfo's text.
func memInUse(data []byte) (string, error) {
	var total, avail float64
	var haveTotal, haveAvail bool
	for _, line := range strings.Split(string(data), "\n") {
		k, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		f := strings.Fields(rest)
		if len(f) == 0 {
			continue
		}
		switch k {
		case "MemTotal":
			total, haveTotal = parseKB(f[0])
		case "MemAvailable":
			avail, haveAvail = parseKB(f[0])
		}
	}
	if !haveTotal || total == 0 || !haveAvail {
		return "", errors.New("no MemTotal and MemAvailable")
	}
	return fmt.Sprintf("%.0f%%\n%.1f of %.1f GB in use", (total-avail)*100/total, (total-avail)/1048576, total/1048576), nil
}

func parseKB(s string) (float64, bool) {
	v, err := strconv.ParseFloat(s, 64)
	return v, err == nil
}

// cpuTimes is the processors' time since boot, in /proc/stat's ticks.
type cpuTimes struct{ busy, total uint64 }

// parseStat reads /proc/stat's first line, every core together: user, nice, system, idle,
// iowait, irq, softirq, steal. Idle and iowait are not busy. The guest columns after them
// are already counted in user and nice.
func parseStat(data []byte) (cpuTimes, error) {
	line, _, _ := bytes.Cut(data, []byte("\n"))
	f := strings.Fields(string(line))
	if len(f) < 5 || f[0] != "cpu" {
		return cpuTimes{}, errors.New("no cpu line")
	}
	var t cpuTimes
	for i, s := range f[1:min(len(f), 9)] {
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			return cpuTimes{}, fmt.Errorf("cpu line: %w", err)
		}
		t.total += n
		if i != 3 && i != 4 {
			t.busy += n
		}
	}
	return t, nil
}

// busyBetween is the percentage of the time from a to b the processors were busy. ok is
// false when the counters went backwards (a reboot) or didn't move.
func busyBetween(a, b cpuTimes) (float64, bool) {
	if b.total <= a.total {
		return 0, false
	}
	// iowait can step back, which would put busy outside the total.
	busy := float64(int64(b.busy-a.busy)) / float64(b.total-a.total) * 100
	return math.Min(100, math.Max(0, busy)), true
}

// cpuSince prints how busy the processors were since the reading saved in state, and saves
// this one in its place.
func cpuSince(stat, state string, now time.Time) error {
	data, err := os.ReadFile(stat)
	if err != nil {
		return err
	}
	cur, err := parseStat(data)
	if err != nil {
		return fmt.Errorf("%s: %w", stat, err)
	}
	saved, _ := os.ReadFile(state)
	if err := writeFile(state, fmt.Appendf(nil, "%d %d %d\n", now.Unix(), cur.busy, cur.total)); err != nil {
		return err
	}
	var at int64
	var prev cpuTimes
	if _, err := fmt.Sscan(string(saved), &at, &prev.busy, &prev.total); err != nil {
		return errAbsent
	}
	if age := now.Sub(time.Unix(at, 0)); age < 0 || age > cpuSampleMaxAge {
		return errAbsent
	}
	busy, ok := busyBetween(prev, cur)
	if !ok {
		return errAbsent
	}
	fmt.Printf("%.0f%%\n", busy)
	return nil
}

// topBusy is 100 less the idle share on the last "CPU usage:" line of macOS's top -l 2: the
// first sample's line is not a measure of the interval.
func topBusy(out []byte) (float64, error) {
	var lines []string
	for _, l := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(l, "CPU usage:") {
			lines = append(lines, l)
		}
	}
	if len(lines) < 2 {
		return 0, errors.New("top: want two CPU usage lines")
	}
	for _, part := range strings.Split(lines[len(lines)-1], ",") {
		if v, ok := strings.CutSuffix(strings.TrimSpace(part), "% idle"); ok {
			idle, err := strconv.ParseFloat(v, 64)
			if err != nil || !(idle >= 0 && idle <= 100) {
				break
			}
			return 100 - idle, nil
		}
	}
	return 0, errors.New("top: no idle share")
}

const hwmonDir = "/sys/class/hwmon"

// temp prints one Linux temperature sensor in whole degrees Celsius, "66 C": the chip by
// its hwmon name (the numbers move between boots) and the sensor by its label.
func temp(args []string) error {
	if len(args) != 2 {
		return errors.New("usage: temp CHIP LABEL")
	}
	c, err := readTemp(hwmonDir, args[0], args[1])
	if err != nil {
		return err
	}
	fmt.Printf("%.0f C\n", c)
	return nil
}

func readTemp(dir, chip, label string) (float64, error) {
	chips, err := filepath.Glob(filepath.Join(dir, "hwmon*"))
	if err != nil {
		return 0, err
	}
	read := func(p string) string {
		b, _ := os.ReadFile(p)
		return strings.TrimSpace(string(b))
	}
	for _, c := range chips {
		if read(filepath.Join(c, "name")) != chip {
			continue
		}
		labels, _ := filepath.Glob(filepath.Join(c, "temp*_label"))
		for _, l := range labels {
			if read(l) != label {
				continue
			}
			input := strings.TrimSuffix(l, "_label") + "_input"
			milli, err := strconv.ParseFloat(read(input), 64)
			if err != nil || math.IsNaN(milli) || math.IsInf(milli, 0) {
				return 0, fmt.Errorf("%s can't be read", input)
			}
			return milli / 1000, nil
		}
	}
	return 0, fmt.Errorf("no sensor %s on chip %s", label, chip)
}
