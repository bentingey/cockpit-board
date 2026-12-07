// Command cockpit runs the checks in checks.yaml and serves their state as JSON.
//
//	go run ./api -checks checks.yaml -addr 127.0.0.1:7070
//	curl -s localhost:7070/api/board
//
// Machines push their own facts to POST /api/push; see package push. History (the
// 24-hour strip, "since", the 90-day bar) lives in the SQLite file named by -db, beside
// each machine's latest push and the open phone-alert incidents.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"cockpit/api/internal/alert"
	"cockpit/api/internal/config"
	"cockpit/api/internal/engine"
	"cockpit/api/internal/history"
	"cockpit/api/internal/push"
	"cockpit/api/internal/tailnet"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "maintenance" {
		if err := maintenance(os.Args[2:], os.Stdout, time.Now()); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	checks := flag.String("checks", "checks.yaml", "check definitions, reloaded when they change")
	addr := flag.String("addr", "127.0.0.1:7070", "listen address")
	interval := flag.Duration("interval", 30*time.Second, "how often every check runs")
	spread := flag.Duration("spread", 10*time.Second, "how long each cycle takes to start its checks, one after another")
	whois := flag.String("tailscaled", "/run/tailscale/tailscaled.sock", "tailscaled's LocalAPI socket, to identify pushers")
	db := flag.String("db", "cockpit.db", "history database")
	web := flag.String("web", "web/dist", "the built board (web/), served at /; empty for API only")
	allow := flag.String("allow", "", "device allowlist (allow.conf); empty lets anyone who can connect read the board")
	proxy := flag.String("proxy", "", "legacy: addresses a reverse proxy connects from (comma-separated); only from these is X-Forwarded-For believed. Refused with -socket")
	socket := flag.String("socket", "", "strict mode: Caddy's Unix socket (/run/cockpit/cockpit.sock), from systemd's cockpit.socket or bound here; the only place X-Forwarded-For is believed. -addr then serves loopback only, if set, and refuses it")
	selfAddrs := flag.String("self", "", "with -socket: this machine's tailnet addresses (comma-separated), on top of every address its interfaces hold; a request Caddy forwards from one is a process here, not the owner")
	hcFile := flag.String("healthchecks", "", "file holding the Healthchecks.io ping URL (default: the systemd credential \"healthchecks\")")
	ntfyFile := flag.String("ntfy", "", "file holding the ntfy topic for phone alerts (default: the systemd credential \"ntfy\"); none means alerts are off")
	ntfyToken := flag.String("ntfy-token", "", "file holding the ntfy access token (default: the systemd credential \"ntfy-token\"); none posts without one")
	base := flag.String("url", "", "the board's own address (https://cockpit.example.com), for links in phone alerts")
	machine := flag.String("machine", engine.Self, "the machine the cockpit runs on, as its checks and pushes name it (default: the short host name)")
	briefFile := flag.String("brief", "", "template file for the agent briefs' own words (api/brieftext.go); empty for the plain built-in ones")
	flag.Parse()
	if err := applySettings(*checks); err != nil {
		log.Printf("checks: settings: %v", err)
	}

	bt, err := loadBriefText(*briefFile)
	if err != nil {
		log.Fatalf("-brief: %v", err)
	}
	briefText = bt
	engine.Self, tailnet.Host = *machine, *machine

	hist, err := history.Open(*db)
	if err != nil {
		log.Fatalf("history: %v", err)
	}
	defer hist.Close()

	proxies, err := tailnet.ParseProxies(*proxy)
	if err != nil {
		log.Fatalf("-proxy: %v", err)
	}
	if *socket != "" && len(proxies) > 0 {
		log.Fatalf("-proxy believes X-Forwarded-For from loopback TCP; with -socket only Caddy's socket is believed")
	}

	var send alert.Sender
	if topic := alert.Topic(*ntfyFile); topic != "" {
		token := alert.Token(*ntfyToken)
		if token == "" {
			log.Printf("alerts: no ntfy token; posting without one")
		}
		send = alert.Ntfy(topic, token, &http.Client{Timeout: 10 * time.Second})
		if *base == "" {
			// A unit that lost -url (a plain deploy onto a stale unit) would otherwise send alerts that open "/".
			log.Printf("alerts: warning: no -url, so phone alerts link to / and their ack links are relative; set -url to the board's address")
		}
	} else {
		log.Printf("alerts: no ntfy topic; phone alerts are off")
	}
	alerts, err := alert.New(hist.DB(), send, *base, time.Now, log.Printf)
	if err != nil {
		log.Fatalf("alerts: %v", err)
	}

	facts := engine.NewFactStore()
	if err := hist.RestorePushes(facts); err != nil {
		log.Printf("history: restoring pushes: %v", err)
	}
	facts.OnReplace(func(from string, p engine.Push, f map[string]engine.Fact) {
		if err := hist.SavePush(from, p, f); err != nil {
			log.Printf("history: saving %s's push: %v", from, err)
		}
	})

	hb := newHeartbeat(*hcFile)
	var e *engine.Engine
	e, err = engine.New(engine.Options{Path: *checks, Interval: *interval, Spread: *spread, Facts: facts, OnResult: func(r engine.Saved) {
		if err := hist.SaveResult(r); err != nil {
			log.Printf("history: saving %s's result: %v", r.Check, err)
		}
	}, AfterCycle: func() {
		observeCycle(e, hist, alerts, maintenancePath(*checks))
		hb.ping()
	}, NoSwitch: hb.off()})
	if err != nil {
		log.Fatalf("checks: %v", err)
	}

	restoreState(hist, e)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go e.Run(ctx)

	s := &server{e: e, hist: hist, alerts: alerts, web: *web, heartbeat: hb.state, maintenance: maintenancePath(*checks)}
	for _, f := range onStart {
		f(s)
	}
	if *socket != "" {
		s.pushSecret = credential("cockpit-push-secret")
		if s.pushSecret == "" {
			log.Printf("push: no credential cockpit-push-secret; this machine's own push is refused")
		}
	}
	if *socket != "" {
		serveStrict(ctx, s, tailnet.LocalAPI(*whois), *allow, *socket, *selfAddrs, *addr, addrSet(), *interval, *checks)
		return
	}
	srv := &http.Server{
		Addr:              *addr,
		Handler:           tailnet.BehindProxy(proxies, s.handler(tailnet.LocalAPI(*whois), *allow)),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()
	log.Printf("cockpit: serving %s, checks every %s from %s", *addr, *interval, *checks)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

// observeCycle shows history and the alerts one cycle's board, under the windows open in
// the maintenance store.
func observeCycle(e *engine.Engine, hist *history.History, alerts *alert.Alerter, store string) {
	b := e.Board()
	windows, err := readMaintenance(store, b.GeneratedAt)
	if err != nil {
		log.Printf("maintenance: %v", err)
	}
	b.Maintain(windows)
	if err := hist.Observe(b); err != nil {
		log.Printf("history: %v", err)
	}
	alerts.Observe(b)
}

// restoreState puts back what the last run knew about every check before the first cycle
// and before anything is served, so a restart doesn't show as a burst of problems. The
// pushes are already back in the engine's fact store (history.RestorePushes).
func restoreState(hist *history.History, e *engine.Engine) {
	saved, err := hist.Results()
	if err != nil {
		log.Printf("history: restoring results: %v", err)
	}
	e.Restore(saved)
}

// addrSet says whether -addr was given on the command line.
func addrSet() bool {
	set := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "addr" {
			set = true
		}
	})
	return set
}

type server struct {
	e         *engine.Engine
	hist      *history.History
	alerts    *alert.Alerter // nil in tests that don't need it
	web       string
	heartbeat func() string
	// maintenance is the store "cockpit maintenance" writes. Empty: no windows.
	maintenance string
	// strict is set by strictHandlers (-socket): owner writes then need the request to have come
	// through Caddy's socket.
	strict bool
	// pushSecret (systemd credential "cockpit-push-secret") is what the cockpit host's own push must carry in
	// X-Cockpit-Push-Secret: a push from the cockpit host's own address could come from any process
	// on that host, so the address alone proves nothing.
	// Empty refuses the cockpit host's own push.
	pushSecret string
	// ownerExact and ownerPrefixes are the paths extensions registered with ownerRoute.
	ownerExact, ownerPrefixes []string
}

// handler is the whole server: pushes are let in by machine name, everything else by
// the device allowlist (when there is one).
func (s *server) handler(whois tailnet.WhoIs, allow string) http.Handler {
	identify := func(ctx context.Context, addr string) (string, string, error) {
		who, err := whois(ctx, addr)
		if err != nil {
			return "", "", err
		}
		return who.Name, who.StableID, nil
	}
	read := s.routes()
	if allow != "" {
		read = tailnet.NewGate(allow, whois).Wrap(read)
	} else {
		log.Printf("cockpit: no -allow; anyone who can connect can read the board")
	}
	mux := http.NewServeMux()
	mux.Handle("POST /api/push", push.Handler(s.e.Facts(), identify, s.e.Sources, s.e.Admit, time.Now, log.Printf))
	mux.Handle("/", read)
	return mux
}

// board is the current board with its history and alert marks.
func (s *server) board() engine.Board {
	b := s.e.Board()
	s.maintain(&b)
	if err := s.hist.Annotate(&b); err != nil {
		log.Printf("history: %v", err)
	}
	if s.heartbeat != nil {
		b.Heartbeat = s.heartbeat()
	}
	if s.alerts != nil {
		s.alerts.Annotate(&b)
	}
	return b
}

// maintain applies the open windows to a board that is being served.
func (s *server) maintain(b *engine.Board) {
	if s.maintenance != "" {
		// The cycle logs a store it can't read; here it covers nothing.
		windows, _ := readMaintenance(s.maintenance, b.GeneratedAt)
		b.Maintain(windows)
	}
}

// routes is what a reader sees: the board, one row's history, the SERVICES tab, the
// agent's brief, the page, and the one write: acknowledging a phone alert.
func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	if s.web != "" {
		files := http.FileServer(http.Dir(s.web))
		mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
			// Built assets have hashed names; only the page itself must never be cached.
			if !strings.HasPrefix(r.URL.Path, "/assets/") {
				w.Header().Set("Cache-Control", "no-cache")
			}
			files.ServeHTTP(w, r)
		})
	}
	mux.HandleFunc("GET /api/board", func(w http.ResponseWriter, r *http.Request) {
		s.serveBoard(w, r)
	})
	// One row with its checks and history, for the row-detail view.
	mux.HandleFunc("GET /api/rows/{group}/{name}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("group") + "/" + r.PathValue("name")
		row, ok := findRow(s.board(), id)
		if !ok {
			http.Error(w, "no row "+id, http.StatusNotFound)
			return
		}
		d, err := s.hist.Detail(row.ID, time.Now(), partIDs(row)...)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, struct {
			Row     engine.Row     `json:"row"`
			History history.Detail `json:"history"`
		}{row, d})
	})
	mux.HandleFunc("GET /api/services", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, s.e.Services())
	})
	// A row's brief: the problem, every check of the row, recent changes and where the logs
	// are. Plain text, for a terminal or an agent.
	mux.HandleFunc("GET /api/brief/{group}/{name}", func(w http.ResponseWriter, r *http.Request) {
		b := s.board()
		id := r.PathValue("group") + "/" + r.PathValue("name")
		row, ok := findRow(b, id)
		if !ok {
			http.Error(w, "no row "+id, http.StatusNotFound)
			return
		}
		d, err := s.hist.Detail(row.ID, time.Now(), partIDs(row)...)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Write([]byte(s.wrapBrief(id, brief(b, row, d, s.e.Services(), time.Now()), time.Now())))
	})
	// The same for the whole board: every current problem in one brief.
	mux.HandleFunc("GET /api/brief/all", func(w http.ResponseWriter, r *http.Request) {
		out, err := briefAll(s.board(), func(row engine.Row) (history.Detail, error) {
			return s.hist.Detail(row.ID, time.Now(), partIDs(row)...)
		}, s.e.Services(), time.Now())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Write([]byte(s.wrapBrief("all", out, time.Now())))
	})
	// DISMISS takes a panel off the board and silences its phone alerts until the problem
	// changes or the row recovers; RESTORE puts it back. Writes, so besides the allowlist
	// they must come from the board's own page.
	mux.HandleFunc("POST /api/dismiss/{group}/{name}", func(w http.ResponseWriter, r *http.Request) {
		if !sameOrigin(r) {
			http.Error(w, "dismiss from the board's own page", http.StatusForbidden)
			return
		}
		if s.strict && !tailnet.ViaCaddy(r) { // an owner write
			http.Error(w, "dismiss only through Caddy", http.StatusForbidden)
			return
		}
		if s.alerts == nil {
			http.Error(w, "alerts are not running", http.StatusServiceUnavailable)
			return
		}
		id := r.PathValue("group") + "/" + r.PathValue("name")
		// The panel as the page shows it, under any open window: its print is what is stored.
		b := s.e.Board()
		s.maintain(&b)
		for _, p := range b.Problems {
			if p.Row == id {
				if err := s.alerts.Dismiss(p); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				writeJSON(w, map[string]bool{"ok": true})
				return
			}
		}
		http.Error(w, "no problem on "+id, http.StatusNotFound)
	})
	mux.HandleFunc("POST /api/restore/{group}/{name}", func(w http.ResponseWriter, r *http.Request) {
		if !sameOrigin(r) {
			http.Error(w, "restore from the board's own page", http.StatusForbidden)
			return
		}
		if s.strict && !tailnet.ViaCaddy(r) { // an owner write
			http.Error(w, "restore only through Caddy", http.StatusForbidden)
			return
		}
		if s.alerts == nil {
			http.Error(w, "alerts are not running", http.StatusServiceUnavailable)
			return
		}
		if err := s.alerts.Restore(r.PathValue("group") + "/" + r.PathValue("name")); err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	})
	for _, f := range extraRoutes {
		f(s, mux)
	}
	return compressed(mux)
}

// credential reads a systemd credential (LoadCredential=), "" when there is none.
func credential(name string) string {
	dir := os.Getenv("CREDENTIALS_DIRECTORY")
	if dir == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// sameOrigin accepts a write only from the board's own scripts: it must carry the X-Cockpit
// header, which a cross-site form or link can't set and a cross-site script can't send without a
// preflight the cockpit never grants; and the browser's own Sec-Fetch-Site and Origin must both
// be there and say same origin. A browser always sends them on a script's POST, so a request
// without them (curl, a script on this machine) is not the board's page. A process that forges all
// three still passes: who may write at all is the caller's address, which only Caddy's socket vouches for.
func sameOrigin(r *http.Request) bool {
	if r.Header.Get("X-Cockpit") != "1" {
		return false
	}
	if r.Header.Get("Sec-Fetch-Site") != "same-origin" {
		return false
	}
	o := r.Header.Get("Origin")
	return o == "https://"+r.Host || o == "http://"+r.Host
}

// applySettings sets the board's zone and quiet hours from checks.yaml's settings, read at start.
func applySettings(path string) error {
	set, err := config.LoadSettings(path)
	engine.Zone = set.Zone
	alert.QuietHours = alert.Hours{From: set.QuietFrom, Until: set.QuietUntil, On: set.Quiet}
	return err
}

func findRow(b engine.Board, id string) (engine.Row, bool) {
	for _, g := range b.Groups {
		for _, row := range g.Rows {
			if row.ID == id {
				return row, true
			}
		}
	}
	switch id {
	case engine.ConfigRow:
		return b.ConfigPanelRow()
	case engine.SwitchRow:
		return b.SwitchPanelRow()
	}
	return engine.Row{}, false
}

func partIDs(r engine.Row) []string {
	var ids []string
	for _, p := range r.Parts {
		ids = append(ids, p.ID)
	}
	return ids
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(v)
}

// serveBoard answers GET /api/board. The ETag covers the board without generated_at, which moves on
// every read, so a poll that finds nothing new gets a 304 with no body. The reader's clock for "how
// old is the last cycle" is then the answer's Date header, which a 304 carries too.
func (s *server) serveBoard(w http.ResponseWriter, r *http.Request) {
	b := s.board()
	var v any = b
	if len(boardExtra) > 0 {
		extra := map[string]any{}
		for _, f := range boardExtra {
			f(s, extra)
		}
		v = struct {
			engine.Board
			Extra map[string]any `json:"extra,omitempty"`
		}{b, extra}
	}
	body, err := json.Marshal(v)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// generated_at is the board's first field with that name; were the match ever wrong, the tag would
	// only change on every read, and no 304 would go out.
	stamp, _ := json.Marshal(b.GeneratedAt)
	sum := sha256.Sum256(bytes.Replace(body, append([]byte(`"generated_at":`), stamp...), nil, 1))
	etag := `W/"` + hex.EncodeToString(sum[:12]) + `"`
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("ETag", etag)
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Write(append(body, '\n'))
}

// etagMatches reports whether an If-None-Match header lists etag (weak comparison) or is "*".
func etagMatches(header, etag string) bool {
	for _, t := range strings.Split(header, ",") {
		t = strings.TrimSpace(t)
		if t == "*" || strings.TrimPrefix(t, "W/") == strings.TrimPrefix(etag, "W/") {
			return true
		}
	}
	return false
}
