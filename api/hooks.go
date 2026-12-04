package main

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"cockpit/api/internal/tailnet"
)

// Extension points for a build that adds code of its own: files in package main, usually behind
// a build tag (`//go:build overlay`), that set these from an init function. Every default is
// empty and does nothing, so a plain build ignores them. docs/design.md, "Extending the cockpit",
// says how to use them.
//
// An extending file declares its own flags at package level (var x = flag.String(...)); main
// parses them with the rest, and they show in -help.

// onStart runs once the server is built, before it serves: read the file's flags and
// credentials, set up its state. It runs before strict mode and the push secret are set, so
// s.strict and s.pushSecret read false and empty here.
var onStart []func(s *server)

// extraRoutes add routes beside the reader's own, behind the device allowlist when there is
// one. Register a route only the owner may use, and any write, with s.ownerRoute.
var extraRoutes []func(s *server, mux *http.ServeMux)

// boardExtra fills the "extra" object of GET /api/board, for the page's own extensions
// (web/src/overlay.js). Each gets the map to add its keys to. Every reader of /api/board sees
// it, so it must never hold a secret. When the map stays empty the board has no "extra".
var boardExtra []func(s *server, extra map[string]any)

// briefWraps change a brief before it is served, in order. key is the row's ID ("group/NAME")
// or "all" for the whole board's brief.
var briefWraps []func(s *server, key, brief string, now time.Time) string

// briefPartDef is a template an extension adds to the brief's set (api/brieftext.go): its
// built-in default, and sample data it is run on at start so a -brief file's version that asks
// for a missing field fails there.
type briefPartDef struct {
	Default string
	Sample  map[string]string
}

// extraBriefParts are more templates a -brief file may define, by name. An extension runs
// one with briefPart(name, data). They join the set when main loads it, after every init.
var extraBriefParts = map[string]briefPartDef{}

// ownerRoute registers a route only the owner may use, the way an extension adds one. Strict
// mode never serves its path on a TCP listener. A write (any method but GET and HEAD) must
// pass sameOrigin and, in strict mode, have come through the reverse proxy, as DISMISS must.
// The path is the pattern's, up to its first wildcard: "POST /api/start/{group}/{name}" covers
// everything under /api/start/, and "/api/start" only itself.
func (s *server) ownerRoute(mux *http.ServeMux, pattern string, h http.HandlerFunc) {
	p := pattern
	if i := strings.IndexByte(p, ' '); i >= 0 {
		p = strings.TrimSpace(p[i+1:])
	}
	if strings.HasSuffix(p, "{$}") {
		p = strings.TrimSuffix(p, "{$}")
		s.ownerExact = append(s.ownerExact, p)
	} else if i := strings.IndexByte(p, '{'); i >= 0 {
		s.ownerPrefixes = append(s.ownerPrefixes, p[:i])
	} else if strings.HasSuffix(p, "/") {
		s.ownerPrefixes = append(s.ownerPrefixes, p)
	} else {
		s.ownerExact = append(s.ownerExact, p)
	}
	mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if !sameOrigin(r) {
				http.Error(w, "write from the board's own page", http.StatusForbidden)
				return
			}
			if s.strict && !tailnet.ViaCaddy(r) {
				http.Error(w, "write only through the reverse proxy", http.StatusForbidden)
				return
			}
		}
		h(w, r)
	})
}

// ownerExtra says whether a path is one an extension registered with ownerRoute.
func (s *server) ownerExtra(p string) bool {
	if slices.Contains(s.ownerExact, p) {
		return true
	}
	for _, pre := range s.ownerPrefixes {
		if strings.HasPrefix(p, pre) {
			return true
		}
	}
	return false
}

// wrapBrief runs briefWraps over a brief.
func (s *server) wrapBrief(key, brief string, now time.Time) string {
	for _, f := range briefWraps {
		brief = f(s, key, brief, now)
	}
	return brief
}
