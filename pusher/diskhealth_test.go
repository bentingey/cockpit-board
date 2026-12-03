package main

import (
	"strings"
	"testing"
)

const nvmeClean = `=== START OF SMART DATA SECTION ===
SMART overall-health self-assessment test result: PASSED

SMART/Health Information (NVMe Log 0x02)
Critical Warning:                   0x00
Percentage Used:                    10%
Unsafe Shutdowns:                   114
Media and Data Integrity Errors:    0
Error Information Log Entries:      7
`

const ataClean = `=== START OF READ SMART DATA SECTION ===
SMART overall-health self-assessment test result: PASSED
ID# ATTRIBUTE_NAME          FLAG     VALUE WORST THRESH TYPE      UPDATED  WHEN_FAILED RAW_VALUE
  5 Reallocated_Sector_Ct   0x0033   200   200   140    Pre-fail  Always       -       0
  9 Power_On_Hours          0x0032   099   099   000    Old_age   Always       -       1387
196 Reallocated_Event_Count 0x0032   200   200   000    Old_age   Always       -       0
197 Current_Pending_Sector  0x0032   200   200   000    Old_age   Always       -       0
198 Offline_Uncorrectable   0x0030   100   253   000    Old_age   Offline      -       0
`

func TestSmartProblem(t *testing.T) {
	for _, tc := range []struct {
		name, out, want string
		err             bool
	}{
		{"nvme clean", nvmeClean, "", false},
		{"ata clean", ataClean, "", false},
		{"failed", "SMART overall-health self-assessment test result: FAILED!\n", "health FAILED!", false},
		{"nvme media errors", strings.ReplaceAll(nvmeClean, "Media and Data Integrity Errors:    0", "Media and Data Integrity Errors:    3"), "media and data integrity errors 3", false},
		{"nvme critical warning", strings.ReplaceAll(nvmeClean, "0x00", "0x04"), "critical warning 0x04", false},
		{"ata reallocated", strings.ReplaceAll(ataClean, "Always       -       0\n  9", "Always       -       8\n  9"), "reallocated sector ct 8", false},
		{"ata pending with a note", strings.ReplaceAll(ataClean, "Current_Pending_Sector  0x0032   200   200   000    Old_age   Always       -       0", "Current_Pending_Sector  0x0032   200   200   000    Old_age   Always       -       2"), "current pending sector 2", false},
		{"no assessment", "Smartctl open device: /dev/sda failed: Permission denied\n", "", true},
		{"empty", "", "", true},
	} {
		got, err := smartProblem(tc.out)
		if (err != nil) != tc.err || got != tc.want {
			t.Errorf("%s: got %q, err %v; want %q, err %v", tc.name, got, err, tc.want, tc.err)
		}
	}
}
