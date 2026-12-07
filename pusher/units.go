package main

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// unit is one service or job as the SERVICES tab lists it.
type unit struct {
	name  string
	state string // up, ok, failed, down, running, waiting, idle, off
	since time.Time
}

// units prints how many services and jobs this machine runs, then a note, then one line
// per unit: name, state and when that state began, tab-separated. On Linux that is every
// systemd service and timer installed in /etc/systemd/system or ~/.config/systemd/user
// (a timer and its service are one line), plus Docker containers; on macOS every
// LaunchDaemon and LaunchAgent whose label starts with one of the owner's prefixes (--label,
// or launchd_labels in push.yaml). Units from packages are left out.
func units(args []string) error {
	args, err := labelArgs(args)
	if err != nil {
		return err
	}
	if len(args) != 0 {
		return fmt.Errorf("usage: units [--label PREFIX[=NAME]]...")
	}
	var list []unit
	if runtime.GOOS == "darwin" {
		var err error
		if list, err = launchdJobs(); err != nil {
			return err
		}
	} else {
		home, _ := os.UserHomeDir()
		for _, user := range []bool{false, true} {
			list = append(list, systemdUnits(user, home)...)
		}
		list = append(list, dockerUnits()...)
	}
	if len(list) == 0 {
		return fmt.Errorf("no units found")
	}
	list = dedupe(list)
	fmt.Println(len(list))
	fmt.Println("services and jobs")
	for _, u := range list {
		since := ""
		if !u.since.IsZero() {
			since = u.since.UTC().Format(time.RFC3339)
		}
		fmt.Printf("%s\t%s\t%s\n", u.name, u.state, since)
	}
	return nil
}

// dedupe keeps one line per name, sorted: a disabled system unit and the user unit that
// replaced it are one service, and the one in use is the one shown.
func dedupe(list []unit) []unit {
	rank := func(u unit) int {
		if u.state == "off" || u.state == "idle" {
			return 0
		}
		return 1
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].name != list[j].name {
			return list[i].name < list[j].name
		}
		return rank(list[i]) > rank(list[j])
	})
	var out []unit
	for _, u := range list {
		if len(out) > 0 && out[len(out)-1].name == u.name {
			continue
		}
		out = append(out, u)
	}
	return out
}

func systemctl(user bool, args ...string) ([]byte, error) {
	if user {
		args = append([]string{"--user"}, args...)
	}
	return exec.Command("systemctl", args...).Output()
}

// systemdUnits lists the units the owner installed: those whose unit file lives in
// /etc/systemd/system (system) or ~/.config/systemd/user, or that a Podman quadlet in
// ~/.config/containers/systemd generated (user). A machine without a user manager
// (a server without linger) has no user units.
func systemdUnits(user bool, home string) []unit {
	names := map[string]bool{}
	for _, args := range [][]string{
		{"list-units", "--all", "--type=service,timer", "--no-legend", "--plain"},
		{"list-unit-files", "--type=service,timer", "--no-legend"},
	} {
		out, err := systemctl(user, args...)
		if err != nil {
			return nil
		}
		for _, line := range strings.Split(string(out), "\n") {
			f := strings.Fields(line)
			if len(f) > 0 && !strings.HasSuffix(strings.TrimSuffix(strings.TrimSuffix(f[0], ".service"), ".timer"), "@") {
				names[f[0]] = true
			}
		}
	}
	if len(names) == 0 {
		return nil
	}
	list := make([]string, 0, len(names))
	for n := range names {
		list = append(list, n)
	}
	sort.Strings(list)
	out, err := systemctl(user, append([]string{"show", "--timestamp=unix", "-p",
		"Id,FragmentPath,SourcePath,Type,ActiveState,SubState,Result,UnitFileState,ActiveEnterTimestamp,InactiveEnterTimestamp,ExecMainExitTimestamp"},
		list...)...)
	if err != nil {
		return nil
	}
	dirs := []string{"/etc/systemd/system/"}
	if user {
		dirs = []string{filepath.Join(home, ".config/systemd/user") + "/", filepath.Join(home, ".config/containers/systemd") + "/"}
	}
	return fromShow(out, dirs)
}

// fromShow turns systemctl show's blocks into units, keeping those whose unit file (or
// its quadlet source) is under one of dirs, and folding each timer into its service.
func fromShow(out []byte, dirs []string) []unit {
	props := map[string]map[string]string{}
	for _, block := range strings.Split(string(out), "\n\n") {
		p := map[string]string{}
		for _, line := range strings.Split(block, "\n") {
			if k, v, ok := strings.Cut(line, "="); ok {
				p[k] = v
			}
		}
		id := p["Id"]
		if id == "" || props[id] != nil {
			continue // an alias shows its target's Id again
		}
		// A package's unit linked into /etc (ModemManager's D-Bus alias) or masked there (a
		// link to /dev/null) isn't the owner's, but one linked in from a repo
		// (`systemctl --user link`) is.
		path, real := p["FragmentPath"], p["FragmentPath"]
		if r, err := filepath.EvalSymlinks(path); err == nil {
			real = r
		}
		fromPackage := strings.HasPrefix(real, "/usr/") || strings.HasPrefix(real, "/lib/") ||
			strings.HasPrefix(real, "/dev/") || p["UnitFileState"] == "masked"
		mine := false
		for _, d := range dirs {
			mine = mine || strings.HasPrefix(real, d) || strings.HasPrefix(path, d) && !fromPackage ||
				strings.HasPrefix(p["SourcePath"], d)
		}
		if mine {
			props[id] = p
		}
	}
	var list []unit
	for id, p := range props {
		base, isTimer := strings.CutSuffix(id, ".timer")
		if isTimer {
			if _, ok := props[base+".service"]; !ok {
				list = append(list, unit{name: base, state: map[bool]string{true: "waiting", false: "off"}[p["ActiveState"] == "active"]})
			}
			continue
		}
		base = strings.TrimSuffix(id, ".service")
		timer, scheduled := props[base+".timer"]
		list = append(list, judgeUnit(base, p, timer, scheduled))
	}
	return list
}

func stampProp(v string) time.Time {
	if !strings.HasPrefix(v, "@") {
		return time.Time{}
	}
	secs, err := strconv.ParseInt(v[1:], 10, 64)
	if err != nil || secs <= 0 {
		return time.Time{}
	}
	return time.Unix(secs, 0)
}

// judgeUnit says what a service is doing. A scheduled job (it has a timer) is ok, failed,
// running or waiting for its first run, or off when its timer is; a long-running service
// is up, failed, or down when it should be running and isn't. A service nothing starts
// by itself (an OnFailure handler, a socket's worker) is idle while it isn't running, and
// so is an enabled oneshot that runs only at boot until it has run (then ok).
func judgeUnit(name string, p, timer map[string]string, scheduled bool) unit {
	u := unit{name: name}
	active, result := p["ActiveState"], p["Result"]
	switch {
	case active == "failed" || result != "" && result != "success" && active != "active" && active != "activating":
		u.state, u.since = "failed", stampProp(p["InactiveEnterTimestamp"])
	case scheduled && (active == "activating" || active == "active" && p["SubState"] == "running"):
		u.state, u.since = "running", stampProp(p["ActiveEnterTimestamp"])
	case scheduled && timer["ActiveState"] != "active":
		u.state = "off"
	case scheduled:
		if t := stampProp(p["ExecMainExitTimestamp"]); !t.IsZero() {
			u.state, u.since = "ok", t
		} else if t := savedOK(p["Id"]); !t.IsZero() {
			// systemd forgets a job's last run at boot; unit-last-ok remembers it.
			u.state, u.since = "ok", t
		} else {
			u.state = "waiting"
		}
	case active == "active" || active == "activating" || active == "reloading":
		u.state, u.since = "up", stampProp(p["ActiveEnterTimestamp"])
	case p["Type"] == "oneshot" && p["UnitFileState"] == "enabled":
		// A run-once-at-boot job (a boot@ template): never "down", since it isn't
		// meant to keep running. ok after a clean run, idle before its first.
		if t := stampProp(p["ExecMainExitTimestamp"]); !t.IsZero() {
			u.state, u.since = "ok", t
		} else {
			u.state = "idle"
		}
	case p["UnitFileState"] == "enabled":
		u.state, u.since = "down", stampProp(p["InactiveEnterTimestamp"])
	case p["UnitFileState"] == "disabled":
		u.state = "off"
	default:
		u.state = "idle"
	}
	return u
}

// savedOK is the last clean finish unit-last-ok saved for a unit, if any.
func savedOK(id string) time.Time {
	dir, err := stateDir()
	if err != nil {
		return time.Time{}
	}
	data, err := os.ReadFile(filepath.Join(dir, "last-ok."+id))
	if err != nil {
		return time.Time{}
	}
	t, _ := time.Parse(time.RFC3339, strings.TrimSpace(string(data)))
	return t
}

// dockerCommand is `docker args...`, or `sudo -n docker args...` when COCKPIT_DOCKER=sudo. Set it when the
// pusher's user is not in the docker group (that group is root-equivalent), and give the user a sudoers rule for
// `docker ps` and `docker inspect` only. Elsewhere leave the variable unset.
func dockerCommand(args ...string) *exec.Cmd {
	if os.Getenv("COCKPIT_DOCKER") == "sudo" {
		return exec.Command("sudo", append([]string{"-n", "docker"}, args...)...)
	}
	return exec.Command("docker", args...)
}

// dockerUnits lists containers, if Docker is here and the user may ask it.
func dockerUnits() []unit {
	out, err := dockerCommand("ps", "-a", "--format", "{{.Names}}").Output()
	if err != nil {
		return nil
	}
	names := strings.Fields(string(out))
	if len(names) == 0 {
		return nil
	}
	out, err = dockerCommand(append([]string{"inspect", "--format", "{{.Name}}\t{{.State.Status}}\t{{.State.StartedAt}}\t{{.State.FinishedAt}}\t{{.State.ExitCode}}\t{{.State.OOMKilled}}"}, names...)...).Output()
	if err != nil {
		return nil
	}
	return dockerStates(string(out))
}

// dockerStates reads docker inspect's lines (name, status, started, finished, exit code,
// OOM-killed) as units.
func dockerStates(out string) []unit {
	var list []unit
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(line, "\t")
		if len(f) < 6 {
			continue
		}
		u := unit{name: strings.TrimPrefix(f[0], "/")}
		switch {
		case f[1] == "running":
			u.state = "up"
			u.since, _ = time.Parse(time.RFC3339Nano, f[2])
		case f[1] == "restarting":
			// A crash loop: down since it last stopped.
			u.state = "failed"
			u.since, _ = time.Parse(time.RFC3339Nano, f[3])
		case f[4] != "0" && f[4] != "137" && f[4] != "143", f[4] == "137" && f[5] == "true":
			// It died on its own, or the kernel killed it for memory. Otherwise SIGTERM or
			// SIGKILL means someone stopped it.
			u.state = "failed"
			u.since, _ = time.Parse(time.RFC3339Nano, f[3])
		default:
			u.state = "off"
		}
		list = append(list, u)
	}
	return list
}

// failedSystemd lists the failed units of the system manager and the user's, less the ignored.
func failedSystemd(run func(user bool, args ...string) ([]byte, error), ignore []string) ([]string, error) {
	var names []string
	for _, user := range []bool{false, true} {
		out, err := run(user, "--failed", "--no-legend", "--plain", "--type=service,timer,mount,socket")
		if err != nil && !user {
			// Without the system manager the count would leave its units out and read GO.
			return nil, fmt.Errorf("systemctl --failed: %w", err)
		}
		if err != nil {
			continue // only the user manager may be missing
		}
		for _, n := range failedUnits(out) {
			if !ignored(ignore, n) {
				names = append(names, n)
			}
		}
	}
	return names, nil
}

// launchdJobs lists the owner's launchd jobs (launchdLabels): the LaunchDaemons in the system domain,
// and the LaunchAgents in the user's GUI session (an agent that needs the GUI
// session). Without a login
// there is no GUI session, and its agents aren't running either: an installed agent that
// launchctl doesn't list is down.
func launchdJobs() ([]unit, error) {
	if len(launchdLabels) == 0 {
		return nil, fmt.Errorf("no launchd labels: name the owner's prefixes with launchd_labels in push.yaml or --label PREFIX[=NAME]")
	}
	out, err := exec.Command("launchctl", "print", "system").Output()
	if err != nil {
		return nil, fmt.Errorf("launchctl print system: %w", err)
	}
	list := launchdUnits(out)
	if out, err := exec.Command("launchctl", "print", fmt.Sprintf("gui/%d", os.Getuid())).Output(); err == nil {
		list = append(list, launchdUnits(out)...)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return missingAgents(list, filepath.Join(home, "Library/LaunchAgents")), nil
}

// missingAgents adds, as down, each of the owner's agents with a plist in dir that isn't in list.
func missingAgents(list []unit, dir string) []unit {
	listed := map[string]bool{}
	for _, u := range list {
		listed[u.name] = true
	}
	plists, _ := filepath.Glob(filepath.Join(dir, "*.plist"))
	for _, p := range plists {
		if name, ok := launchdName(strings.TrimSuffix(filepath.Base(p), ".plist")); ok && !listed[name] {
			list = append(list, unit{name: name, state: "down"})
		}
	}
	return list
}

// launchdLabel is a launchd label prefix whose jobs are the owner's, and what replaces the prefix in a job's name.
// The list is launchdLabels: from --label, else from push.yaml's launchd_labels (which the push hands its
// helpers as $COCKPIT_LAUNCHD_LABELS), else the build's own (none in the default build; an overlay build may set some).
type launchdLabel struct{ prefix, name string }

// launchdLabelsEnv carries push.yaml's launchd_labels to the units and failed helpers, space-separated.
const launchdLabelsEnv = "COCKPIT_LAUNCHD_LABELS"

// parseLaunchdLabel reads PREFIX or PREFIX=NAME: jobs labelled PREFIX* are listed with PREFIX swapped for NAME.
func parseLaunchdLabel(s string) (launchdLabel, error) {
	prefix, name, _ := strings.Cut(s, "=")
	if prefix == "" || strings.ContainsAny(s, " \t") {
		return launchdLabel{}, fmt.Errorf("launchd label %q, want PREFIX or PREFIX=NAME, like com.example. or com.vendor.=vendor-", s)
	}
	return launchdLabel{prefix, name}, nil
}

// labelArgs takes the --label PREFIX[=NAME] arguments out of args and sets launchdLabels from them, or,
// with none, from $COCKPIT_LAUNCHD_LABELS. With neither, the build's own list stays.
func labelArgs(args []string) ([]string, error) {
	var named []string
	var rest []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--label" && i+1 < len(args) {
			named = append(named, args[i+1])
			i++
			continue
		}
		rest = append(rest, args[i])
	}
	if len(named) == 0 {
		named = strings.Fields(os.Getenv(launchdLabelsEnv))
	}
	if len(named) == 0 {
		return rest, nil
	}
	var labels []launchdLabel
	for _, s := range named {
		l, err := parseLaunchdLabel(s)
		if err != nil {
			return nil, err
		}
		labels = append(labels, l)
	}
	launchdLabels = labels
	return rest, nil
}

// launchdName is the name a launchd label is listed under, if the job is the owner's: the label with its
// launchdLabels prefix swapped for that entry's name.
func launchdName(label string) (string, bool) {
	for _, l := range launchdLabels {
		if name, ok := strings.CutPrefix(label, l.prefix); ok {
			return l.name + name, true
		}
	}
	return "", false
}

// launchdUnits reads `launchctl print`'s services block: PID, last exit status and label.
// Jobs are named by launchdName, as on the machine itself. A job with a PID is up; one that last exited
// non-zero failed; one that exited cleanly is ok; one that hasn't run since boot is waiting.
func launchdUnits(out []byte) []unit {
	var list []unit
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 3 {
			continue
		}
		name, ok := launchdName(f[2])
		if !ok {
			continue
		}
		u := unit{name: name}
		switch {
		case f[0] != "0" && f[0] != "-":
			u.state = "up"
		case f[1] == "-":
			u.state = "waiting"
		case f[1] == "0":
			u.state = "ok"
		default:
			u.state = "failed"
		}
		list = append(list, u)
	}
	return list
}

// failed prints how many units failed, then a plain sentence naming them, then one line
// per unit. On Linux that is systemctl --failed, system and user, which also catches the
// one-off commands run by hand (systemd-run's run-u*); on macOS, the owner's launchd jobs (--label,
// as for units) that aren't running and last exited non-zero. --ignore <unit> leaves out a unit whose failures
// aren't the machine's (fwupd-refresh fails when the LVFS download server stalls). The unit may be a
// glob (app-*-test, say, for short-lived test units).
func failed(args []string) error {
	args, err := labelArgs(args)
	if err != nil {
		return err
	}
	var ignore []string
	for len(args) >= 2 && args[0] == "--ignore" {
		ignore = append(ignore, strings.TrimSuffix(args[1], ".service"))
		args = args[2:]
	}
	if len(args) != 0 {
		return fmt.Errorf("usage: failed [--ignore unit]... [--label PREFIX[=NAME]]...")
	}
	var names []string
	if runtime.GOOS == "darwin" {
		jobs, err := launchdJobs()
		if err != nil {
			return err
		}
		for _, u := range jobs {
			if u.state == "failed" {
				names = append(names, u.name)
			}
		}
	} else {
		var err error
		if names, err = failedSystemd(systemctl, ignore); err != nil {
			return err
		}
	}
	fmt.Println(len(names))
	if note := failedNote(names); note != "" {
		fmt.Println(note)
		for _, n := range names {
			fmt.Println(n)
		}
	}
	return nil
}

// ignored reports whether name matches any --ignore pattern (an exact name or a glob).
func ignored(patterns []string, name string) bool {
	for _, p := range patterns {
		if ok, _ := filepath.Match(p, name); ok {
			return true
		}
	}
	return false
}

// failedUnits reads systemctl --failed's plain list. It skips desktop app launches: the
// desktop starts each one as a transient app-<name>@<id>.service, and a launch that finds
// the app already running hands over to its window and exits non-zero,
// which systemd records as failed. Those are clicks, not services.
func failedUnits(out []byte) []string {
	var names []string
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if strings.HasPrefix(f[0], "app-") && strings.Contains(f[0], "@") && strings.HasSuffix(f[0], ".service") {
			continue
		}
		names = append(names, strings.TrimSuffix(f[0], ".service"))
	}
	return names
}

// failedNote says which units failed, in words: "backup-sync failed", "3 one-off commands
// run by hand failed (run-u1, run-u2, run-u3)".
func failedNote(names []string) string {
	var services, oneOff []string
	for _, n := range names {
		if strings.HasPrefix(n, "run-") {
			oneOff = append(oneOff, n)
		} else {
			services = append(services, n)
		}
	}
	var parts []string
	switch len(services) {
	case 0:
	case 1:
		parts = append(parts, services[0]+" failed")
	default:
		parts = append(parts, fmt.Sprintf("%d services failed: %s", len(services), strings.Join(services, ", ")))
	}
	switch len(oneOff) {
	case 0:
	case 1:
		parts = append(parts, "a one-off command run by hand failed ("+oneOff[0]+")")
	default:
		parts = append(parts, fmt.Sprintf("%d one-off commands run by hand failed (%s)", len(oneOff), strings.Join(oneOff, ", ")))
	}
	return cut(strings.Join(parts, "; "), 190)
}
