// Command cockpit-push reports one machine's facts to the cockpit.
//
// It runs every command in its config, takes the first line each prints as that fact's
// value and the second, if there is one, as a note about it, and POSTs the set to the
// cockpit, which learns who sent it from Tailscale.
// Meant to run once per interval from a systemd timer or a launchd job:
//
//	cockpit-push -config push.yaml            push once
//	cockpit-push -config push.yaml -dry-run   print what would be pushed
//
// Helpers for fact commands, which reach this binary as $COCKPIT_PUSH:
//
//	cockpit-push last-log FILE REGEXP     when the last line matching REGEXP was logged
//	cockpit-push unit-last-ok [--user] UNIT...   when oneshot units last finished cleanly, one line each
//	cockpit-push weekday-missed [--user] UNIT HH:MM   Mon-Fri runs missed since the last clean one
//	cockpit-push units [--label PREFIX[=NAME]]...   this machine's services and jobs, for the SERVICES tab
//	cockpit-push failed [--ignore UNIT]... [--label PREFIX[=NAME]]...   how many units failed, and which
//
// On macOS units and failed list the launchd jobs whose labels start with the owner's prefixes:
// --label, or launchd_labels in push.yaml. With none named they fail, so the rows read UNKNOWN.
//
//	cockpit-push updates pending|security|reboot   since when updates (or a reboot) wait
//	cockpit-push release-behind OWNER/REPO CURRENT  since when a newer release is out
//	cockpit-push disk-health [NAME=]DEVICE...  how many disks fail SMART, show early signs or can't be read
//	cockpit-push scrub last-ok|problems MOUNT...  btrfs scrubs: the last clean one, and how many went wrong
//	cockpit-push cpu                      how busy the processors were since the last push
//	cockpit-push mem                      memory in use, "41%" then "6.5 of 15.6 GB in use" (Linux)
//	cockpit-push temp CHIP LABEL          one temperature sensor, "66 C" (Linux)
//	cockpit-push strict COMMAND [ARG...]  COMMAND's output, or "exit N" and its error when it fails
//
// A build with -tags overlay may add helpers of its own: files tagged overlay register them in
// helpers, and may set launchdLabels (launchd_default.go is the untagged default).
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

const commandTimeout = 15 * time.Second

// maxInterval is the longest interval the cockpit accepts (api/internal/push.MaxInterval).
const maxInterval = 15 * time.Minute

// updatesTimeout is the limit for "updates", which asks the package tools. Homebrew's first
// run after a Mac boots can outlast commandTimeout. With the post's 15 s it
// stays well under the Linux units' TimeoutStartSec=90.
const updatesTimeout = 40 * time.Second

func timeoutFor(command string) time.Duration {
	if strings.HasPrefix(command, "$COCKPIT_PUSH updates ") {
		return updatesTimeout
	}
	return commandTimeout
}

type config struct {
	URL      string            `yaml:"url"`
	Interval string            `yaml:"interval"`
	Facts    map[string]string `yaml:"facts"`
	// SecretCredential names a systemd credential (LoadCredential=) whose text goes out as
	// X-Cockpit-Push-Secret. Set it on the machine that runs the cockpit itself: pushes from there come from
	// the cockpit's own tailnet address, which any local process can use. Other machines leave it out.
	SecretCredential string `yaml:"secret_credential"`
	// LaunchdLabels names, on macOS, the launchd label prefixes whose jobs are the owner's, as PREFIX or
	// PREFIX=NAME (com.vendor.=vendor- lists com.vendor.x as vendor-x). The units and failed helpers get them
	// as $COCKPIT_LAUNCHD_LABELS; a helper's own --label wins.
	LaunchdLabels []string `yaml:"launchd_labels"`
}

// pushRequest is the POST of body to c.URL, with the push secret when the config names one. A named
// credential that can't be read is an error: the push would only be refused.
func pushRequest(ctx context.Context, c *config, body []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.SecretCredential != "" {
		dir := os.Getenv("CREDENTIALS_DIRECTORY")
		data, err := os.ReadFile(filepath.Join(dir, c.SecretCredential))
		secret := strings.TrimSpace(string(data))
		if dir == "" || err != nil || secret == "" {
			return nil, fmt.Errorf("no push secret: the credential %s is missing or empty (LoadCredential= in the unit)", c.SecretCredential)
		}
		req.Header.Set("X-Cockpit-Push-Secret", secret)
	}
	return req, nil
}

// helpers are the extra helper commands, by name, that tagged files add.
var helpers = map[string]func(args []string) error{}

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "last-log":
			exit(lastLog(os.Args[2:]))
		case "unit-last-ok":
			exit(unitLastOK(os.Args[2:]))
		case "weekday-missed":
			exit(weekdayMissed(os.Args[2:], time.Now()))
		case "units":
			exit(units(os.Args[2:]))
		case "failed":
			exit(failed(os.Args[2:]))
		case "updates":
			exit(updates(os.Args[2:], time.Now()))
		case "release-behind":
			exit(releaseBehind(os.Args[2:], time.Now()))
		case "mc-plugins":
			exit(mcPlugins(os.Args[2:]))
		case "mc-datapacks":
			exit(mcDatapacks(os.Args[2:]))
		case "disk-health":
			exit(diskHealth(os.Args[2:]))
		case "scrub":
			exit(scrub(os.Args[2:]))
		case "every":
			exit(every(os.Args[2:]))
		case "cpu":
			exit(cpu(os.Args[2:], time.Now()))
		case "mem":
			exit(mem(os.Args[2:]))
		case "temp":
			exit(temp(os.Args[2:]))
		case "strict":
			exit(strict(os.Args[2:]))
		}
		if h, ok := helpers[os.Args[1]]; ok {
			exit(h(os.Args[2:]))
		}
		if !strings.HasPrefix(os.Args[1], "-") {
			exit(fmt.Errorf("no helper %q in this build (extra helpers are built with -tags overlay)", os.Args[1]))
		}
	}
	path := flag.String("config", "push.yaml", "the facts to push and where")
	dry := flag.Bool("dry-run", false, "print the push instead of sending it")
	verbose := flag.Bool("v", false, "say so when a push succeeds")
	flag.Parse()
	exit(run(*path, *dry, *verbose))
}

// exitAbsent is a helper's status for a fact that is off on purpose (the file it reads isn't
// there): collect leaves the fact out without logging it every minute.
const exitAbsent = 77

var errAbsent = errors.New("off: the file it reads isn't there")

func exit(err error) {
	switch {
	case errors.Is(err, errAbsent):
		os.Exit(exitAbsent)
	case err != nil:
		// A fact's helper (COCKPIT_PUSH is set for it) is quoted inside the push's own
		// line, which carries the time.
		stamp := ""
		if os.Getenv("COCKPIT_PUSH") == "" {
			stamp = logStamp()
		}
		fmt.Fprintln(os.Stderr, stamp+"cockpit-push:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

// logStamp starts each of the push's log lines with the local time: launchd appends stderr
// to a file as it comes, so without it a timeout there can't be dated.
func logStamp() string { return time.Now().Format("2006-01-02 15:04:05 ") }

func loadConfig(path string) (*config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c config
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if c.URL == "" {
		return nil, fmt.Errorf("%s: needs url: the board's push address, like https://cockpit.example.com/api/push", path)
	}
	if c.Interval == "" || len(c.Facts) == 0 {
		return nil, fmt.Errorf("%s: needs url, interval and facts", path)
	}
	if d, err := time.ParseDuration(c.Interval); err != nil || d < 10*time.Second || d > maxInterval {
		return nil, fmt.Errorf("%s: interval %q, want a Go duration from 10s to %s", path, c.Interval, maxInterval)
	}
	for _, l := range c.LaunchdLabels {
		if _, err := parseLaunchdLabel(l); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	return &c, nil
}

// checkConfig only validates, for tests.
func checkConfig(path string) error {
	_, err := loadConfig(path)
	return err
}

func run(path string, dry, verbose bool) error {
	c, err := loadConfig(path)
	if err != nil {
		return err
	}

	self, err := os.Executable()
	if err != nil {
		return err
	}
	if len(c.LaunchdLabels) > 0 {
		os.Setenv(launchdLabelsEnv, strings.Join(c.LaunchdLabels, " "))
	}
	facts, notes, lists := collect(c.Facts, self)
	push := map[string]any{"interval": c.Interval, "facts": facts}
	if len(notes) > 0 {
		push["notes"] = notes
	}
	if len(lists) > 0 {
		push["lists"] = lists
	}
	body, _ := json.Marshal(push)
	if dry {
		var out bytes.Buffer
		json.Indent(&out, body, "", "  ")
		fmt.Println(out.String())
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, err := pushRequest(ctx, c, body)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	reply, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s: %s", c.URL, resp.Status, strings.TrimSpace(string(reply)))
	}
	// Quiet on success: launchd appends every line to a log that nothing rotates.
	if verbose {
		fmt.Printf("pushed %d of %d facts: %s\n", len(facts), len(c.Facts), strings.TrimSpace(string(reply)))
	}
	return nil
}

// collect runs every fact command at once. A command that prints nothing is left out
// of the push, so the cockpit shows that fact UNKNOWN instead of guessing. A second line
// is the fact's note, and any lines after it are its list, for the row's detail view.
func collect(commands map[string]string, self string) (facts, notes map[string]string, lists map[string][]string) {
	env := append(os.Environ(), "COCKPIT_PUSH="+self)
	var mu sync.Mutex
	var wg sync.WaitGroup
	facts, notes, lists = map[string]string{}, map[string]string{}, map[string][]string{}
	keys := make([]string, 0, len(commands))
	for k := range commands {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	batch := newUnitBatch(commands)
	for _, key := range keys {
		wg.Add(1)
		go func(key, command string) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), timeoutFor(command))
			defer cancel()
			var stderr bytes.Buffer
			var out []byte
			var err error
			if unit, user, ok := batch.has(command); ok {
				out, err = batch.read(ctx, unit, user)
			} else {
				cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
				cmd.Env = env
				cmd.WaitDelay = time.Second
				cmd.Stderr = &stderr
				out, err = cmd.Output()
			}
			value, note, list := firstLines(out)
			if value == "" {
				var ee *exec.ExitError
				if !(errors.As(err, &ee) && ee.ExitCode() == exitAbsent) {
					fmt.Fprintf(os.Stderr, "%s%s: no value (%v) %s\n", logStamp(), key, err, strings.TrimSpace(stderr.String()))
				}
				return
			}
			mu.Lock()
			facts[key] = value
			if note != "" {
				notes[key] = note
			}
			if len(list) > 0 {
				lists[key] = list
			}
			mu.Unlock()
		}(key, commands[key])
	}
	wg.Wait()
	return facts, notes, lists
}

// unitBatch answers the facts that are exactly `$COCKPIT_PUSH unit-last-ok [--user] UNIT`
// without a shell and a helper process each: one `systemctl show` reads every such unit
// (per user or system manager), and each fact then takes its unit's time from that. The
// value is what the helper would print. Any other command, or one with odd characters in
// the unit name, runs as a shell line as before.
type unitBatch struct{ groups map[bool]*unitGroup } // by: user manager?

// unitGroup is the units of one manager and what systemctl said about them.
type unitGroup struct {
	units []string
	once  sync.Once
	props map[string]map[string]string
	errs  map[string]error
}

var unitNameRe = regexp.MustCompile(`^[A-Za-z0-9@:._][A-Za-z0-9@:._-]*$`)

// parseUnitLastOK reads a fact command that is a single plain unit-last-ok call.
func parseUnitLastOK(command string) (unit string, user, ok bool) {
	f := strings.FieldsFunc(command, func(r rune) bool { return r == ' ' || r == '\t' })
	if len(f) < 3 || f[0] != "$COCKPIT_PUSH" || f[1] != "unit-last-ok" {
		return "", false, false
	}
	f = f[2:]
	if f[0] == "--user" {
		user, f = true, f[1:]
	}
	if len(f) != 1 || !unitNameRe.MatchString(f[0]) {
		return "", false, false
	}
	return f[0], user, true
}

func newUnitBatch(commands map[string]string) *unitBatch {
	b := &unitBatch{groups: map[bool]*unitGroup{false: {}, true: {}}}
	seen := map[string]bool{}
	for _, c := range commands {
		if unit, user, ok := parseUnitLastOK(c); ok && !seen[fmt.Sprint(user, unit)] {
			seen[fmt.Sprint(user, unit)] = true
			b.groups[user].units = append(b.groups[user].units, unit)
		}
	}
	return b
}

func (b *unitBatch) has(command string) (unit string, user, ok bool) {
	return parseUnitLastOK(command)
}

// read is what `cockpit-push unit-last-ok [--user] UNIT` would print, or its error.
func (b *unitBatch) read(ctx context.Context, unit string, user bool) ([]byte, error) {
	g := b.groups[user]
	g.once.Do(func() {
		g.props, g.errs = showEach(ctx, g.units, user)
	})
	if err := g.errs[unit]; err != nil {
		return nil, err
	}
	type result struct {
		t   time.Time
		err error
	}
	done := make(chan result, 1)
	go func() {
		t, err := lastOKFrom(unit, user, g.props[unit])
		done <- result{t, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			return nil, r.err
		}
		return []byte(r.t.Format(time.RFC3339) + "\n"), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// firstLines returns the first two lines of b that aren't blank, then the rest of them.
func firstLines(b []byte) (value, note string, list []string) {
	for _, line := range strings.Split(string(b), "\n") {
		switch line = strings.TrimSpace(line); {
		case line == "":
		case value == "":
			value = line
		case note == "":
			note = line
		default:
			list = append(list, line)
		}
	}
	return value, note, list
}

// lastLog prints, as RFC 3339, the time of the last line in FILE matching REGEXP.
// Lines must start "YYYY-MM-DD HH:MM:SS" in local time.
// A long-failing job logs the last success out of reach, and a rotation takes it away, so
// the newest match is saved in a state file and printed when the log shows none: the age
// then keeps growing, which is what the check's thresholds watch. Only the file's last
// 4 MB are read once something is saved; before that, all of it and FILE.1.
func lastLog(args []string) error {
	if len(args) != 2 {
		return errors.New("usage: last-log FILE REGEXP")
	}
	re, err := regexp.Compile(args[1])
	if err != nil {
		return err
	}
	dir, err := stateDir()
	if err != nil {
		return err
	}
	state := filepath.Join(dir, fmt.Sprintf("last-log.%.16x", sha256.Sum256([]byte(args[0]+"\x00"+args[1]))))
	saved, _ := os.ReadFile(state)
	var tail int64 = 4 << 20
	if len(saved) == 0 {
		tail = 0
	}
	last, err := lastMatch(args[0], re, tail)
	if last == "" && len(saved) == 0 {
		last, _ = lastMatch(args[0]+".1", re, 0)
	}
	if last == "" {
		if t, perr := time.Parse(time.RFC3339, strings.TrimSpace(string(saved))); perr == nil {
			fmt.Println(t.Format(time.RFC3339))
			return nil
		}
		if err != nil {
			return err
		}
		return errors.New("no matching line")
	}
	if len(last) < 19 {
		return fmt.Errorf("matching line has no timestamp: %q", last)
	}
	t, err := time.ParseInLocation("2006-01-02 15:04:05", last[:19], time.Local)
	if err != nil {
		return fmt.Errorf("matching line has no timestamp: %q", cut(last, 200))
	}
	stamp := t.Format(time.RFC3339)
	if strings.TrimSpace(string(saved)) != stamp {
		if err := writeFile(state, []byte(stamp+"\n")); err != nil {
			return err
		}
	}
	fmt.Println(stamp)
	return nil
}

// lastMatch is the last line of path matching re, reading only the last tail bytes when
// tail is above 0. A line is judged on its first 64 KB, however long it is.
func lastMatch(path string, re *regexp.Regexp, tail int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if fi, err := f.Stat(); err == nil && tail > 0 && fi.Size() > tail {
		f.Seek(-tail, io.SeekEnd)
	}
	var last string
	r := bufio.NewReaderSize(f, 64<<10)
	for long := false; ; {
		line, more, err := r.ReadLine()
		if err == io.EOF {
			return last, nil
		}
		if err != nil {
			return last, err
		}
		if !long && re.Match(line) {
			last = string(line)
		}
		long = more
	}
}

// unitLastOK prints, as RFC 3339, when each named oneshot systemd unit last finished cleanly,
// one line per unit in the order given, from one systemctl call. A unit with no clean finish
// on record gets an empty line and is named on stderr; the exit status is then 1. A fact
// takes one unit, since an empty line is not a value.
// systemd only remembers the latest run, so each clean finish is saved in a state file
// and the saved time is printed even after a failed run: a failing job's last_ok then
// ages, which is what its thresholds watch.
func unitLastOK(args []string) error {
	user := len(args) > 0 && args[0] == "--user"
	if user {
		args = args[1:]
	}
	if len(args) == 0 {
		return errors.New("usage: unit-last-ok [--user] UNIT...")
	}
	props, errs := showEach(context.Background(), args, user)
	var bad []string
	for _, unit := range args {
		err := errs[unit]
		var stamp time.Time
		if err == nil {
			stamp, err = lastOKFrom(unit, user, props[unit])
		}
		if err != nil {
			fmt.Println()
			bad = append(bad, err.Error())
			continue
		}
		fmt.Println(stamp.Format(time.RFC3339))
	}
	if len(bad) > 0 {
		return errors.New(strings.Join(bad, "; "))
	}
	return nil
}

// showUnits is systemd's Result and ExecMainExitTimestamp for each unit, from one
// `systemctl show`, keyed by the name asked for. A unit systemd doesn't know has no props.
func showUnits(ctx context.Context, units []string, user bool) (map[string]map[string]string, error) {
	cmdArgs := append([]string{"show", "-p", "Id,Names,Result,ExecMainExitTimestamp", "--timestamp=unix"}, units...)
	if user {
		cmdArgs = append([]string{"--user"}, cmdArgs...)
	}
	out, err := exec.CommandContext(ctx, "systemctl", cmdArgs...).Output()
	if err != nil {
		return nil, fmt.Errorf("systemctl show %s: %w", strings.Join(units, " "), err)
	}
	byID := map[string]map[string]string{} // by Id and by every name
	for _, block := range strings.Split(string(out), "\n\n") {
		props := map[string]string{}
		for _, line := range strings.Split(block, "\n") {
			if k, v, ok := strings.Cut(line, "="); ok {
				props[k] = strings.TrimSpace(v)
			}
		}
		// A unit asked for by an alias (dbus.service) answers under its own Id.
		for _, name := range strings.Fields(props["Id"] + " " + props["Names"]) {
			if _, taken := byID[name]; !taken {
				byID[name] = props
			}
		}
	}
	props := map[string]map[string]string{}
	for _, u := range units {
		if p, ok := byID[u]; ok {
			props[u] = p
		} else if p, ok := byID[u+".service"]; ok {
			props[u] = p
		}
	}
	return props, nil
}

// showEach is showUnits, and when one call for several units fails (systemctl refuses the
// whole call for one invalid name) it asks about each unit alone, so only that unit fails.
func showEach(ctx context.Context, units []string, user bool) (map[string]map[string]string, map[string]error) {
	errs := map[string]error{}
	props, err := showUnits(ctx, units, user)
	if err == nil {
		return props, errs
	}
	if len(units) == 1 {
		errs[units[0]] = err
		return nil, errs
	}
	props = map[string]map[string]string{}
	for _, u := range units {
		one, err := showUnits(ctx, []string{u}, user)
		if err != nil {
			errs[u] = err
			continue
		}
		props[u] = one[u]
	}
	return props, errs
}

// lastOK is when unit last finished cleanly, from systemd or the state file.
func lastOK(unit string, user bool) (time.Time, error) {
	props, err := showUnits(context.Background(), []string{unit}, user)
	if err != nil {
		return time.Time{}, err
	}
	return lastOKFrom(unit, user, props[unit])
}

// lastOKFrom is lastOK given what systemctl said about the unit.
func lastOKFrom(unit string, user bool, props map[string]string) (time.Time, error) {
	dir, err := stateDir()
	if err != nil {
		return time.Time{}, err
	}
	state := filepath.Join(dir, "last-ok."+unit)
	var exited time.Time
	if props["Result"] == "success" && strings.HasPrefix(props["ExecMainExitTimestamp"], "@") {
		if secs, err := strconv.ParseInt(props["ExecMainExitTimestamp"][1:], 10, 64); err == nil && secs > 0 {
			exited = time.Unix(secs, 0)
		}
	}
	// systemd unloads an idle unit between runs and then reports no exit time at all
	// (a unit that runs every minute would read as late).
	// The journal's last "Finished" line still says when it last ran cleanly.
	if exited.IsZero() {
		exited, _ = journalFinished(unit, user)
	}
	// A saved stamp later than now (written while the clock was ahead) is dropped, or the job
	// would read as recently OK until real time caught up with it.
	saved, savedErr := readStamp(state)
	if savedErr == nil && saved.After(time.Now()) {
		saved, savedErr = time.Time{}, errors.New("a saved stamp later than now")
	}
	if !exited.IsZero() && (savedErr != nil || exited.After(saved)) {
		if err := writeFile(state, []byte(exited.UTC().Format(time.RFC3339)+"\n")); err != nil {
			return time.Time{}, err
		}
		return exited.UTC().Truncate(time.Second), nil
	}
	if savedErr != nil {
		// systemd forgets a job's last run at boot. Before the state file exists, the
		// journal's last "Finished" line for the unit says when it last ran cleanly.
		t, jerr := journalFinished(unit, user)
		if jerr != nil {
			return time.Time{}, fmt.Errorf("%s has no clean finish on record", unit)
		}
		stamp := t.UTC().Format(time.RFC3339)
		if err := writeFile(state, []byte(stamp+"\n")); err != nil {
			return time.Time{}, err
		}
		return t, nil
	}
	return saved, nil
}

// readStamp reads an RFC 3339 time from a state file.
func readStamp(path string) (time.Time, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return time.Time{}, err
	}
	return time.Parse(time.RFC3339, strings.TrimSpace(string(data)))
}

// journalFinished is when the journal last logged systemd's "Finished <unit>" line,
// which it writes when a oneshot job exits cleanly.
func journalFinished(unit string, user bool) (time.Time, error) {
	args := []string{"-u", unit, "-g", "^Finished ", "-n", "1", "-o", "short-unix", "--no-pager", "-q"}
	if user {
		args = append([]string{"--user"}, args...)
	}
	out, err := exec.Command("journalctl", args...).Output()
	if err != nil {
		return time.Time{}, err
	}
	f := strings.Fields(string(out))
	if len(f) == 0 {
		return time.Time{}, errors.New("no Finished line")
	}
	secs, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(int64(secs), 0), nil
}

// missedGrace is how long a scheduled run has to finish before it counts as missed.
const missedGrace = 30 * time.Minute

// weekdayMissed prints how many Mon-Fri runs at HH:MM (local time) have come due since
// UNIT last finished cleanly, then a note saying when that was. A job that only runs on
// weekdays reads 0 all weekend, where the age of its last run would cross a threshold.
func weekdayMissed(args []string, now time.Time) error {
	user := len(args) == 3 && args[0] == "--user"
	if user {
		args = args[1:]
	}
	if len(args) != 2 {
		return errors.New("usage: weekday-missed [--user] UNIT HH:MM")
	}
	at, err := time.Parse("15:04", args[1])
	if err != nil {
		return fmt.Errorf("%q: want HH:MM", args[1])
	}
	last, err := lastOK(args[0], user)
	if err != nil {
		return err
	}
	last = last.In(time.Local)
	fmt.Println(missedWeekdayRuns(last, now.In(time.Local), at.Hour(), at.Minute()))
	fmt.Println("last OK " + last.Format("Mon 3:04 PM"))
	return nil
}

// missedWeekdayRuns counts the Mon-Fri hh:mm slots after last that were due, with the
// grace, by now.
func missedWeekdayRuns(last, now time.Time, hh, mm int) int {
	n := 0
	day := time.Date(last.Year(), last.Month(), last.Day(), hh, mm, 0, 0, last.Location())
	for ; !day.Add(missedGrace).After(now); day = day.AddDate(0, 0, 1) {
		if wd := day.Weekday(); wd == time.Saturday || wd == time.Sunday {
			continue
		}
		if day.After(last) {
			n++
		}
	}
	return n
}

func stateDir() (string, error) {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".local", "state")
	}
	dir := filepath.Join(base, "cockpit-push")
	return dir, os.MkdirAll(dir, 0o755)
}

func plural(n int, noun string) string {
	switch {
	case n == 1:
		return "1 " + noun
	case strings.HasSuffix(noun, "ch"):
		return fmt.Sprintf("%d %ses", n, noun)
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// cut shortens s to at most n bytes without splitting a character.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}
