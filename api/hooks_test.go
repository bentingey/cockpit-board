package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cockpit/api/internal/config"
	"cockpit/api/internal/engine"
	"cockpit/api/internal/history"
)

// setHooks clears the extension points for one test, so a build that sets them (-tags overlay)
// starts from the defaults too, and puts them back after it.
func setHooks(t *testing.T) {
	t.Helper()
	start, routes, board, wraps, parts, text := onStart, extraRoutes, boardExtra, briefWraps, extraBriefParts, briefText
	t.Cleanup(func() {
		onStart, extraRoutes, boardExtra, briefWraps, extraBriefParts, briefText = start, routes, board, wraps, parts, text
	})
	onStart, extraRoutes, boardExtra, briefWraps, extraBriefParts = nil, nil, nil, nil, map[string]briefPartDef{}
	bt, err := loadBriefText("")
	if err != nil {
		t.Fatal(err)
	}
	briefText = bt
}

func hookServer(t *testing.T) *httptest.Server {
	srv, _ := hookServerOf(t)
	return srv
}

func hookServerOf(t *testing.T) (*httptest.Server, *server) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "checks.yaml")
	os.WriteFile(path, []byte(`- {name: APP, group: apps, tcp: "h:1", about: the web app}`), 0o644)
	e, err := engine.New(engine.Options{Path: path, Logf: func(string, ...any) {},
		Probe: func(context.Context, config.Check) engine.Result { return engine.Result{State: engine.FAULT, Detail: "refused"} }})
	if err != nil {
		t.Fatal(err)
	}
	hist, _ := history.Open(":memory:")
	e.Cycle(context.Background())
	time.Sleep(50 * time.Millisecond)
	s := &server{e: e, hist: hist}
	srv := httptest.NewServer(s.routes())
	t.Cleanup(srv.Close)
	return srv, s
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// With no extension the board has no "extra" and an unknown route is the page's 404.
func TestHooksDefaultsDoNothing(t *testing.T) {
	setHooks(t)
	srv, s := hookServerOf(t)
	if _, body := get(t, srv.URL+"/api/board"); strings.Contains(body, `"extra"`) {
		t.Errorf("board has extra with no extension: %s", body)
	}
	if code, _ := get(t, srv.URL+"/api/hello"); code != http.StatusNotFound {
		t.Errorf("/api/hello: %d", code)
	}
	if s.isOwnerRoute(httptest.NewRequest("POST", "/api/hello", nil)) {
		t.Error("an unknown path is an owner route")
	}
}

// An extension's route, board field, brief wrap and brief part all reach the reader.
func TestHooksExtend(t *testing.T) {
	setHooks(t)
	extraRoutes = append(extraRoutes, func(s *server, mux *http.ServeMux) {
		mux.HandleFunc("GET /api/hello", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("hi")) })
	})
	boardExtra = append(boardExtra, func(s *server, extra map[string]any) { extra["button"] = true })
	extraBriefParts = map[string]briefPartDef{"greeting": {Default: "Hello {{.Who}}.\n", Sample: map[string]string{"Who": ""}}}
	briefWraps = append(briefWraps, func(s *server, key, brief string, now time.Time) string {
		return briefPart("greeting", map[string]string{"Who": key}) + brief
	})
	bt, err := loadBriefText("")
	if err != nil {
		t.Fatal(err)
	}
	briefText = bt
	srv := hookServer(t)

	if code, body := get(t, srv.URL+"/api/hello"); code != 200 || body != "hi" {
		t.Errorf("/api/hello: %d %q", code, body)
	}
	_, body := get(t, srv.URL+"/api/board")
	var b struct {
		engine.Board
		Extra map[string]any `json:"extra"`
	}
	if err := json.Unmarshal([]byte(body), &b); err != nil || b.Extra["button"] != true || len(b.Groups) != 1 {
		t.Errorf("board: %v %+v", err, b)
	}
	if _, body := get(t, srv.URL+"/api/brief/apps/APP"); !strings.HasPrefix(body, "Hello apps/APP.\n# Cockpit row apps/APP") {
		t.Errorf("row brief:\n%s", body)
	}
	if _, body := get(t, srv.URL+"/api/brief/all"); !strings.HasPrefix(body, "Hello all.\n") {
		t.Errorf("combined brief:\n%s", body)
	}
}

// A -brief file may define an extension's part, which then replaces its default; one that asks
// for a field the part isn't given fails at start. A part can't take a core name.
func TestHooksBriefPart(t *testing.T) {
	setHooks(t)
	extraBriefParts = map[string]briefPartDef{"greeting": {Default: "Hello.", Sample: map[string]string{"Who": ""}}}
	bt, err := loadBriefText(briefFile(t, `{{define "greeting"}}Hi {{.Who}}{{end}}`))
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	bt.ExecuteTemplate(&out, "greeting", map[string]string{"Who": "you"})
	if out.String() != "Hi you" {
		t.Errorf("greeting = %q", out.String())
	}
	if _, err := loadBriefText(briefFile(t, `{{define "greeting"}}{{.Whom}}{{end}}`)); err == nil {
		t.Error("a part asking for a missing field loaded")
	}
	if _, err := loadBriefText(briefFile(t, `{{define "greting"}}x{{end}}`)); err == nil || !strings.Contains(err.Error(), "footer, greeting") {
		t.Errorf("a misspelt part: %v", err)
	}
	for _, name := range []string{"footer", "brief"} {
		extraBriefParts = map[string]briefPartDef{name: {Default: "x"}}
		if _, err := loadBriefText(""); err == nil {
			t.Errorf("an extension took the core's %s", name)
		}
	}
}

// ownerRoute: the path up to the first wildcard is the owner's, a trailing {$} or a path with
// no wildcard only itself; writes need the board's own page and, in strict mode, the proxy.
func TestHooksOwnerRoute(t *testing.T) {
	setHooks(t)
	ok := func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) }
	extraRoutes = append(extraRoutes, func(s *server, mux *http.ServeMux) {
		s.ownerRoute(mux, "POST /api/start/{group}/{name}", ok)
		s.ownerRoute(mux, "GET /api/plan", ok)
		s.ownerRoute(mux, "GET /api/jobs/{$}", ok)
	})
	srv, s := hookServerOf(t)
	for path, want := range map[string]bool{"/api/start/apps/APP": true, "/api/start/": true, "/api/starting": false,
		"/api/plan": true, "/api/plan/x": false, "/api/jobs/": true, "/api/jobs/1": false, "/api/board": false, "/api/dismiss/a/b": true} {
		if got := s.isOwnerRoute(httptest.NewRequest("POST", path, nil)); got != want {
			t.Errorf("%s: owner %v, want %v", path, got, want)
		}
	}
	if code, body := get(t, srv.URL+"/api/plan"); code != 200 || body != "ok" {
		t.Errorf("GET /api/plan: %d %q", code, body)
	}
	post := func(page bool) int {
		req, _ := http.NewRequest("POST", srv.URL+"/api/start/apps/APP", nil)
		if page {
			req.Header.Set("X-Cockpit", "1")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set("Origin", srv.URL)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := post(false); code != http.StatusForbidden {
		t.Errorf("a write from outside the page: %d", code)
	}
	if code := post(true); code != 200 {
		t.Errorf("a write from the page: %d", code)
	}
	s.strict = true
	if code := post(true); code != http.StatusForbidden {
		t.Errorf("a strict write that skipped the proxy: %d", code)
	}
}
