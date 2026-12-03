package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"cockpit/api/internal/config"
	"cockpit/api/internal/engine"
)

// maintenanceCap is the longest a window runs, so a forgotten one can't hide a real
// outage for long.
const maintenanceCap = 24 * time.Hour

const maintenanceUsage = `usage:
  cockpit maintenance start <duration> <row or machine>...   e.g. start 15m games/GAME gamebox
  cockpit maintenance end [row or machine]...                no names ends every window
  cockpit maintenance list`

// maintenancePath is the store, beside checks.yaml: the command writes it as the user, the
// service only reads it.
func maintenancePath(checks string) string {
	return filepath.Join(filepath.Dir(checks), "maintenance.json")
}

// window is one target's entry in the store. Since is when its unbroken cover began: a
// renewal keeps it.
type window struct {
	Since time.Time `json:"since"`
	Until time.Time `json:"until"`
}

// capped reports whether w stays within maintenanceCap. The store is a file anything
// running as the user can write, so the cap is checked on reading, not only by "start". The
// minute allows for a board built just before the command wrote.
func (w window) capped(now time.Time) bool {
	return !w.Since.IsZero() && w.Until.Sub(w.Since) <= maintenanceCap && w.Until.Sub(now) <= maintenanceCap+time.Minute
}

// readMaintenance reads the windows that may cover something now. An open window past
// the cap covers nothing and is reported in the error; the others still count.
func readMaintenance(path string, now time.Time) (engine.Maintenance, error) {
	store, err := readStore(path)
	if err != nil {
		return nil, err
	}
	m := engine.Maintenance{}
	var over []string
	for _, t := range slices.Sorted(maps.Keys(store)) {
		switch w := store[t]; {
		case !now.Before(w.Until):
		case !w.capped(now):
			over = append(over, t)
		default:
			m[t] = w.Until
		}
	}
	if len(over) > 0 {
		err = fmt.Errorf("%s: ignored %s: more than 24h of cover, or no start", path, strings.Join(over, ", "))
	}
	return m, err
}

// readStore reads the store as written. No file is no window.
func readStore(path string) (map[string]window, error) {
	m := map[string]window{}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return m, nil
}

// changeMaintenance rewrites the store under a lock, dropping windows that are over. The
// new file replaces the old in one step, so the service never reads half of one.
func changeMaintenance(path string, now time.Time, change func(map[string]window) error) error {
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	m, err := readStore(path)
	if err != nil {
		return err
	}
	maps.DeleteFunc(m, func(_ string, w window) bool { return !now.Before(w.Until) })
	if err := change(m); err != nil {
		return err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return err
	}
	// The service runs as another user: readable whatever the caller's umask is.
	if err := os.Chmod(tmp, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// defaultChecks is the checks.yaml beside the binary (so the command works from any directory on
// the cockpit's host), else the one here.
func defaultChecks() string {
	if exe, err := os.Executable(); err == nil {
		if p := filepath.Join(filepath.Dir(exe), "checks.yaml"); exists(p) {
			return p
		}
	}
	return "checks.yaml"
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// maintenance is the "cockpit maintenance" command. It runs on the cockpit's own host:
// there is deliberately no HTTP route that opens a window.
func maintenance(args []string, out io.Writer, now time.Time) error {
	flags := flag.NewFlagSet("maintenance", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	checks := flags.String("checks", defaultChecks(), "check definitions; the store is beside them")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("%w\n%s", err, maintenanceUsage)
	}
	args = flags.Args()
	applySettings(*checks) // the times it prints are in the board's zone
	if len(args) == 0 {
		return errors.New(maintenanceUsage)
	}
	path := maintenancePath(*checks)
	verb, args := args[0], args[1:]
	switch verb {
	case "start":
		if len(args) < 2 {
			return errors.New(maintenanceUsage)
		}
		length, err := config.ParseDuration(args[0])
		if err != nil {
			return fmt.Errorf("duration %q: %w", args[0], err)
		}
		if length <= 0 || length > maintenanceCap {
			return fmt.Errorf("duration %q: more than nothing and at most 24h", args[0])
		}
		rows, err := config.Load(*checks)
		if err != nil {
			return err
		}
		known := map[string]bool{}
		for _, r := range rows {
			known[r.ID] = true
			for _, c := range r.Checks {
				if c.Machine != "" {
					known[c.Machine] = true
				}
			}
		}
		// All or none: a typo must not leave half the work unannounced.
		for _, t := range args[1:] {
			if !known[t] {
				return fmt.Errorf("%q is no row (group/NAME) or machine in %s", t, *checks)
			}
		}
		start := now.UTC().Truncate(time.Second)
		end := now.Add(length).UTC().Truncate(time.Second)
		if err := changeMaintenance(path, now, func(m map[string]window) error {
			next := map[string]window{}
			for _, t := range args[1:] {
				w := window{start, end}
				// Still covered: this is a renewal, and the cap counts from the first start.
				if old, ok := m[t]; ok && old.capped(now) {
					w.Since = old.Since
				}
				if w.Until.Sub(w.Since) > maintenanceCap {
					return fmt.Errorf("%q has been covered since %s; cover ends by %s at the latest (24h)", t, boardTime(w.Since), boardTime(w.Since.Add(maintenanceCap)))
				}
				next[t] = w
			}
			maps.Copy(m, next)
			return nil
		}); err != nil {
			return err
		}
		for _, t := range args[1:] {
			fmt.Fprintf(out, "%s: maintenance until %s\n", t, boardTime(end))
		}
		return nil
	case "end":
		return changeMaintenance(path, now, func(m map[string]window) error {
			targets := args
			if len(targets) == 0 {
				targets = slices.Sorted(maps.Keys(m))
			}
			for _, t := range targets {
				if _, ok := m[t]; !ok {
					return fmt.Errorf("%q has no open window", t)
				}
			}
			for _, t := range targets {
				delete(m, t)
				fmt.Fprintf(out, "%s: maintenance ended\n", t)
			}
			if len(targets) == 0 {
				fmt.Fprintln(out, "no open windows")
			}
			return nil
		})
	case "list":
		if len(args) > 0 {
			return errors.New(maintenanceUsage)
		}
		m, err := readStore(path)
		if err != nil {
			return err
		}
		open := 0
		for _, t := range slices.Sorted(maps.Keys(m)) {
			w := m[t]
			if !now.Before(w.Until) {
				continue
			}
			if w.capped(now) {
				fmt.Fprintf(out, "%s: maintenance until %s\n", t, boardTime(w.Until))
			} else {
				fmt.Fprintf(out, "%s: ignored, covers nothing (until %s is more than 24h of cover, or no start)\n", t, boardTime(w.Until))
			}
			open++
		}
		if open == 0 {
			fmt.Fprintln(out, "no open windows")
		}
		return nil
	}
	return errors.New(maintenanceUsage)
}

func boardTime(t time.Time) string { return t.In(engine.Zone).Format("Mon Jan 2 3:04 PM MST") }

// maintenanceEnd is when the last window covering a row or one of its checks ends.
func maintenanceEnd(row engine.Row) *time.Time {
	end := row.Maintenance
	for _, p := range row.Parts {
		if p.Maintenance != nil && (end == nil || p.Maintenance.After(*end)) {
			end = p.Maintenance
		}
	}
	return end
}
