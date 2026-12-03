package main

// What the Minecraft servers loaded at their last boot, as push facts: a server list ping
// stays green with a plugin or datapack gone. Each prints how many things are wrong, then which;
// an error (no finished boot in the logs, a file unreadable) leaves the fact out: UNKNOWN.

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const (
	bootStart = "[bootstrap] Loading Paper" // the first lines of a boot
	bootMax   = 20000                       // lines kept of one boot, far above a real one
)

var (
	bootDone  = regexp.MustCompile(`\]: Done \([0-9.]+s\)! For help`)
	rolledLog = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})-(\d+)\.log\.gz$`)
	// What Paper logs at WARN or ERROR when a datapack, or something in it, didn't load.
	loadError = regexp.MustCompile(`/(WARN|ERROR)\]: .*(Couldn't load tag|Couldn't parse data file|Failed to load function|Failed to load datapack|Parsing error loading)`)
)

// lastBoot returns the log lines of the newest boot in dir/logs, from its first line to "Done".
// It reads latest.log and then the rolled logs, newest first, since a log rolls at midnight and a
// server can run for weeks.
func lastBoot(dir string) ([]string, error) {
	logs := filepath.Join(dir, "logs")
	entries, err := os.ReadDir(logs)
	if err != nil {
		return nil, err
	}
	var rolled []string
	for _, e := range entries {
		if rolledLog.MatchString(e.Name()) {
			rolled = append(rolled, e.Name())
		}
	}
	sort.Slice(rolled, func(i, j int) bool {
		a, b := rolledLog.FindStringSubmatch(rolled[i]), rolledLog.FindStringSubmatch(rolled[j])
		if a[1] != b[1] {
			return a[1] > b[1]
		}
		m, _ := strconv.Atoi(a[2])
		n, _ := strconv.Atoi(b[2])
		return m > n
	})
	var newer []string // the lines after the file being read, oldest first
	for _, name := range append([]string{"latest.log"}, rolled...) {
		lines, started, err := fromLastStart(filepath.Join(logs, name))
		if err != nil {
			return nil, err
		}
		newer = append(lines, newer...)
		if len(newer) > bootMax {
			newer = newer[:bootMax]
		}
		if !started {
			continue
		}
		for i, l := range newer {
			if bootDone.MatchString(l) {
				return newer[:i+1], nil
			}
		}
		return nil, errors.New("the last boot in " + logs + " has not finished")
	}
	return nil, errors.New("no boot in " + logs)
}

// fromLastStart reads a log, plain or gzipped: the lines from its last boot start (started), or
// its first bootMax lines when no boot started in it.
func fromLastStart(path string) (lines []string, started bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	var r io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		if r, err = gzip.NewReader(f); err != nil {
			return nil, false, fmt.Errorf("%s: %w", path, err)
		}
	}
	in := bufio.NewReader(r)
	for {
		l, err := in.ReadString('\n')
		if l != "" {
			if strings.Contains(l, bootStart) {
				lines, started = lines[:0], true
			}
			if len(lines) < bootMax {
				lines = append(lines, strings.TrimRight(l, "\r\n"))
			}
		}
		if err == io.EOF {
			return lines, started, nil
		}
		if err != nil {
			return nil, false, fmt.Errorf("%s: %w", path, err)
		}
	}
}

// report prints a fact: the number of problems, then what they are.
func report(problems []string) {
	fmt.Println(len(problems))
	if len(problems) > 0 {
		fmt.Println(strings.Join(problems, "; "))
	}
}

// mcPlugins: mc-plugins [-need TEXT]... <server dir> <plugin>...
// Wrong: a named plugin not enabled at the last boot, or disabled during it; any plugin that failed
// to load or enable; a -need line the boot didn't log.
func mcPlugins(args []string) error {
	var need []string
	for len(args) > 1 && args[0] == "-need" {
		need, args = append(need, args[1]), args[2:]
	}
	if len(args) < 2 {
		return errors.New("usage: mc-plugins [-need TEXT]... <server dir> <plugin>...")
	}
	boot, err := lastBoot(args[0])
	if err != nil {
		return err
	}
	report(pluginProblems(boot, args[1:], need))
	return nil
}

func pluginProblems(boot, want, need []string) []string {
	has := func(text string) bool {
		return slices.ContainsFunc(boot, func(l string) bool { return strings.Contains(l, text) })
	}
	var problems []string
	for _, p := range want {
		switch {
		case !has("]: [" + p + "] Enabling " + p + " v"):
			problems = append(problems, p+" was not enabled")
		case has("]: [" + p + "] Disabling " + p + " v"):
			problems = append(problems, p+" disabled itself")
		}
	}
	for _, l := range boot {
		failed := strings.Contains(l, "Error occurred while enabling ") ||
			strings.Contains(l, "Could not load ") && (strings.Contains(l, ".jar") || strings.Contains(l, "plugins/"))
		if failed && strings.Contains(l, "/ERROR]") {
			_, text, _ := strings.Cut(l, "]: ")
			problems = append(problems, clip(text))
		}
	}
	for _, n := range need {
		if !has(n) {
			problems = append(problems, `the boot log lacks "`+n+`"`)
		}
	}
	return problems
}

func clip(s string) string {
	if r := []rune(s); len(r) > 160 {
		return string(r[:160]) + "..."
	}
	return s
}

// mcDatapacks: mc-datapacks <server dir> [world=pack]...
// Wrong: load errors in the last boot; a pack in the loaded world's datapacks folder that the
// world has not enabled; for each world=pack whose world is the loaded one, no pack file whose
// name starts with pack.
func mcDatapacks(args []string) error {
	if len(args) < 1 {
		return errors.New("usage: mc-datapacks <server dir> [world=pack]...")
	}
	dir := args[0]
	world, err := levelName(filepath.Join(dir, "server.properties"))
	if err != nil {
		return err
	}
	enabled, err := enabledPacks(filepath.Join(dir, world, "level.dat"))
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(filepath.Join(dir, world, "datapacks"))
	if err != nil {
		return err
	}
	boot, err := lastBoot(dir)
	if err != nil {
		return err
	}
	var problems, errs []string
	for _, l := range boot {
		if loadError.MatchString(l) {
			_, text, _ := strings.Cut(l, "]: ")
			errs = append(errs, text)
		}
	}
	if len(errs) > 0 {
		problems = append(problems, fmt.Sprintf("%d load errors at the last boot, first: %s", len(errs), clip(errs[0])))
	}
	var packs []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") || !e.IsDir() && !strings.HasSuffix(name, ".zip") {
			continue
		}
		packs = append(packs, name)
		if !slices.Contains(enabled, "file/"+name) {
			problems = append(problems, name+" is not enabled")
		}
	}
	for _, a := range args[1:] {
		w, pack, ok := strings.Cut(a, "=")
		if !ok {
			return fmt.Errorf("%q: want world=pack", a)
		}
		if w == world && !slices.ContainsFunc(packs, func(p string) bool { return strings.HasPrefix(p, pack) }) {
			problems = append(problems, "no "+strings.TrimSpace(pack)+" pack in "+world)
		}
	}
	report(problems)
	return nil
}

// levelName is the world server.properties loads.
func levelName(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	for _, l := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "level-name="); ok && v != "" {
			return v, nil
		}
	}
	return "", errors.New(path + ": no level-name")
}

// enabledPacks reads DataPacks.Enabled, a list of strings, from a level.dat (gzipped NBT). It
// looks for that one list by its header instead of parsing the whole file.
func enabledPacks(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	data, err := io.ReadAll(io.LimitReader(z, 16<<20))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	bad := errors.New(path + ": no list of enabled datapacks")
	_, rest, ok := bytes.Cut(data, []byte("DataPacks"))
	if !ok {
		return nil, bad
	}
	// A list (9) named Enabled, of strings (8), then how many.
	_, rest, ok = bytes.Cut(rest, []byte("\x09\x00\x07Enabled\x08"))
	if !ok || len(rest) < 4 {
		return nil, bad
	}
	n := binary.BigEndian.Uint32(rest)
	rest = rest[4:]
	var packs []string
	for range n {
		if len(rest) < 2 || len(rest) < 2+int(binary.BigEndian.Uint16(rest)) {
			return nil, bad
		}
		end := 2 + int(binary.BigEndian.Uint16(rest))
		packs = append(packs, string(rest[2:end]))
		rest = rest[end:]
	}
	return packs, nil
}
