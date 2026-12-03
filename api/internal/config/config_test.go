package config

import (
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func parseChecks(data []byte) ([]Check, error) {
	rows, err := Parse(data)
	return Checks(rows), err
}

func TestSeedChecksParse(t *testing.T) {
	rows, err := Load("../../../checks.example.yaml")
	checks := Checks(rows)
	if err != nil {
		t.Fatalf("checks.yaml: %v", err)
	}
	kinds := map[Kind]int{}
	for _, c := range checks {
		kinds[c.Kind]++
		if strings.Contains(c.Target, "100.") {
			t.Errorf("%s: hardcodes a tailnet IP (%s); use the MagicDNS name", c.ID, c.Target)
		}
	}
	if kinds[TCP] == 0 || kinds[HTTP] == 0 || kinds[Fact] == 0 {
		t.Errorf("seed should exercise tcp, http and fact, got %v", kinds)
	}
}

func TestDefaults(t *testing.T) {
	checks, err := parseChecks([]byte(`
- {name: A, group: g, tcp: "host:25565"}
- {name: B, group: g, http: "http://host/"}
- {name: C, group: g, exec: "df -h / | tail -1"}
- {name: D, group: g, exec: [/usr/bin/true, x]}
- {name: E, group: g, from: oldbox, fact: k, expect: true}
`))
	if err != nil {
		t.Fatal(err)
	}
	a, b, c, d, e := checks[0], checks[1], checks[2], checks[3], checks[4]
	if a.ID != "g/A" || a.Where != ":25565" || a.Timeout != DefaultTimeout {
		t.Errorf("tcp defaults: %+v", a)
	}
	if b.Status != 200 || b.Where != "http" {
		t.Errorf("http defaults: %+v", b)
	}
	if strings.Join(c.Argv, "|") != "/bin/sh|-c|df -h / | tail -1" || c.Timeout != DefaultExecTimeout {
		t.Errorf("exec string: %+v", c)
	}
	if strings.Join(d.Argv, "|") != "/usr/bin/true|x" {
		t.Errorf("exec list: %+v", d)
	}
	if !e.HasExpect || e.Expect != "true" || e.Where != "oldbox" || e.Timeout != 0 {
		t.Errorf("fact: %+v", e)
	}
}

func TestRejects(t *testing.T) {
	for _, tc := range []struct{ yaml, want string }{
		{`[{name: A, group: g}]`, "exactly one"},
		{`[{name: A, group: g, from: m, fact: k, urgent: true, warn_above: 8d}]`, "urgent needs"},
		{`[{name: A, group: g, from: m, fact: k, urgent: true}]`, "urgent needs"},
		{`[{name: A, group: g, tcp: "h:1", http: "http://h/"}]`, "exactly one"},
		{`[{name: A, group: g, minecraft: "h"}]`, "want host:port"},
		{`[{name: A, group: g, minecraft: "h:1", from: x}]`, "apply only to a fact"},
		{`[{group: g, tcp: "h:1"}]`, "no name"},
		{`[{name: A, tcp: "h:1"}]`, "no group"},
		{`[{name: A/B, group: g, tcp: "h:1"}]`, "may not contain /"},
		{`[{name: A, group: g, tcp: "h"}]`, "host:port"},
		{`[{name: A, group: g, http: "oldbox:9000"}]`, "http://"},
		{`[{name: A, group: g, fact: k}]`, "from:"},
		{`[{name: A, group: g, tcp: "h:1", warn_above: 3}]`, "only to a fact"},
		{`[{name: A, group: g, tcp: "h:1", status: 200}]`, "only to http"},
		{`[{name: A, group: g, http: "http://h/", tls: true}]`, "only to a tcp check"},
		{`[{name: A, group: g, from: m, fact: k, timeout: 3s}]`, "don't apply"},
		{`[{name: A, group: g, from: m, fact: k, expect: x, warn_above: 3}]`, "not both"},
		{`[{name: A, group: g, from: m, fact: k, warn_above: 3d, fault_above: 90}]`, "mix"},
		{`[{name: A, group: g, from: m, fact: k, warn_below: 3d, fault_below: 4d}]`, "fault_below"},
		{`[{name: A, group: g, from: m, fact: k, warn_above: 90, fault_above: 80}]`, "fault_above"},
		{`[{name: A, group: g, from: m, fact: k, warn_above: soon}]`, "not a number or a duration"},
		{`[{name: A, group: g, tcp: "h:1", timeout: 5x}]`, "unknown unit"},
		{`[{name: A, group: g, tcp: "h:1"}, {name: A, group: g, tcp: "h:2"}]`, "duplicate"},
		{`[{name: A, group: g, from: m, fact: k, warn_bellow: 3}]`, "warn_bellow"},
	} {
		_, err := Parse([]byte(tc.yaml))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want error containing %q", tc.yaml, err, tc.want)
		}
	}
}

func TestEmptyFile(t *testing.T) {
	checks, err := parseChecks([]byte("# nothing yet\n"))
	if err != nil || len(checks) != 0 {
		t.Errorf("got %v, %v", checks, err)
	}
}

func TestParseDuration(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"90s":   90 * time.Second,
		"5m":    5 * time.Minute,
		"12h":   12 * time.Hour,
		"3d":    72 * time.Hour,
		"1d12h": 36 * time.Hour,
		"1.5h":  90 * time.Minute,
		"250ms": 250 * time.Millisecond,
		"-1h":   -time.Hour,
	} {
		got, err := ParseDuration(in)
		if err != nil || got != want {
			t.Errorf("%s: got %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "-", "d", "3", "3w", "h3", "--1h"} {
		if _, err := ParseDuration(bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}

func TestFormatDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		9 * time.Second:              "9s",
		41 * time.Minute:             "41m",
		time.Hour:                    "1h",
		11*time.Hour + 5*time.Minute: "11h05m",
		76 * time.Hour:               "3d04h",
		6 * 24 * time.Hour:           "6d",
		-(2*time.Hour + time.Minute): "-2h01m",
	} {
		if got := FormatDuration(d); got != want {
			t.Errorf("%v: got %s, want %s", d, got, want)
		}
	}
}

func TestAction(t *testing.T) {
	checks, err := parseChecks([]byte(`[{name: D, group: g, from: m, fact: k, warn_above: 0, action: deploy-app}]`))
	if err != nil || checks[0].Action != "deploy-app" {
		t.Errorf("got %+v %v", checks, err)
	}
	for _, bad := range []string{"Deploy", "rm -rf", "a/b", "-x"} {
		if _, err := Parse([]byte(`[{name: D, group: g, tcp: "h:1", action: "` + bad + `"}]`)); err == nil {
			t.Errorf("action %q should be refused", bad)
		}
	}
}

// backup_columns names the columns a check's column: may use: an entry of its own, at most once.
func TestBackupColumns(t *testing.T) {
	ok := "- backup_columns: [copy, offsite]\n- {name: B, group: g, tcp: \"h:1\", covers: [X], column: offsite}\n"
	if rows, err := Parse([]byte(ok)); err != nil || len(rows) != 1 || rows[0].Checks[0].Column != "offsite" {
		t.Errorf("got %+v %v", rows, err)
	}
	for _, bad := range []string{
		"- {name: B, group: g, tcp: \"h:1\", covers: [X], column: offsite}\n",
		"- backup_columns: [copy]\n- {name: B, group: g, tcp: \"h:1\", covers: [X], column: offsite}\n",
		"- {backup_columns: [copy], name: B, group: g, tcp: \"h:1\"}\n",
		"- backup_columns: [copy]\n- backup_columns: [offsite]\n",
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("should be refused:\n%s", bad)
		}
	}
}

func TestRows(t *testing.T) {
	rows, err := Parse([]byte(`
- backup_columns: [tested]
- name: APP
  group: apps
  where: server
  action: fix-app
  checks:
    - {name: page, http: "https://app.example.com/", on: server, units: [app]}
    - {name: sync, from: laptop, fact: app.sync.last_ok, warn_above: 15m}
    - {name: ping, tcp: "laptop.tail0000.ts.net:22", sleeps: true}
    - {name: reporting, pushes: laptop}
    - {name: cert, http: "http://h/health", field: cert_expires_at, countdown: true, warn_below: 1d}
- {name: SOLO, group: apps, tcp: "gamebox.tail0000.ts.net:22", reach: true, covers: [X], column: tested}
`))
	if err != nil {
		t.Fatal(err)
	}
	app := rows[0]
	if app.ID != "apps/APP" || app.Where != "server" || app.Action != "fix-app" || len(app.Checks) != 5 {
		t.Fatalf("row: %+v", app)
	}
	page, sync, ping, rep, cert := app.Checks[0], app.Checks[1], app.Checks[2], app.Checks[3], app.Checks[4]
	if page.ID != "apps/APP/page" || page.RowID != "apps/APP" || page.Machine != "server" || page.About != "page" || page.Units[0] != "app" {
		t.Errorf("page: %+v", page)
	}
	if sync.Machine != "laptop" || ping.Machine != "laptop" || !ping.Sleeps || !ping.Reach || rep.Kind != Pushes || rep.Machine != "laptop" {
		t.Errorf("machines: %q %q %q", sync.Machine, ping.Machine, rep.Machine)
	}
	if cert.Field != "cert_expires_at" || !cert.Countdown || cert.Limits.WarnBelow == nil {
		t.Errorf("field: %+v", cert)
	}
	solo := rows[1]
	if len(solo.Checks) != 1 || solo.Checks[0].ID != "apps/SOLO" || solo.Checks[0].Machine != "gamebox" || solo.Checks[0].Column != "tested" {
		t.Errorf("row of one: %+v", solo)
	}
}

func TestRowRejects(t *testing.T) {
	for _, tc := range []struct{ yaml, want string }{
		{`[{name: R, group: g, warn_above: 1, checks: [{name: a, tcp: "h:1"}]}]`, "takes only name"},
		{`[{name: R, group: g, checks: []}]`, "empty"},
		{`[{name: R, group: g, checks: [{tcp: "h:1"}]}]`, "no name"},
		{`[{name: R, group: g, checks: [{name: a, group: x, tcp: "h:1"}]}]`, "belong on the row"},
		{`[{name: R, group: g, checks: [{name: a, tcp: "h:1"}, {name: a, tcp: "h:2"}]}]`, "duplicate"},
		{`[{name: R, group: g, http: "http://h/", sleeps: true}]`, "only to a tcp"},
		{`[{name: R, group: g, tcp: "example.com:22", reach: true}]`, "need a tailnet host"},
		{`[{name: R, group: g, tcp: "h:1", covers: [X]}]`, "go together"},
		{`[{name: R, group: g, tcp: "h:1", covers: [X], column: offsite}]`, "want one of"},
		{`[{name: R, group: g, tcp: "h:1", field: x}]`, "only to http"},
		{`[{name: R, group: g, tcp: "h:1", warn_above: 1}]`, "expect and thresholds to a fact or an http field"},
		{`[{name: R, group: g, pushes: m, from: x}]`, "pushes takes no"},
		{`[{name: R, group: g, http: "https://example.com/", units: [x]}]`, "units need a machine"},
	} {
		_, err := Parse([]byte(tc.yaml))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", tc.yaml, err, tc.want)
		}
	}
}

// The sample config parses with the default build.
func TestExampleChecks(t *testing.T) {
	rows, err := Load("../../../checks.example.yaml")
	if err != nil || len(rows) == 0 {
		t.Fatalf("checks.example.yaml: %d rows, %v", len(rows), err)
	}
}

func TestSettings(t *testing.T) {
	data := []byte(`
- timezone: Europe/Berlin
- quiet_hours: "22:00-07:00"
- {name: A, group: g, tcp: "h:1"}
`)
	rows, err := Parse(data)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows %v, err %v", rows, err)
	}
	var raws []rawCheck
	yaml.Unmarshal(data, &raws)
	set, err := settings(raws)
	if err != nil || set.Zone.String() != "Europe/Berlin" || !set.Quiet || set.QuietFrom != 22 || set.QuietUntil != 7 {
		t.Errorf("settings %+v, err %v", set, err)
	}
	if set, err := settings(nil); err != nil || set.Zone != time.UTC || set.Quiet {
		t.Errorf("defaults: %+v, %v", set, err)
	}
	for _, bad := range []string{
		"- timezone: Mars/Olympus",
		`- quiet_hours: "22"`,
		`- quiet_hours: "22:30-07:00"`,
		`- quiet_hours: "7-7"`,
		"- {timezone: UTC, name: A}",
		"- timezone: UTC\n- timezone: UTC",
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}
