package main

import (
	"errors"
	"testing"
)

// If the system manager can't be asked, the count would leave its units out and read 0
// (GO). Only the user manager may be missing.
func TestFailedNeedsTheSystemManager(t *testing.T) {
	run := func(system, user error) func(bool, ...string) ([]byte, error) {
		return func(u bool, _ ...string) ([]byte, error) {
			if u {
				return []byte("app.service loaded failed failed App\n"), user
			}
			return []byte("sys.service loaded failed failed Sys\n"), system
		}
	}
	if _, err := failedSystemd(run(errors.New("no bus"), nil), nil); err == nil {
		t.Error("a failed system call still gave a count")
	}
	names, err := failedSystemd(run(nil, errors.New("no user manager")), nil)
	if err != nil || len(names) != 1 || names[0] != "sys" {
		t.Errorf("without a user manager: %v %v", names, err)
	}
	if names, err := failedSystemd(run(nil, nil), []string{"app"}); err != nil || len(names) != 1 {
		t.Errorf("ignore: %v %v", names, err)
	}
}

// A container in a restart loop is not up.
func TestRestartingContainerIsFailed(t *testing.T) {
	us := dockerStates("/web\trestarting\t2026-12-07T10:00:00Z\t2026-12-07T10:05:00Z\t1\tfalse\n/db\trunning\t2026-12-07T09:00:00Z\t0001-01-01T00:00:00Z\t0\tfalse")
	if len(us) != 2 {
		t.Fatalf("units: %+v", us)
	}
	if us[0].state != "failed" || us[0].since.Minute() != 5 {
		t.Errorf("restarting: %+v", us[0])
	}
	if us[1].state != "up" {
		t.Errorf("running: %+v", us[1])
	}
}
