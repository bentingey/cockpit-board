package main

// Software updates: how long a machine has had updates waiting, security updates waiting,
// or a reboot waiting, and how long a newer release of a pinned app has been out. Each
// prints, as RFC 3339, when that condition was first seen (or now, when it isn't true),
// so a check compares its age: "updates waiting for over 30 days". A note says what waits.
//
//	cockpit-push updates pending|security|reboot
//	cockpit-push release-behind OWNER/REPO CURRENT

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// updatesMaxAge is how long a measurement is reused. The push runs every minute and the
// package tools read only their local caches, which the OS refreshes on its own schedule
// (dnf-makecache, apt's daily update, macOS's background check).
const updatesMaxAge = 10 * time.Minute

type updateState struct {
	CheckedAt time.Time            `json:"checked_at"`
	Notes     map[string]string    `json:"notes"`              // per condition; empty when it isn't true
	Since     map[string]time.Time `json:"since"`              // when each true condition was first seen
	Measured  map[string]bool      `json:"measured"`           // conditions this OS can tell at all
	BrokenAt  time.Time            `json:"broken_at,omitzero"` // when an unreadable state was set aside
}

// updatesBrokenFor is how long an unreadable state is reported: all three facts of the
// push that found it, and none of the next one's.
const updatesBrokenFor = 30 * time.Second

// loadUpdates reads the saved state; no file is an empty one. A file that won't parse holds
// the "waiting since" clocks, so it is kept as path.bad and the facts fail for that push
// (UNKNOWN) before the clocks start over, rather than quietly reading as just begun.
func loadUpdates(path string, now time.Time) (updateState, error) {
	var s updateState
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if json.Unmarshal(data, &s) != nil {
		if err := writeFile(path+".bad", data); err != nil {
			return s, err
		}
		s = updateState{BrokenAt: now}
		marker, _ := json.Marshal(s)
		if err := writeFile(path, marker); err != nil {
			return s, err
		}
	}
	if age := now.Sub(s.BrokenAt); !s.BrokenAt.IsZero() && age >= 0 && age < updatesBrokenFor {
		return s, fmt.Errorf("%s couldn't be read, so the waiting-since times start over; the old file is %s.bad", path, path)
	}
	return s, nil
}

type updateReport struct {
	notes    map[string]string // condition -> note; a condition present is true
	measured []string
}

func updates(args []string, now time.Time) error {
	if len(args) != 1 || (args[0] != "pending" && args[0] != "security" && args[0] != "reboot") {
		return errors.New("usage: updates pending|security|reboot")
	}
	dir, err := stateDir()
	if err != nil {
		return err
	}
	// The three facts run at once; one of them measures, the others wait and reuse it.
	lock, err := os.OpenFile(filepath.Join(dir, "updates.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	path := filepath.Join(dir, "updates.json")
	s, err := loadUpdates(path, now)
	if err != nil {
		return err
	}
	if s.CheckedAt.IsZero() || now.Sub(s.CheckedAt) > updatesMaxAge || now.Before(s.CheckedAt) {
		r, err := measureUpdates()
		if err != nil {
			return err
		}
		s = advance(s, r, now)
		data, _ := json.MarshalIndent(s, "", "  ")
		if err := writeFile(path, data); err != nil {
			return err
		}
	}
	if !s.Measured[args[0]] {
		return fmt.Errorf("this machine can't tell %s", args[0])
	}
	since, ok := s.Since[args[0]]
	if !ok {
		since = now
	}
	fmt.Println(since.UTC().Format(time.RFC3339))
	if n := s.Notes[args[0]]; n != "" {
		fmt.Println(n)
	}
	return nil
}

// advance folds a new measurement into the state: a condition that turned true starts
// its clock now, one still true keeps its start, one that ended drops it.
func advance(old updateState, r updateReport, now time.Time) updateState {
	s := updateState{CheckedAt: now, Notes: map[string]string{}, Since: map[string]time.Time{}, Measured: map[string]bool{}}
	for _, m := range r.measured {
		s.Measured[m] = true
	}
	for cond, note := range r.notes {
		s.Notes[cond] = note
		if t, ok := old.Since[cond]; ok {
			s.Since[cond] = t
		} else {
			s.Since[cond] = now
		}
	}
	return s
}

func measureUpdates() (updateReport, error) {
	switch {
	case runtime.GOOS == "darwin":
		return measureMac()
	case haveCmd("dnf"):
		return measureDnf()
	case fileExists("/usr/lib/update-notifier/apt-check"):
		return measureApt()
	}
	return updateReport{}, errors.New("no package tool this knows")
}

func measureDnf() (updateReport, error) {
	r := updateReport{notes: map[string]string{}, measured: []string{"pending", "security", "reboot"}}
	all, err := dnfCheck()
	if err != nil {
		return r, err
	}
	sec, err := dnfCheck("--security")
	if err != nil {
		return r, err
	}
	if all > 0 {
		r.notes["pending"] = summary(all, sec)
	}
	if sec > 0 {
		r.notes["security"] = plural(sec, "security update")
	}
	// Without the installed and the running kernel, "no reboot waits" would be a guess: the
	// measurement fails instead, so the facts read UNKNOWN for this push.
	out, err := exec.Command("rpm", "-q", "--last", "kernel-core").Output()
	if err != nil {
		return r, fmt.Errorf("rpm -q --last kernel-core: %w", err)
	}
	if strings.TrimSpace(string(out)) == "" {
		return r, errors.New("rpm -q --last kernel-core listed no kernel")
	}
	running, err := uname()
	if err != nil {
		return r, err
	}
	if note := kernelReboot(string(out), running); note != "" {
		r.notes["reboot"] = note
	}
	return r, nil
}

// dnfCheck counts the packages `dnf check-update` lists from its cache. It exits 100
// when there are updates, 0 when there are none.
func dnfCheck(extra ...string) (int, error) {
	args := append([]string{"check-update", "-q", "-C"}, extra...)
	out, err := exec.Command("dnf", args...).Output()
	var ee *exec.ExitError
	if err != nil && !(errors.As(err, &ee) && ee.ExitCode() == 100) {
		return 0, fmt.Errorf("dnf check-update: %w", err)
	}
	return countDnfPackages(string(out)), nil
}

// countDnfPackages counts the "name.arch version repo" lines, stopping at dnf's
// "Obsoleting packages" section, which repeats packages already listed.
func countDnfPackages(out string) int {
	n := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "Obsoleting") {
			break
		}
		f := strings.Fields(line)
		if len(f) == 3 && strings.Contains(f[0], ".") && strings.ContainsAny(f[1], "0123456789") {
			n++
		}
	}
	return n
}

// kernelReboot says why a reboot waits when the newest installed kernel isn't the one
// running. rpm -q --last lists the newest install first.
func kernelReboot(rpmLast, running string) string {
	first := strings.Fields(strings.SplitN(rpmLast, "\n", 2)[0])
	if len(first) == 0 || running == "" {
		return ""
	}
	newest := strings.TrimPrefix(first[0], "kernel-core-")
	if newest == running {
		return ""
	}
	return "kernel " + shortKernel(newest) + " installed, " + shortKernel(running) + " running"
}

func shortKernel(v string) string {
	if i := strings.Index(v, "-"); i > 0 {
		return v[:i]
	}
	return v
}

func measureApt() (updateReport, error) {
	r := updateReport{notes: map[string]string{}, measured: []string{"pending", "security", "reboot"}}
	// apt-check prints "UPGRADES;SECURITY" on stderr.
	cmd := exec.Command("/usr/lib/update-notifier/apt-check")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return r, fmt.Errorf("apt-check: %w", err)
	}
	all, sec, ok := parseAptCheck(stderr.String())
	if !ok {
		return r, fmt.Errorf("apt-check printed %q", stderr.String())
	}
	if all > 0 {
		r.notes["pending"] = summary(all, sec)
	}
	if sec > 0 {
		r.notes["security"] = plural(sec, "security update")
	}
	if fileExists("/var/run/reboot-required") {
		note := "reboot required"
		if pk, err := os.ReadFile("/var/run/reboot-required.pkgs"); err == nil {
			if f := strings.Fields(string(pk)); len(f) > 0 {
				note += " (" + strings.Join(uniq(f), ", ") + ")"
			}
		}
		r.notes["reboot"] = note
	}
	return r, nil
}

func parseAptCheck(s string) (all, sec int, ok bool) {
	a, b, found := strings.Cut(strings.TrimSpace(s), ";")
	if !found {
		return 0, 0, false
	}
	all, err1 := strconv.Atoi(a)
	sec, err2 := strconv.Atoi(b)
	return all, sec, err1 == nil && err2 == nil
}

// measureMac reads the updates macOS's own background check found, leaving out major
// upgrades (a new macOS is the owner's call, not a backlog), plus Homebrew's outdated packages
// as of its last update. Apple ships its security fixes in these point releases, so they
// count as security updates. macOS has no reboot-pending flag to read.
func measureMac() (updateReport, error) {
	r := updateReport{notes: map[string]string{}, measured: []string{"pending", "security"}}
	// A failed tool or a reply that won't parse fails the measurement, so the counts are
	// never pushed as a clean zero they didn't read.
	cmd := exec.Command("plutil", "-extract", "RecommendedUpdates", "json", "-o", "-",
		"/Library/Preferences/com.apple.SoftwareUpdate.plist")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var names []string
	switch {
	case err != nil && plutilNoKey(string(out)+stderr.String()):
		// No RecommendedUpdates key: macOS has no update waiting.
	case err != nil:
		return r, fmt.Errorf("plutil RecommendedUpdates: %w: %s", err, strings.TrimSpace(string(out)+stderr.String()))
	default:
		if names, err = macUpdates(out); err != nil {
			return r, err
		}
	}
	brew := 0
	if fileExists(brewPath) {
		cmd := exec.Command(brewPath, "outdated", "--quiet")
		cmd.Env = append(os.Environ(), "HOMEBREW_NO_AUTO_UPDATE=1", "HOMEBREW_NO_ANALYTICS=1")
		out, err := cmd.Output()
		if err != nil {
			return r, fmt.Errorf("brew outdated: %w", err)
		}
		brew = len(strings.Fields(string(out)))
	}
	var parts []string
	if len(names) > 0 {
		parts = append(parts, strings.Join(names, ", "))
		r.notes["security"] = strings.Join(names, ", ")
	}
	if brew > 0 {
		parts = append(parts, plural(brew, "Homebrew package"))
	}
	if len(parts) > 0 {
		r.notes["pending"] = strings.Join(parts, "; ")
	}
	return r, nil
}

// brewPath is where Homebrew lives on an Apple silicon Mac (a test points it elsewhere).
var brewPath = "/opt/homebrew/bin/brew"

// plutilNoKey says plutil's answer is that the key is absent, which is how macOS says no
// update waits. Its text, from Apple's plutil (exit 1): "Could not extract value, error: No
// value at that key path or invalid key path: RecommendedUpdates". Not yet read on a real Mac.
func plutilNoKey(answer string) bool {
	return strings.Contains(answer, "No value at that key path")
}

func macUpdates(plistJSON []byte) ([]string, error) {
	var list []struct {
		Identifier string `json:"Identifier"`
		Name       string `json:"Display Name"`
		Version    string `json:"Display Version"`
	}
	if err := json.Unmarshal(plistJSON, &list); err != nil {
		return nil, fmt.Errorf("plutil's RecommendedUpdates won't parse: %w", err)
	}
	var names []string
	for _, u := range list {
		if strings.Contains(u.Identifier, "_major") {
			continue
		}
		name := u.Name
		if u.Version != "" && !strings.Contains(name, u.Version) {
			name += " " + u.Version
		}
		names = append(names, name)
	}
	return names, nil
}

func summary(all, sec int) string {
	s := plural(all, "update")
	if sec > 0 {
		s += fmt.Sprintf(" (%d security)", sec)
	}
	return s
}

// releaseMaxAge is how long a GitHub answer is reused: the API allows 60 calls an hour
// without a token, and a release a few hours late costs nothing.
const releaseMaxAge = 6 * time.Hour

// releaseStaleMax is how long an old answer stands while GitHub doesn't answer: after
// that the check fails rather than read up to date on a list nobody refreshed.
const releaseStaleMax = 3 * 24 * time.Hour

// fetchRelease asks GitHub; a variable so the tests can stand in for it.
var fetchRelease = fetchReleases

type ghRelease struct {
	Tag        string    `json:"tag_name"`
	Draft      bool      `json:"draft"`
	Prerelease bool      `json:"prerelease"`
	Published  time.Time `json:"published_at"`
}

// releaseBehind prints when the first release newer than CURRENT came out (or now, when
// none is newer), and a note naming the newest.
func releaseBehind(args []string, now time.Time) error {
	if len(args) != 2 || !strings.Contains(args[0], "/") {
		return errors.New("usage: release-behind OWNER/REPO CURRENT")
	}
	repo, current := args[0], args[1]
	if _, ok := parseVersion(current); !ok {
		return fmt.Errorf("current version %q isn't numbered", current)
	}
	rels, err := cachedReleases(repo, now)
	if err != nil {
		return err
	}
	since, newest, ok := behind(rels, current)
	if !ok {
		fmt.Println(now.UTC().Format(time.RFC3339))
		return nil
	}
	fmt.Println(since.UTC().Format(time.RFC3339))
	fmt.Printf("%s is out, running %s\n", strings.TrimPrefix(newest, "v"), strings.TrimPrefix(current, "v"))
	return nil
}

func behind(rels []ghRelease, current string) (since time.Time, newest string, ok bool) {
	cur, _ := parseVersion(current)
	var best []int
	for _, r := range rels {
		v, good := parseVersion(r.Tag)
		if r.Draft || r.Prerelease || !good || compareVersions(v, cur) <= 0 {
			continue
		}
		if !ok || r.Published.Before(since) {
			since = r.Published
		}
		if !ok || compareVersions(v, best) > 0 {
			best, newest = v, r.Tag
		}
		ok = true
	}
	return since, newest, ok
}

func cachedReleases(repo string, now time.Time) ([]ghRelease, error) {
	dir, err := stateDir()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "releases."+strings.ReplaceAll(repo, "/", "_")+".json")
	fi, statErr := os.Stat(path)
	if statErr != nil || now.Sub(fi.ModTime()) > releaseMaxAge {
		if data, err := fetchRelease(repo); err == nil {
			if err := writeFile(path, data); err != nil {
				return nil, err
			}
		} else if statErr != nil || now.Sub(fi.ModTime()) > releaseStaleMax {
			return nil, err
		} // else: GitHub didn't answer; the old answer stands for up to releaseStaleMax
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rels []ghRelease
	if err := json.Unmarshal(data, &rels); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return rels, nil
}

func fetchReleases(repo string) ([]byte, error) {
	client := &http.Client{Timeout: 10 * time.Second}
	req, _ := http.NewRequest(http.MethodGet, "https://api.github.com/repos/"+repo+"/releases?per_page=30", nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "cockpit-push")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("github %s: %s", repo, resp.Status)
	}
	var raw json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// parseVersion reads "2026.10.4", "1.37.5" or "v2.11.7". Anything else, such as a beta
// ("2026.11.0b1"), isn't a plain release.
func parseVersion(s string) ([]int, bool) {
	s = strings.TrimPrefix(s, "v")
	parts := strings.Split(s, ".")
	v := make([]int, len(parts))
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil, false
		}
		v[i] = n
	}
	return v, len(v) > 0
}

func compareVersions(a, b []int) int {
	for i := 0; i < len(a) || i < len(b); i++ {
		var x, y int
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

func haveCmd(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// uname is the running kernel's release, from uname -r.
func uname() (string, error) {
	out, err := exec.Command("uname", "-r").Output()
	if err != nil {
		return "", fmt.Errorf("uname -r: %w", err)
	}
	if r := strings.TrimSpace(string(out)); r != "" {
		return r, nil
	}
	return "", errors.New("uname -r printed nothing")
}

func uniq(xs []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}
