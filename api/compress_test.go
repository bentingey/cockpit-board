package main

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cockpit/api/internal/config"
	"cockpit/api/internal/engine"
	"cockpit/api/internal/history"
)

// newWireServer serves a board of one row and a web folder holding a script, a style, a font and the page.
func newWireServer(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "checks.yaml")
	os.WriteFile(path, []byte(`- {name: GAME, group: games, tcp: "h:25565"}`), 0o644)
	web := filepath.Join(dir, "web")
	os.MkdirAll(filepath.Join(web, "assets"), 0o755)
	big := strings.Repeat("const a = 1;\n", 400)
	os.WriteFile(filepath.Join(web, "assets", "index-abc.js"), []byte(big), 0o644)
	os.WriteFile(filepath.Join(web, "assets", "index-abc.css"), []byte(strings.Repeat("a{b:c}\n", 400)), 0o644)
	os.WriteFile(filepath.Join(web, "assets", "font-abc.woff2"), []byte(big), 0o644)
	os.WriteFile(filepath.Join(web, "index.html"), []byte("<!doctype html><title>x</title>"), 0o644)
	e, err := engine.New(engine.Options{Path: path, Logf: func(string, ...any) {},
		Probe: func(context.Context, config.Check) engine.Result { return engine.Result{State: engine.GO} }})
	if err != nil {
		t.Fatal(err)
	}
	hist, err := history.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer((&server{e: e, hist: hist, web: web}).routes())
	t.Cleanup(srv.Close)
	return srv, big
}

// wireGet reads url with the given headers, without the transport's own gzip handling.
func wireGet(t *testing.T, url string, hdr map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := (&http.Client{Transport: &http.Transport{DisableCompression: true}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, body
}

func gunzip(t *testing.T, b []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(strings.NewReader(string(b)))
	if err != nil {
		t.Fatalf("not gzip: %v", err)
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestBoardIsCompactAndGzipped(t *testing.T) {
	srv, _ := newWireServer(t)
	resp, plain := wireGet(t, srv.URL+"/api/board", nil)
	if resp.Header.Get("Content-Encoding") != "" || resp.Header.Get("Vary") != "Accept-Encoding" {
		t.Errorf("without Accept-Encoding: %v", resp.Header)
	}
	if strings.Contains(string(plain), "\n  ") {
		t.Errorf("the board is indented: %.60q", plain)
	}
	if err := json.Unmarshal(plain, &engine.Board{}); err != nil {
		t.Fatal(err)
	}
	resp, zipped := wireGet(t, srv.URL+"/api/board", map[string]string{"Accept-Encoding": "gzip, br"})
	if resp.Header.Get("Content-Encoding") != "gzip" || resp.Header.Get("Content-Length") != "" && resp.ContentLength != int64(len(zipped)) {
		t.Errorf("gzip answer: %v", resp.Header)
	}
	var b engine.Board
	if err := json.Unmarshal(gunzip(t, zipped), &b); err != nil || len(b.Groups) != 1 {
		t.Errorf("gunzipped board: %v %+v", err, b.Groups)
	}
	if len(zipped) >= len(plain) {
		t.Errorf("gzip did not shrink the board: %d >= %d", len(zipped), len(plain))
	}
	if r, body := wireGet(t, srv.URL+"/api/board", map[string]string{"Accept-Encoding": "gzip;q=0"}); r.Header.Get("Content-Encoding") != "" || json.Unmarshal(body, &engine.Board{}) != nil {
		t.Errorf("gzip;q=0 still compressed")
	}
}

func TestBoardETagGives304(t *testing.T) {
	srv, _ := newWireServer(t)
	first, _ := wireGet(t, srv.URL+"/api/board", nil)
	etag := first.Header.Get("ETag")
	if !strings.HasPrefix(etag, `W/"`) {
		t.Fatalf("ETag %q", etag)
	}
	// generated_at moves between the two reads; the tag must not.
	resp, body := wireGet(t, srv.URL+"/api/board", map[string]string{"If-None-Match": etag})
	if resp.StatusCode != http.StatusNotModified || len(body) != 0 {
		t.Fatalf("repeat poll: %d, %d bytes", resp.StatusCode, len(body))
	}
	if resp.Header.Get("ETag") != etag || resp.Header.Get("Date") == "" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("304 headers: %v", resp.Header)
	}
	if r, _ := wireGet(t, srv.URL+"/api/board", map[string]string{"If-None-Match": `"other", ` + etag}); r.StatusCode != http.StatusNotModified {
		t.Errorf("tag in a list: %d", r.StatusCode)
	}
	if r, body := wireGet(t, srv.URL+"/api/board", map[string]string{"If-None-Match": `W/"stale"`}); r.StatusCode != 200 || len(body) == 0 {
		t.Errorf("stale tag: %d", r.StatusCode)
	}
}

func TestAssetsGzipAndImmutable(t *testing.T) {
	srv, big := newWireServer(t)
	for _, name := range []string{"index-abc.js", "index-abc.css"} {
		r, body := wireGet(t, srv.URL+"/assets/"+name, map[string]string{"Accept-Encoding": "gzip"})
		if r.Header.Get("Content-Encoding") != "gzip" || r.Header.Get("Cache-Control") != immutableAsset {
			t.Errorf("%s: %v", name, r.Header)
		}
		if len(body) >= len(big)/2 {
			t.Errorf("%s: %d bytes on the wire", name, len(body))
		}
		if !strings.Contains(string(gunzip(t, body)), "{") && !strings.Contains(string(gunzip(t, body)), "const") {
			t.Errorf("%s: wrong content", name)
		}
	}
	if r, body := wireGet(t, srv.URL+"/assets/index-abc.js", nil); r.Header.Get("Content-Encoding") != "" || string(body) != big {
		t.Errorf("plain script: %v", r.Header)
	}
	// A font is already compressed; it is cached for good but not gzipped.
	if r, _ := wireGet(t, srv.URL+"/assets/font-abc.woff2", map[string]string{"Accept-Encoding": "gzip"}); r.Header.Get("Content-Encoding") != "" || r.Header.Get("Cache-Control") != immutableAsset {
		t.Errorf("font: %v", r.Header)
	}
	// A missing asset is not cached for a year; the page itself is never cached.
	if r, _ := wireGet(t, srv.URL+"/assets/gone.js", nil); r.StatusCode != 404 || strings.Contains(r.Header.Get("Cache-Control"), "immutable") {
		t.Errorf("missing asset: %d %v", r.StatusCode, r.Header)
	}
	if r, _ := wireGet(t, srv.URL+"/", nil); r.Header.Get("Cache-Control") != "no-cache" {
		t.Errorf("page: %v", r.Header)
	}
	if r, _ := wireGet(t, srv.URL+"/assets/", nil); strings.Contains(r.Header.Get("Cache-Control"), "immutable") {
		t.Errorf("the folder listing is cached for good: %v", r.Header)
	}
	if r, _ := wireGet(t, srv.URL+"/assets/index-abc.js", map[string]string{"Accept-Encoding": "gzip"}); r.Header.Get("Accept-Ranges") != "" {
		t.Errorf("a gzipped answer offers byte ranges: %v", r.Header)
	}
	// A range read goes out as the file is.
	if r, body := wireGet(t, srv.URL+"/assets/index-abc.js", map[string]string{"Accept-Encoding": "gzip", "Range": "bytes=0-9"}); r.StatusCode != 206 || len(body) != 10 || r.Header.Get("Content-Encoding") != "" {
		t.Errorf("range: %d %d %v", r.StatusCode, len(body), r.Header)
	}
}

func TestAcceptsGzip(t *testing.T) {
	for h, want := range map[string]bool{"": false, "br": false, "gzip": true, "gzip, br, zstd": true, "br;q=1, GZIP;q=0.5": true, "gzip;q=0": false, "gzip; q=0.0, br": false, "x-gzip": false} {
		if got := acceptsGzip(h); got != want {
			t.Errorf("acceptsGzip(%q) = %v", h, got)
		}
	}
}
