package engine

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"cockpit/api/internal/config"
)

func pull(t *testing.T, yaml string) Result {
	t.Helper()
	rows, err := config.Parse([]byte(yaml))
	checks := config.Checks(rows)
	if err != nil {
		t.Fatal(err)
	}
	c := checks[0]
	ctx, cancel := context.WithTimeout(context.Background(), c.Timeout)
	defer cancel()
	return NewProber()(ctx, c)
}

func TestTCP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if r := pull(t, `[{name: A, group: g, tcp: "`+addr+`"}]`); r.State != GO {
		t.Errorf("open port: %+v", r)
	}
	ln.Close()
	r := pull(t, `[{name: A, group: g, tcp: "`+addr+`"}]`)
	if r.State != FAULT || !strings.Contains(r.Detail, "refused") {
		t.Errorf("closed port: %+v", r)
	}
}

func TestHTTP(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/ok", func(w http.ResponseWriter, r *http.Request) {})
	mux.HandleFunc("/stale", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) })
	mux.HandleFunc("/moved", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/ok", 302) })
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	for _, tc := range []struct {
		yaml   string
		state  State
		detail string
	}{
		{`[{name: A, group: g, http: "` + srv.URL + `/ok"}]`, GO, "200"},
		{`[{name: A, group: g, http: "` + srv.URL + `/stale"}]`, FAULT, "status 503 in "},
		{`[{name: A, group: g, http: "` + srv.URL + `/stale", status: 503}]`, GO, "503"},
		{`[{name: A, group: g, http: "` + srv.URL + `/moved"}]`, FAULT, "status 302"},
		{`[{name: A, group: g, http: "` + srv.URL + `/slow", timeout: 200ms}]`, FAULT, "timed out waiting for 127.0.0.1:"},
	} {
		start := time.Now()
		r := pull(t, tc.yaml)
		if r.State != tc.state || !strings.Contains(r.Detail, tc.detail) {
			t.Errorf("%s: got %s %q, want %s %q", tc.yaml, r.State, r.Detail, tc.state, tc.detail)
		}
		if time.Since(start) > 2*time.Second {
			t.Errorf("%s: took %s, the timeout didn't hold", tc.yaml, time.Since(start))
		}
	}
}

func TestExec(t *testing.T) {
	for _, tc := range []struct {
		yaml   string
		state  State
		value  string
		detail string
	}{
		{`[{name: A, group: g, exec: "echo 64%; echo second line"}]`, GO, "64%", ""},
		{`[{name: A, group: g, exec: "echo filling; exit 1"}]`, HOLD, "filling", "exit 1: filling"},
		{`[{name: A, group: g, exec: "exit 2"}]`, FAULT, "", "exit 2"},
		{`[{name: A, group: g, exec: "exit 3"}]`, UNKNOWN, "", "exit 3"},
		{`[{name: A, group: g, exec: "exit 7"}]`, UNKNOWN, "", "exit 7"},
		{`[{name: A, group: g, exec: [/nonexistent/cockpit-probe]}]`, UNKNOWN, "", "could not run"},
		{`[{name: A, group: g, exec: "sleep 10", timeout: 200ms}]`, UNKNOWN, "", "timed out"},
	} {
		start := time.Now()
		r := pull(t, tc.yaml)
		if r.State != tc.state || r.Value != tc.value || !strings.Contains(r.Detail, tc.detail) {
			t.Errorf("%s: got %s %q %q, want %s %q %q", tc.yaml, r.State, r.Value, r.Detail, tc.state, tc.value, tc.detail)
		}
		if time.Since(start) > 3*time.Second {
			t.Errorf("%s: took %s, the timeout didn't hold", tc.yaml, time.Since(start))
		}
	}
}

// A tailnet name that won't resolve is the cockpit failing to ask, not the service
// failing to answer. A public name that won't resolve is the outage itself.
func TestUnresolvedTailnetNameIsUnknown(t *testing.T) {
	lookup := &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "x", IsNotFound: true}}
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connect: connection refused")}
	for _, tc := range []struct {
		host   string
		err    error
		state  State
		detail string
	}{
		{"gamebox.tail0000.ts.net", lookup, UNKNOWN, "could not resolve: no such host"},
		{"gamebox.tail0000.ts.net.", lookup, UNKNOWN, "could not resolve: no such host"},
		{"gamebox.tail0000.ts.net", refused, FAULT, "connection refused"},
		{"mc.example.com", lookup, FAULT, "no such host"},
		{"100.64.0.2", refused, FAULT, "connection refused"},
	} {
		state, detail := failed(context.Background(), tc.host, tc.err)
		if state != tc.state || detail != tc.detail {
			t.Errorf("%s, %v: got %s %q, want %s %q", tc.host, tc.err, state, detail, tc.state, tc.detail)
		}
	}
}

// A timeout says which step it was in: that is what tells a slow resolver from a
// server that didn't answer.
func TestTimeoutNamesTheStep(t *testing.T) {
	ctx, ph := traced(context.Background())
	tr := httptrace.ContextClientTrace(ctx)
	if got := ph.where("timed out"); got != "" {
		t.Errorf("nothing started: %q", got)
	}
	tr.DNSStart(httptrace.DNSStartInfo{Host: "mc.example.com"})
	if got := ph.where("timed out"); got != " in lookup" {
		t.Errorf("lookup: %q", got)
	}
	if got := ph.where("connection refused"); got != "" {
		t.Errorf("not a timeout: %q", got)
	}
	tr.DNSDone(httptrace.DNSDoneInfo{})
	tr.ConnectStart("tcp", "203.0.113.7:25565")
	if got := ph.where("timed out"); !strings.HasPrefix(got, " connecting to 203.0.113.7:25565 (lookup ") {
		t.Errorf("connect: %q", got)
	}
	tr.ConnectDone("tcp", "203.0.113.7:25565", nil)
	tr.TLSHandshakeStart()
	if got := ph.where("timed out"); !strings.HasPrefix(got, " in TLS with 203.0.113.7:25565") {
		t.Errorf("tls: %q", got)
	}
}

func TestSharedGET(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(50 * time.Millisecond)
	}))
	defer srv.Close()
	rows, err := config.Parse([]byte(`
- {name: A, group: g, http: "` + srv.URL + `/x"}
- {name: B, group: g, http: "` + srv.URL + `/x", status: 503}
- {name: C, group: g, http: "` + srv.URL + `/y"}
`))
	if err != nil {
		t.Fatal(err)
	}
	checks := config.Checks(rows)
	probe := NewProber()
	ctx := withShared(context.Background())
	results := make([]Result, len(checks))
	var wg sync.WaitGroup
	for i, c := range checks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = probe(ctx, c)
		}()
	}
	wg.Wait()
	if hits.Load() != 2 {
		t.Errorf("%d requests for two URLs", hits.Load())
	}
	// each check judges the shared answer its own way
	if results[0].State != GO || results[1].State != FAULT || !strings.Contains(results[1].Detail, "expected 503") {
		t.Errorf("A %+v, B %+v", results[0], results[1])
	}
	// later in the same cycle, the answer is reused
	if r := probe(ctx, checks[0]); r.State != GO || hits.Load() != 2 {
		t.Errorf("reuse: %+v after %d requests", r, hits.Load())
	}
	// a retry asks again
	if probe(unshared(ctx), checks[0]); hits.Load() != 3 {
		t.Errorf("unshared: %d requests, want 3", hits.Load())
	}
}

func TestTCPWithTLS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	addr := srv.Listener.Addr().String()
	if r := pull(t, `[{name: A, group: g, tcp: "`+addr+`", tls: true}]`); r.State != GO || !strings.HasPrefix(r.Detail, "TLS in ") {
		t.Errorf("TLS server: %+v", r)
	}

	// a port that answers but doesn't speak TLS
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conn.Write([]byte("SSH-2.0-not-tls\r\n"))
			conn.Close()
		}
	}()
	addr = ln.Addr().String()
	if r := pull(t, `[{name: A, group: g, tcp: "`+addr+`", tls: true}]`); r.State != FAULT || !strings.HasPrefix(r.Detail, "TLS: ") {
		t.Errorf("plain port with tls: %+v", r)
	}
	if r := pull(t, `[{name: A, group: g, tcp: "`+addr+`"}]`); r.State != GO {
		t.Errorf("plain port without tls: %+v", r)
	}
}

// A reply longer than what the probe parses is still read to its end, so the server
// sees a finished request rather than a client that hung up mid-reply (Caddy logs that
// as "aborting with incomplete response", once a minute per row).
func TestHTTPReadsTheWholeReply(t *testing.T) {
	wrote := make(chan error, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		chunk := []byte(strings.Repeat("x", 16<<10))
		for range 32 { // 512 KiB, well past the 64 KiB the probe parses
			if _, err := w.Write(chunk); err != nil {
				wrote <- err
				return
			}
			w.(http.Flusher).Flush()
			time.Sleep(time.Millisecond)
		}
		wrote <- nil
	}))
	defer srv.Close()
	if r := pull(t, `[{name: A, group: g, http: "`+srv.URL+`/big"}]`); r.State != GO {
		t.Fatalf("got %s %q", r.State, r.Detail)
	}
	select {
	case err := <-wrote:
		if err != nil {
			t.Errorf("the server's write failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("the server never finished writing")
	}
}

// A field check on a reply that was cut off is FAULT with the read error, and one on a reply
// past the 64 KB it reads says so, not "reply is not JSON" (code review 2026-12-07, finding 14).
func TestHTTPFieldOnACutOrLongReply(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/ok", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"v": 1}`)) })
	mux.HandleFunc("/cut", func(w http.ResponseWriter, r *http.Request) {
		// The headers promise more than the body holds, then the connection closes.
		w.Header().Set("Content-Length", "100")
		w.Write([]byte(`{"v": 1`))
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	})
	mux.HandleFunc("/long", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"pad": "` + strings.Repeat("x", 70<<10) + `", "v": 1}`))
	})
	mux.HandleFunc("/edge", func(w http.ResponseWriter, r *http.Request) { // exactly 64 KB
		const tail = `", "v": 1}`
		w.Write([]byte(`{"pad": "` + strings.Repeat("x", maxBody-len(`{"pad": "`)-len(tail)) + tail))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	for _, tc := range []struct {
		path   string
		state  State
		detail string
	}{
		{"/ok", GO, ""},
		{"/cut", FAULT, "reply cut off: "},
		{"/long", UNKNOWN, "reply is over 64 KB"},
		{"/edge", GO, ""},
	} {
		r := pull(t, `[{name: A, group: g, http: "`+srv.URL+tc.path+`", field: v, expect: 1}]`)
		if r.State != tc.state || !strings.Contains(r.Detail, tc.detail) {
			t.Errorf("%s: got %s %q, want %s %q", tc.path, r.State, r.Detail, tc.state, tc.detail)
		}
	}
}
