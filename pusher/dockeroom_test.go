package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Exit 137 is a stop, unless Docker says the kernel killed the container for memory.
func TestDockerUnitsOOMKill(t *testing.T) {
	dir := t.TempDir()
	// The stand-in answers inspect with as many fields as the format asks for.
	script := `#!/bin/sh
[ "$1" = ps ] && { printf 'oom\nstopped\ncrashed\ntermed\n'; exit 0; }
while IFS=' ' read -r name code oom; do
  line="/$name\texited\t2026-12-01T00:00:00Z\t2026-12-01T01:00:00Z\t$code"
  case $3 in *OOMKilled*) line="$line\t$oom" ;; esac
  printf "$line\n"
done <<END
oom 137 true
stopped 137 false
crashed 1 false
termed 143 true
END
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	t.Setenv("COCKPIT_DOCKER", "")
	got := map[string]string{}
	units, err := dockerUnits()
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range units {
		got[u.name] = u.state
	}
	for name, want := range map[string]string{"oom": "failed", "stopped": "off", "crashed": "failed", "termed": "off"} {
		if got[name] != want {
			t.Errorf("%s: %q, want %q (%v)", name, got[name], want, got)
		}
	}
}
