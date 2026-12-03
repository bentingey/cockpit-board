package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A typo like 24h must not pass: the cockpit would refuse every push.
func TestIntervalBounds(t *testing.T) {
	for interval, ok := range map[string]bool{"9s": false, "10s": true, "1m": true, "15m": true, "16m": false, "24h": false} {
		p := filepath.Join(t.TempDir(), "push.yaml")
		body := "url: http://x/api/push\ninterval: " + interval + "\nfacts: {a: echo x}\n"
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := checkConfig(p); (err == nil) != ok {
			t.Errorf("%s: %v, want accepted %v", interval, err, ok)
		}
	}
}
