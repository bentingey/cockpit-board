package main

// disk-health: whether each named disk still passes SMART, for a disk health row.
//
//	cockpit-push disk-health nvme=/dev/disk/by-id/nvme-X backup=/dev/disk/by-id/usb-Y
//
// Prints how many disks are not clean, then a note naming them. A disk is not clean when
// SMART's overall assessment isn't PASSED, or it shows the first signs of one that will
// stop: an NVMe critical warning or media errors, or an ATA disk with reallocated,
// pending or uncorrectable sectors. Those counts start at zero on a healthy disk, so any
// rise shows up with no stored history. A disk smartctl gives no assessment for (gone, or
// smartctl refused) counts too, and the others are still read.

import (
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

func diskHealth(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: disk-health [NAME=]DEVICE...")
	}
	var bad []string
	for _, arg := range args {
		name, dev, ok := strings.Cut(arg, "=")
		if !ok {
			name, dev = strings.TrimPrefix(arg, "/dev/"), arg
		}
		// smartctl's exit status is a bit mask that also reports a disk's own findings, so
		// the output is what counts. Only a missing assessment line means it didn't read.
		out, _ := exec.Command("sudo", "-n", "smartctl", "-H", "-A", dev).Output()
		problem, err := smartProblem(string(out))
		if err != nil {
			problem = "can't be read"
		}
		if problem != "" {
			bad = append(bad, name+" "+problem)
		}
	}
	fmt.Println(len(bad))
	if len(bad) > 0 {
		fmt.Println(strings.Join(bad, "; "))
	}
	return nil
}

var (
	smartAssessment = regexp.MustCompile(`(?m)^SMART overall-health self-assessment test result:\s*(\S+)`)
	smartATARow     = regexp.MustCompile(`(?m)^\s*\d+\s+(Reallocated_Sector_Ct|Current_Pending_Sector|Offline_Uncorrectable)\s+.*?(\d+)\s*(?:\(.*\))?\s*$`)
	smartNVMeRow    = regexp.MustCompile(`(?m)^(Critical Warning|Media and Data Integrity Errors):\s+(\S+)`)
)

// smartProblem reads `smartctl -H -A` output and says what is wrong in a few words, or ""
// when the disk is clean. It returns an error when the output has no assessment.
func smartProblem(out string) (string, error) {
	m := smartAssessment.FindStringSubmatch(out)
	if m == nil {
		return "", fmt.Errorf("smartctl gave no health assessment")
	}
	var parts []string
	if m[1] != "PASSED" && m[1] != "OK" {
		parts = append(parts, "health "+m[1])
	}
	for _, r := range smartATARow.FindAllStringSubmatch(out, -1) {
		if n, err := strconv.Atoi(r[2]); err == nil && n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", strings.ToLower(strings.ReplaceAll(r[1], "_", " ")), n))
		}
	}
	for _, r := range smartNVMeRow.FindAllStringSubmatch(out, -1) {
		n, err := strconv.ParseInt(strings.ReplaceAll(r[2], ",", ""), 0, 64)
		if err == nil && n > 0 {
			parts = append(parts, fmt.Sprintf("%s %s", strings.ToLower(r[1]), r[2]))
		}
	}
	return strings.Join(parts, ", "), nil
}
