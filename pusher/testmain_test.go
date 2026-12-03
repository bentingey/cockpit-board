package main

import (
	"os"
	"testing"
)

// With COCKPIT_PUSH_TEST_MAIN set, the test binary is cockpit-push itself, so a fact
// command from a host file can call $COCKPIT_PUSH.
func TestMain(m *testing.M) {
	if os.Getenv("COCKPIT_PUSH_TEST_MAIN") != "" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}
