package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeSystemd puts a systemctl and a journalctl on PATH. systemctl answers `show` with a
// block per unit, "ok" units finished at the unix time 1700000000 plus their position, and
// logs each call to calls. The journal has nothing.
func fakeSystemd(t *testing.T) (calls string) {
	t.Helper()
	dir := t.TempDir()
	calls = filepath.Join(dir, "calls")
	script := `#!/bin/sh
echo "$*" >> ` + calls + `
[ "$1" = --user ] && shift
[ "$1" = show ] || exit 1
shift
n=0
for a in "$@"; do
  case $a in -p|Id,*|--timestamp=*) continue;; esac
  n=$((n+1))
  printf 'Id=%s\nResult=success\nExecMainExitTimestamp=@%d\n\n' "$a" $((1700000000+n))
done
`
	for name, body := range map[string]string{"systemctl": script, "journalctl": "#!/bin/sh\nexit 1\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	return calls
}

func stamp(n int) string { return time.Unix(int64(1700000000+n), 0).UTC().Format(time.RFC3339) }

func TestUnitLastOKTakesSeveralUnits(t *testing.T) {
	calls := fakeSystemd(t)
	got, err := capture(t, func() error { return unitLastOK([]string{"--user", "a.service", "b.service", "c.service"}) })
	want := strings.Join([]string{stamp(1), stamp(2), stamp(3)}, "\n")
	if err != nil || got != want {
		t.Errorf("got %q %v, want %q", got, err, want)
	}
	if n := countLines(t, calls); n != 1 {
		t.Errorf("systemctl ran %d times, want 1", n)
	}
	if err := unitLastOK(nil); err == nil {
		t.Error("no unit was accepted")
	}
	if err := unitLastOK([]string{"--user"}); err == nil {
		t.Error("--user alone was accepted")
	}
}

func TestUnitLastOKNamesTheUnitWithNoRecord(t *testing.T) {
	// systemctl reports one unit as never run; the journal has nothing and no state file exists.
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "systemctl"), []byte("#!/bin/sh\nprintf 'Id=ok.service\\nResult=success\\nExecMainExitTimestamp=@1700000007\\n\\nId=never.service\\nResult=success\\nExecMainExitTimestamp=\\n'\n"), 0o755)
	os.WriteFile(filepath.Join(dir, "journalctl"), []byte("#!/bin/sh\nexit 1\n"), 0o755)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	got, err := capture(t, func() error { return unitLastOK([]string{"ok.service", "never.service"}) })
	if err == nil || !strings.Contains(err.Error(), "never.service has no clean finish") {
		t.Errorf("err = %v, want it to name never.service", err)
	}
	if want := stamp(7); got != want {
		t.Errorf("got %q, want %q (then an empty line for the unit with no record, trimmed)", got, want)
	}
}

func TestCollectReadsUnitLastOKInOneCall(t *testing.T) {
	calls := fakeSystemd(t)
	facts, _, _ := collect(map[string]string{
		"u1":      "$COCKPIT_PUSH unit-last-ok --user a.service",
		"u2":      "$COCKPIT_PUSH unit-last-ok --user b.service",
		"u3":      "$COCKPIT_PUSH unit-last-ok c.service",
		"u4":      "$COCKPIT_PUSH unit-last-ok d.service",
		"shell":   "echo hi",
		"chained": "$COCKPIT_PUSH unit-last-ok --user a.service && echo more",
	}, "/does/not/exist")
	// The two user units share one systemctl call and the two system units another. Their
	// order in the call follows the map, so each unit's time is checked by its own name.
	if n := countLines(t, calls); n != 2 {
		t.Errorf("systemctl ran %d times, want 2 (one per manager); calls:\n%s", n, readFile(t, calls))
	}
	for _, k := range []string{"u1", "u2", "u3", "u4"} {
		if _, err := time.Parse(time.RFC3339, facts[k]); err != nil {
			t.Errorf("%s = %q", k, facts[k])
		}
	}
	if facts["shell"] != "hi" {
		t.Errorf("shell = %q", facts["shell"])
	}
	if _, ok := facts["chained"]; ok {
		t.Error("a chained command was answered in-process")
	}
}

func TestParseUnitLastOK(t *testing.T) {
	for _, c := range []struct {
		cmd  string
		unit string
		user bool
		ok   bool
	}{
		{"$COCKPIT_PUSH unit-last-ok x.service", "x.service", false, true},
		{"$COCKPIT_PUSH unit-last-ok --user x@y.service", "x@y.service", true, true},
		{"  $COCKPIT_PUSH   unit-last-ok --user x.service  ", "x.service", true, true},
		{"$COCKPIT_PUSH unit-last-ok --user a.service b.service", "", false, false},
		{"$COCKPIT_PUSH unit-last-ok x.service; rm -rf ~", "", false, false},
		{"$COCKPIT_PUSH unit-last-ok '$(id)'", "", false, false},
		{"$COCKPIT_PUSH unit-last-ok -p", "", false, false},
		{"$COCKPIT_PUSH unit-last-ok", "", false, false},
		{"$COCKPIT_PUSH weekday-missed x.service 09:00", "", false, false},
		{"unit-last-ok x.service", "", false, false},
	} {
		unit, user, ok := parseUnitLastOK(c.cmd)
		if unit != c.unit || user != c.user || ok != c.ok {
			t.Errorf("%q = %q %v %v, want %q %v %v", c.cmd, unit, user, ok, c.unit, c.user, c.ok)
		}
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func countLines(t *testing.T, path string) int {
	t.Helper()
	return strings.Count(readFile(t, path), "\n")
}

// systemctl refuses a whole `show` for one invalid name: only that fact may fail.
func TestOneBadUnitNameFailsAlone(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "systemctl"), []byte(`#!/bin/sh
for a in "$@"; do case $a in *@.service) echo "neither a valid invocation ID nor unit name" >&2; exit 1;; esac; done
for a in "$@"; do case $a in --user|show|-p|Id,*|--timestamp=*) ;; *) printf 'Id=%s\nResult=success\nExecMainExitTimestamp=@1700000009\n\n' "$a";; esac; done
`), 0o755)
	os.WriteFile(filepath.Join(dir, "journalctl"), []byte("#!/bin/sh\nexit 1\n"), 0o755)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	facts, _, _ := collect(map[string]string{
		"typo": "$COCKPIT_PUSH unit-last-ok --user typo@.service",
		"good": "$COCKPIT_PUSH unit-last-ok --user good.service",
	}, "/x")
	if facts["good"] != stamp(9) {
		t.Errorf("good = %q, want %q", facts["good"], stamp(9))
	}
	if _, ok := facts["typo"]; ok {
		t.Errorf("typo = %q, want no value", facts["typo"])
	}
}

// A unit asked for by an alias answers under its own Id, and lists the alias in Names.
func TestUnitLastOKAlias(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "systemctl"), []byte(`#!/bin/sh
printf 'Id=real.service\nNames=real.service alias.service\nResult=success\nExecMainExitTimestamp=@1700000005\n\n'
`), 0o755)
	os.WriteFile(filepath.Join(dir, "journalctl"), []byte("#!/bin/sh\nexit 1\n"), 0o755)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	got, err := capture(t, func() error { return unitLastOK([]string{"alias.service"}) })
	if err != nil || got != stamp(5) {
		t.Errorf("got %q %v, want %q", got, err, stamp(5))
	}
}
