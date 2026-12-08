// Package push receives the facts each machine pushes about itself.
//
// A machine POSTs its whole set of facts every interval:
//
//	POST /api/push
//	{"interval": "1m", "facts": {"disk.root.used_pct": "64%", "systemd.nginx": "active"}}
//
// An optional "notes" object, keyed like facts, carries a line about a value for the
// board to show beside it. An optional "lists" object, keyed the same way, carries more
// lines that only the row's detail view shows.
//
// The machine is never named in the body. The cockpit asks tailscaled who is connecting
// (package tailnet) and files the facts under that node's name, so a machine can only
// speak for itself. A name is not enough: a node's name is whatever its owner called it,
// so the push is accepted only when the node's stable ID is the one checks.yaml lists for
// that machine (node: on its pushes check). A mismatch is refused with 403 and logged,
// once a minute per node.
package push

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"cockpit/api/internal/config"
	"cockpit/api/internal/engine"
)

// Limits on one push.
const (
	MaxBody  = 64 << 10
	MaxFacts = 200
	MaxNote  = 200 // bytes; longer notes and list lines are cut
	// MaxList is lines per list; the rest are dropped. A machine's units list is one line per
	// service or job; a busy server sends 50 to 60 or more (2026-12-08), so 200 leaves room. A full
	// list of full lines (40 KB) still fits in MaxBody.
	MaxList     = 200
	MinInterval = 10 * time.Second
	// MaxInterval bounds how long a dead machine can read GO: its facts go stale after
	// three of its own intervals (engine.StaleAfterPushes).
	MaxInterval = 15 * time.Minute
)

// Identify names the machine behind a request and gives its node's stable ID, or fails.
type Identify func(ctx context.Context, remoteAddr string) (name, stableID string, err error)

// RefusalLogEvery is how often one node's refused push is written to the log.
const RefusalLogEvery = time.Minute

type body struct {
	Interval string              `json:"interval"`
	Facts    map[string]any      `json:"facts"`
	Notes    map[string]string   `json:"notes"`
	Lists    map[string][]string `json:"lists"`
}

// Handler files each push in store under the name identify gives its sender. Only
// machines that checks.yaml reads facts from (known) may push, and only from the node
// that checks.yaml lists for that machine. admit checks that and runs the store under the
// lock a config reload takes, so a push whose node was revoked while its body was in flight
// stores nothing.
func Handler(store *engine.FactStore, identify Identify, known func(string) bool, admit func(machine, id string, store func()) (string, bool), now func() time.Time, logf func(string, ...any)) http.HandlerFunc {
	var mu sync.Mutex
	logged := map[string]time.Time{} // stable ID -> when its refusal was last logged
	refuse := func(w http.ResponseWriter, from, id, want string) {
		mu.Lock()
		t := now()
		again := t.Sub(logged[id]) >= RefusalLogEvery
		if again {
			for k, at := range logged { // drop what would log again anyway
				if t.Sub(at) >= RefusalLogEvery {
					delete(logged, k)
				}
			}
			logged[id] = t
		}
		mu.Unlock()
		if again {
			logf("push: refused %q from node %s: checks.yaml lists node %q for it", from, id, want)
		}
		http.Error(w, from+" must push from its own node: node "+id+" is not the one checks.yaml lists", http.StatusForbidden)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		from, id, err := identify(r.Context(), r.RemoteAddr)
		if err != nil {
			http.Error(w, "who are you? "+err.Error(), http.StatusForbidden)
			return
		}
		if !known(from) {
			http.Error(w, from+" pushes no fact that checks.yaml reads", http.StatusForbidden)
			return
		}
		if want, ok := admit(from, id, nil); !ok {
			refuse(w, from, id, want)
			return
		}
		var b body
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxBody))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&b); err != nil {
			http.Error(w, "bad push: "+err.Error(), http.StatusBadRequest)
			return
		}
		interval, err := config.ParseDuration(b.Interval)
		if err != nil || interval < MinInterval || interval > MaxInterval {
			http.Error(w, fmt.Sprintf("bad push: interval %q, want %s to %s", b.Interval, MinInterval, MaxInterval), http.StatusBadRequest)
			return
		}
		if len(b.Facts) > MaxFacts {
			http.Error(w, fmt.Sprintf("bad push: %d facts, at most %d", len(b.Facts), MaxFacts), http.StatusBadRequest)
			return
		}
		for k, v := range b.Facts {
			switch v.(type) {
			case string, float64, bool:
			default:
				http.Error(w, fmt.Sprintf("bad push: fact %q is %T; want a string, number or bool", k, v), http.StatusBadRequest)
				return
			}
		}
		for k, n := range b.Notes {
			if _, ok := b.Facts[k]; !ok {
				http.Error(w, fmt.Sprintf("bad push: note for %q, which isn't in facts", k), http.StatusBadRequest)
				return
			}
			if len(n) > MaxNote {
				b.Notes[k] = strings.ToValidUTF8(n[:MaxNote], "")
			}
		}
		for k, lines := range b.Lists {
			if _, ok := b.Facts[k]; !ok {
				http.Error(w, fmt.Sprintf("bad push: list for %q, which isn't in facts", k), http.StatusBadRequest)
				return
			}
			if len(lines) > MaxList {
				lines = lines[:MaxList]
				b.Lists[k] = lines
			}
			for i, l := range lines {
				if len(l) > MaxNote {
					lines[i] = strings.ToValidUTF8(l[:MaxNote], "")
				}
			}
		}
		// The body may have taken a while: authorise again, and store under the same lock.
		if want, ok := admit(from, id, func() { store.Replace(from, b.Facts, b.Notes, b.Lists, now(), interval) }); !ok {
			refuse(w, from, id, want)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"from": from, "facts": len(b.Facts)})
	}
}
