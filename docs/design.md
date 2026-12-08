# Cockpit design

One board that says whether the things you run are running. This file holds the decisions
behind it and the reasons. Add to it when a real choice gets made.

## What it is

A status board for a handful of home or small-office machines and what runs on them: game
servers, home automation, backups, web apps, the machines themselves. Rows are grouped by
what a thing is *for*, not by which box it happens to sit on. It is meant to be opened from a
phone and from a desk equally.

## What it is not

- **Not a control panel.** It runs nothing on the machines. Its one write from the page is
  dismissing a problem; if you wire one up, a button can also ask another machine to start
  an agent.
- **Not a metrics system.** It keeps state changes and hourly rollups, not every sample.
- **Not hardened for the open internet.** It assumes a trusted network, such as a tailnet
  with a device allowlist. See "Auth".

## Why not a port checker

Tools like Uptime Kuma answer "does this port answer". Much of what a board like this shows
is not that: did last night's backup run, is a token near expiry, who is on the game server,
has the DDNS record gone stale. Those aren't reachability, so a port checker can't be the
data model.

## How checks reach the machines

Two mechanisms, split by what they can see. **The cockpit holds no SSH keys.**

**Pull: anything with a port.** The cockpit's host opens a TCP connection or makes an HTTP
request and times it. It also speaks the Minecraft status protocol (who is on). Cheap,
stateless, and it needs no trust on the far end.

**Push: anything local to a box.** Each machine runs `cockpit-push` from a timer every minute.
It runs the commands in its `push.yaml` and POSTs their output as facts: disk use, failed
services, when a backup last finished, pending updates.

Why push rather than the cockpit SSHing in:

1. **No credentials in the cockpit.** A web service that holds SSH keys to every machine is a
   much worse thing to own than one that holds none.
2. **Silence is a signal.** If a box stops pushing, its facts go stale and its rows turn
   `UNKNOWN`, which is a different colour from `GO` and from `FAULT`. A check that silently
   stopped running can't pass for a green one.
3. **It survives the machine being unreachable** in a way a pull can't diagnose: the board
   says it stopped hearing, not guessing whether the box or the network is at fault.

A pushed fact older than three times its push interval is `UNKNOWN`. A fact whose own program
fails should not pass for a value either: run it as `cockpit-push strict COMMAND`, which pushes
`exit N` and the program's first error line when it exits non-zero, and the board reads that as
`FAULT`. The cockpit knows which
machine sent a push from Tailscale's WhoIs (the node's name), so a pusher needs no token of
its own on a tailnet. A push from the cockpit's own machine needs a shared secret instead.

## Defining a check

Checks are configuration, not code: `checks.yaml`, reloaded without a restart. Adding a
service is a few lines and needs no Go. `checks.example.yaml` is a working sample.

```yaml
- name: GAME
  group: games
  minecraft: "gamebox:25565"

- name: NAS
  group: machines
  where: nas
  checks:
    - {name: reporting, pushes: nas}
    - {name: disk, from: nas, fact: disk.root, warn_above: 80%, fault_above: 90%}
    - {name: backup, from: nas, fact: backup.nightly.last_ok, warn_above: 26h}
```

The verbs: `tcp`, `http` (with an expected status), `minecraft`, `fact` (a pushed value with
thresholds), `pushes` (is this machine still reporting) and `exec`, a local command on the
cockpit's host for the few cases the others miss. `about:` says in plain words what a check
watches; problem panels are built from it.

A row holds several checks (`checks:`) and reads as the worst of them. A machine row usually
says whether the machine answers, whether it still reports, how full its disk is and how many
services failed there. The failed count is the catch-all: something new that breaks shows
there before it has a row of its own.

## State

Four states, and `UNKNOWN` is first-class:

| | |
|---|---|
| `GO` | the check passed |
| `HOLD` | passing, but trending wrong: disk filling, token near expiry |
| `FAULT` | the check failed |
| `UNKNOWN` | never asked, stopped being asked, or deliberately off |

Two more are drawn but never roll up: `ASLEEP`, for a machine marked `sleeps:` whose
reachability check fails while its pushes have stopped too (a desktop that is off at
night), and `MAINT`, for a row under planned maintenance. Hue never carries state alone: a
fault is brighter *and* redder *and* keeps its left rule.

## History

SQLite (`-db`). One row per check per cycle is too much, so it keeps a state-change log plus
hourly rollups. That gives the 24-hour strip, the 90-day bar and "down 4m" without unbounded
growth. Numeric facts worth charting get a rolling samples table, pruned at 90 days. Pushed
facts, open incidents and dismissals are saved too, so a restart changes no state.

## Problem panels

A row that leaves `GO` gets a panel in plain sentences you can read cold: what broke, what
else broke, when it tries next and how long ago it went wrong. The text is built from the
check's state and its `about:`, or from a `problem:` sentence with `{value}`, `{note}` and
`{machine}`. `runs:` ("04:30", "Wed 06:30") gives "Next try".

A machine that stops answering (its `reach:` check) takes the rows whose failing checks are
all on it into its own panel: one outage, one panel, one phone alert.

**Details** under each panel opens the technical version (`/api/brief/<row>`): every check of
the row with its raw error, value and threshold, recent changes and the machine's service
list, ready to paste into a chat with an agent. It is built from the checks, not written by a
model, so it costs nothing and can't make things up. Text the machines reported is fenced off
as data, so pushed text can't steer an agent that reads the brief. `-brief` takes a template
for the brief's own words.

A row can also carry `action: <name>`. While the row is `HOLD` or `FAULT` the board shows a
button that opens `cockpit-run://<name>`. Nothing ships a handler for that scheme: register
one on your own devices (a small script that runs the fix you want) or leave `action:` out.

## Settings

Besides rows, `checks.yaml` takes a few entries of their own, read at start:

```yaml
- timezone: Europe/Berlin     # the board's clock; UTC without one
- quiet_hours: "22-07"        # hold alerts that aren't urgent from 22:00 to 07:00; none without one
- backup_columns: [backed-up, offsite, tested]
```

The timezone is an IANA name. Run times (`runs:`), alert texts, briefs and every clock on the
page use it, and the page shows the zone's short name beside a time.

## Dismissing a panel

Every panel has Dismiss. The panel leaves the board and its rows leave the roll-up; each row
is drawn `GO` with DISMISSED in its value slot and keeps its real state beside it, so it can't
vanish silently. It ends on the first cycle the problem changes or ends: a disk going from
91% to 92% stays dismissed, but a new check failing, or `HOLD` turning `FAULT`, brings the
panel back.

## Phone alerts

The cockpit posts to an ntfy topic (`-ntfy`). No topic means alerts are off, and the footer
says so.

- **Only `FAULT` pages, after 5 minutes.** `HOLD` and `UNKNOWN` never do, and a blip that
  clears in under 5 minutes sends nothing. One alert per problem panel.
- **Quiet hours** (`quiet_hours:`, off by default) hold alerts until they end, except checks
  marked `urgent:`, which go at high priority.
- **One recovery message**, only for an incident that alerted.
- **An alert repeats until dismissed**, once a day (at the end of quiet hours when there
  are some), or every 4 hours when urgent.
- **The text stays low-detail**, since a public ntfy server is public infrastructure. The
  panel on the board says the rest.
- **Delivery never blocks** the check cycle, and a failed send is tried again next cycle.

The cockpit can't be the only thing reporting its own health. With `-healthchecks` it pings a
Healthchecks.io check every cycle, so if the cockpit dies, Healthchecks tells you. Without
one, the board shows a panel (`cockpit/HEARTBEAT`) saying nothing watches it. The footer reads `HC STALE`
once the last good ping is more than three intervals old: the last ping's result says nothing once
the cycles stop.

## BACKUPS and SERVICES tabs

- **BACKUPS** lays out backup checks by data and copy: one line per set of data, a column per
  copy, each cell the age of that copy. A check's `covers:` and `column:` place it. Late
  cells are amber; a copy whose job hasn't run yet is a dash.
- **SERVICES** lists each machine's services and jobs (`cockpit-push units`: systemd units,
  Docker containers, launchd jobs) with their state and the row that covers them. A check's
  `units:` names what it covers. A service no row covers is flagged and counted on the tab, so
  nothing you run can break quietly.

## Planned maintenance

`cockpit maintenance` (run on the cockpit's host) marks rows `MAINT` for a set time, capped
so a forgotten window can't hide a real outage for long. They leave the roll-up and send no
alerts, and the board lists what is under maintenance and until when.

## Auth

The board assumes a trusted network. Reads and writes are checked the same way:

- **Tailscale WhoIs and a device allowlist** (`-allow`): ask tailscaled who is connecting,
  refuse anyone not listed, and name the device in the refusal so adding it is one line. An
  empty allowlist lets anyone who can connect read the board.
- **Behind a reverse proxy**, strict mode (`-socket`) takes requests from the proxy over a
  Unix socket and believes `X-Forwarded-For` only there. On a plain TCP listener forwarded
  headers are refused, and so are the write routes. The cockpit's own machine is not trusted
  as a user: from its own addresses only a push with the push secret passes.
- **Writes** (dismiss, restore) must come from the board's own page: an
  `X-Cockpit` header, and `Sec-Fetch-Site` and `Origin` saying same origin.

No password, no session, no cookie. Don't put it on the open internet as it is.

## Stack

A Go binary and a Svelte page compiled to static files.

```
cockpit            one binary (go build ./api)
web/dist/          the built board
checks.yaml        what to watch
cockpit.db         history (SQLite, pure Go: no cgo)
cockpit-push       the push agent on each machine (go build ./pusher)
```

Go so the host runs one file with no interpreter and nothing that rots; its concurrency runs
every check in parallel with per-check timeouts. Svelte because the board grows and the build
step costs nothing at run time: it runs on your own computer, not on the host.

## Extending the cockpit

You can run the cockpit as it is and skip this section. It is for a fork that adds features of
its own, such as a button that starts something on another machine, while keeping the core files
identical to this repo so it can merge each update cleanly. Each hook below defaults to nothing,
and nothing here changes the plain build.

**Go.** Put your code in files of `package main` under `api/`, behind a build tag
(`//go:build overlay`) so `go build -tags overlay ./api` adds it. Set the hooks from an `init`
function. They live in `api/hooks.go`:

| Hook | What it does |
|---|---|
| package-level `flag.String(...)` | your own flags, parsed with the rest (no hook needed) |
| `onStart` | runs once the server is built, before it serves: read your flags and credentials |
| `extraRoutes` | adds routes beside the reader's, behind the device allowlist |
| `s.ownerRoute(mux, pattern, h)` | registers, from `extraRoutes`, a route only the owner may use |
| `boardExtra` | fills `extra` in `GET /api/board`, for your page code. Every reader of the board gets it, so never put a secret there; with nothing added the board has no `extra` |
| `briefWraps` | changes a row's brief (key `group/NAME`) or the whole board's (`all`) before it is served |
| `extraBriefParts` | more templates a `-brief` file may define, each with a default and sample data |

Add every write and every owner-only route with `s.ownerRoute`. It does what DISMISS does in
one call: strict mode never serves the path on a TCP listener, and a write must come from the
board's own page (`sameOrigin`) and, in strict mode, through the proxy. The owner's path is the
pattern's up to its first wildcard, so `POST /api/start/{group}/{name}` covers all of
`/api/start/`. A route added with a bare `mux.HandleFunc` has none of these checks. Your own
state goes in package-level variables in your files: `server` has no field for it. `onStart`
runs before strict mode is set, so read `s.strict` in a handler, not there.

**Web.** The page imports `$overlay`, which `web/vite.config.js` points at
`web/overlay/index.js` when that file exists, and otherwise at `web/src/overlay.js`, which exports
an empty object. Your `index.js` default-exports an object with any of these:

| Field | What it does |
|---|---|
| `labels`, `words` | names, and words inside names, that `label()` should write your way |
| `actionTitle` | the tooltip on a row's action button |
| `listTitles` | `{fact target: heading}` over a check's list on the row page |
| `backupColumns` | the BACKUPS page's columns, `[key, label, short label]` each |
| `groups(groups)` | the groups drawn as rows, to take some out or merge them |
| `gauges(row, open)` | a row's meters, or `undefined` for the default |
| `hideValue(row)` | true leaves a row's value out of its line, when a panel shows it |
| `Panels` | a component drawn above the rows (below them on a phone with a problem) |
| `ProblemActions` | a component for buttons on each problem panel and once above the list |

`web/src/overlay.js` lists the props each component gets. A component reads what your Go code
added to the board from `board.extra` (`extra` in `ProblemActions`). Overlay code that imports
`web/src/lib.js` must not call it at module top level: the two load as a cycle. `ProblemActions` is drawn once per panel, so state shared between its instances needs a
module-level store, and overlay components carry their own CSS.

## Visual language

The load-bearing rule: **a dark board is a good board.** All-clear spends no colour: green
appears only in the `GO` badge, and healthy hours in the uptime strip are slate. A board that
is green everywhere is one you stop reading. Problems rise to panels at the top, so nothing is
discovered by scrolling. Nothing animates except pull to refresh on a phone.

Every row has fixed slots (rule, name, where, value, 24-hour strip, since), and that fixed
grid is what lets the labels go: a number in the value slot is a count, in the last slot a
duration, and nothing has to say so. Minimal text: no explanatory subtitles. If in doubt,
leave it out.
