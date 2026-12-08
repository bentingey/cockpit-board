package main

// btrfs scrub: when a machine's btrfs mounts last scrubbed cleanly, and whether the newest scrub of
// each went wrong, for a btrfs machine's scrub checks.
//
//	cockpit-push scrub last-ok MOUNT...    the older of the mounts' newest clean finishes
//	cockpit-push scrub problems MOUNT...   how many mounts' newest scrub went wrong
//
// Both always print: a scrub that found errors, was aborted, was cut off by sleep or can't
// be read is a value, never silence. btrfs only remembers the newest scrub, so each clean
// finish is saved and last-ok keeps printing it while a later one runs or fails. A mount
// with no clean finish on record reads as 1970, so its age is past any threshold. The
// scrubs themselves are read, not the unit: with a bad BTRFS_SCRUB_MOUNTPOINTS the unit
// succeeds without scrubbing. A mount's status is read with sudo at most
// every 10 minutes, one reading for both facts (cached); a read that failed is tried again.

import (
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func scrub(args []string) error {
	if len(args) < 2 || (args[0] != "last-ok" && args[0] != "problems") {
		return errors.New("usage: scrub last-ok|problems MOUNT...")
	}
	dir, err := stateDir()
	if err != nil {
		return err
	}
	var oldest time.Time
	var never, problems []string
	for i, mount := range args[1:] {
		out, runErr := cached("scrub-status."+url.PathEscape(mount), sudoMaxAge, func() ([]byte, error) {
			return scrubRead(mount)
		})
		finished, problem := scrubStatus(string(out))
		if runErr != nil {
			finished, problem = time.Time{}, "status can't be read"
		}
		if problem != "" {
			problems = append(problems, mount+": "+problem)
		}
		state := filepath.Join(dir, "scrub-ok."+url.PathEscape(mount))
		saved, _ := readStamp(state)
		if saved.After(time.Now()) {
			saved = time.Time{} // written while the clock was ahead: it would read as a recent scrub
		}
		if finished.After(saved) {
			saved = finished
			if err := writeFile(state, []byte(saved.Format(time.RFC3339)+"\n")); err != nil {
				return err
			}
		}
		if saved.IsZero() {
			never = append(never, mount)
			saved = time.Unix(0, 0)
		}
		if i == 0 || saved.Before(oldest) {
			oldest = saved
		}
	}
	if args[0] == "problems" {
		fmt.Println(len(problems))
		if len(problems) > 0 {
			fmt.Println(strings.Join(problems, "; "))
		}
		return nil
	}
	fmt.Println(oldest.UTC().Format(time.RFC3339))
	if len(never) > 0 {
		fmt.Println("no clean scrub on record for " + strings.Join(never, " and "))
	}
	return nil
}

// scrubRead runs `btrfs scrub status MOUNT`, trying up to five times. btrfs locks the status
// file while it reads it and a second reader exits 1 ("failed to open status file: Resource
// temporarily unavailable"); last-ok and problems run at the same moment, so one of them often
// lost that race and the row flapped to "status can't be read".
func scrubRead(mount string) ([]byte, error) {
	var out []byte
	var err error
	for try := 0; try < 5; try++ {
		if try > 0 {
			time.Sleep(time.Duration(100*try) * time.Millisecond)
		}
		out, err = exec.Command("sudo", "-n", "btrfs", "scrub", "status", mount).Output()
		if err == nil {
			return out, nil
		}
	}
	return out, err
}

// scrubStatus reads `btrfs scrub status` output: when the scrub finished if it finished
// cleanly, and what is wrong with it if anything is. A running scrub with no errors so
// far is neither.
func scrubStatus(out string) (finished time.Time, problem string) {
	o := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(l, ":"); ok {
			o[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	status, summary := o["Status"], o["Error summary"]
	switch {
	case summary != "" && summary != "no errors found":
		return time.Time{}, "found errors (" + summary + ")"
	case status == "running":
		return time.Time{}, ""
	case status == "":
		return time.Time{}, "no scrub on record"
	case status != "finished":
		return time.Time{}, "the last scrub was " + status
	case summary == "":
		return time.Time{}, "no error summary"
	}
	started := o["Scrub resumed"]
	if started == "" {
		started = o["Scrub started"]
	}
	t, err := time.ParseInLocation("Mon Jan _2 15:04:05 2006", started, time.Local)
	var d time.Duration
	parts := strings.Split(o["Duration"], ":")
	for _, p := range parts {
		n, perr := strconv.Atoi(p)
		if perr != nil {
			err = perr
		}
		d = d*60 + time.Duration(n)*time.Second
	}
	if err != nil || len(parts) != 3 {
		return time.Time{}, "its finish time can't be read"
	}
	return t.Add(d), ""
}
