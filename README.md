# Cockpit

A status board for the machines and services you run at home: game servers, home automation,
backups, web apps and the boxes themselves. One Go binary serves the board and runs the checks.
A small agent on each machine pushes what only that machine can see. A dark board means all is
well; problems rise to the top in plain sentences, and the worst ones page your phone.

![The board with the sample config: the router and heartbeat faults](docs/screenshot.png)

It is built for a trusted network such as a [Tailscale](https://tailscale.com) tailnet, not
the open internet. See [SECURITY.md](SECURITY.md).

## Push and pull

Cockpit learns about your machines in two ways.

- **Pull: anything with a port.** The cockpit opens a TCP connection or makes an HTTP request
  and times it. It can also ask a Minecraft server who is on. Nothing runs on the far end.
- **Push: anything local to a machine.** `cockpit-push` runs from a timer on each machine,
  runs the commands in its `push.yaml` (disk use, failed services, when the backup last
  finished) and posts the results as facts. The cockpit asks Tailscale which machine sent each
  push, so pushers need no password, and the cockpit holds no SSH keys.

A machine that stops pushing goes `UNKNOWN` after three missed pushes. That is a different
colour from `GO`, so a check that silently stopped running can't pass for a green one.

Checks live in `checks.yaml` and reload without a restart. [docs/design.md](docs/design.md)
explains the states, problem panels, alerts and the reasons behind them.

## Quick start

You need Go (the version in `go.mod`) and Node.js with npm.

1. Clone this repository. From its root, build the board and start the cockpit with the
   sample checks:

   ```sh
   (cd web && npm ci && npm run build)
   go run ./api -checks checks.example.yaml -machine myserver
   ```

2. Open <http://127.0.0.1:7070>. The pulled rows (WEB, ROUTER) fill in within a minute. ROUTER
   points at a documentation address, so it goes `FAULT` and gets a problem panel. MYSERVER and
   BACKUPS stay grey (`UNKNOWN`) until myserver pushes (step 4); the screenshot above was taken
   after one push, so BACKUPS shows its age. A HEARTBEAT panel says no dead-man's
   switch watches the cockpit (see "Running it for real").

3. Make it yours. Copy `checks.example.yaml` to `checks.yaml`, put in your own hosts and URLs,
   and run `go run ./api`. Save the file and the board picks it up on the next cycle.

4. Push facts from a machine. Both ends need Tailscale. On the machine you want to watch:

   ```sh
   go build -o cockpit-push ./pusher
   ./cockpit-push -config pusher/hosts/example.yaml -dry-run   # what it would send
   ```

   Then, in `checks.yaml`, name that machine as it appears in Tailscale and set `node:` to its
   stable node ID (`tailscale status --json`, the `ID` field). Start the cockpit on an address
   the tailnet can reach (`-addr 100.x.y.z:7070`), set `url:` in your `push.yaml` to
   `http://<cockpit's tailnet name>:7070/api/push` (the sample says `http://cockpit:7070/api/push`), and run `cockpit-push` from a timer every
   minute. Its helpers are listed at the top of `pusher/main.go`: failed
   systemd units or launchd jobs, a oneshot unit's last clean run, pending updates, SMART
   health and more.

## Running it for real

```sh
go build -o cockpit ./api
go build -o cockpit-push ./pusher
```

Copy `cockpit`, `web/dist/` and your `checks.yaml` to the host, and run it under systemd or
launchd. The flags you will want (`cockpit -h` lists all):

| Flag | What it does |
|---|---|
| `-checks FILE` | the checks; reloaded when it changes |
| `-addr ADDR` | where to listen (default `127.0.0.1:7070`) |
| `-db FILE` | the SQLite history (pure Go, no cgo) |
| `-allow FILE` | a device allowlist: only these Tailscale devices may read the board |
| `-socket PATH` | strict mode behind a reverse proxy on a Unix socket |
| `-ntfy FILE` | an [ntfy](https://ntfy.sh) topic for phone alerts |
| `-healthchecks FILE` | a [Healthchecks.io](https://healthchecks.io) ping URL, so you hear when the cockpit itself dies |
| `-url URL` | the board's own address, for links in alerts |
| `-machine NAME` | the machine the cockpit runs on, as checks name it |

`cockpit maintenance start 15m <row or machine>` quiets rows while you work on them.

A fact whose program fails should not pass for a value. Run it as `cockpit-push strict COMMAND`
in `push.yaml`: when the program exits non-zero it pushes `exit N` and the first error line, and
the board shows the row as `FAULT`.

To add features of your own, such as a button or an extra panel, keep the core files as they are
and put your code beside them: Go files behind a build tag and a `web/overlay/index.js`. The hooks
are in [docs/design.md](docs/design.md#extending-the-cockpit).

## Layout

| Path | What |
|---|---|
| `api/` | the cockpit: checks, push receiver, history, alerts, HTTP |
| `pusher/` | `cockpit-push`, the per-machine agent, and its helpers |
| `web/` | the board (Svelte, built with Vite) |
| `checks.example.yaml`, `pusher/hosts/example.yaml` | sample configs |

`go test ./...` runs the tests. `cd web && npm run dev` serves the board on port 5173 and
hands `/api` to a local cockpit.

## Contributing

Issues are welcome. Pull requests are welcome too, but this is a hobby project and a review is
not promised.

## Licence

MIT, see [LICENSE](LICENSE). The bundled Inter font is under the SIL Open Font License
(`web/src/fonts/Inter-LICENSE.txt`).
