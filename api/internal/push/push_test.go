package push

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"cockpit/api/internal/engine"
)

// nodeOf lists the one machine these tests push as, with its stable ID.
func nodeOf(name string) string {
	return map[string]string{"gamebox": "nGAMEBOX001CNTRL", "laptop": "nLAPTOP0001CNTRL"}[name]
}

// admitOf is nodeOf as the admit function the handler takes.
func admitOf(name, id string, store func()) (string, bool) {
	want := nodeOf(name)
	if want == "" || want != id {
		return want, false
	}
	if store != nil {
		store()
	}
	return want, true
}

func post(t *testing.T, h http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/push", strings.NewReader(body))
	req.RemoteAddr = "100.64.0.4:51234"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestPush(t *testing.T) {
	store := engine.NewFactStore()
	now := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	var asked string
	h := Handler(store, func(_ context.Context, addr string) (string, string, error) {
		asked = addr
		return "gamebox", "nGAMEBOX001CNTRL", nil
	}, func(string) bool { return true }, admitOf, func() time.Time { return now }, t.Logf)

	w := post(t, h, `{"interval": "1m", "facts": {"disk.root.used_pct": "64%", "n": 12, "ok": true}}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"from":"gamebox"`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if asked != "100.64.0.4:51234" {
		t.Errorf("identified %q, want the connection's address", asked)
	}
	f, ok := store.Get("gamebox", "disk.root.used_pct")
	if !ok || f.Value != "64%" || !f.At.Equal(now) || f.Interval != time.Minute {
		t.Errorf("stored %+v", f)
	}

	// A note is stored with its fact, and cut if it runs long.
	post(t, h, `{"interval": "1m", "facts": {"n": 13}, "notes": {"n": "`+strings.Repeat("é", MaxNote)+`"}}`)
	if f, _ := store.Get("gamebox", "n"); len(f.Note) != MaxNote || !utf8.ValidString(f.Note) {
		t.Errorf("note is %d bytes, want %d of valid UTF-8", len(f.Note), MaxNote)
	}

	// The next push replaces the set: a fact that stops being sent is gone.
	post(t, h, `{"interval": "1m", "facts": {"n": 13}}`)
	if _, ok := store.Get("gamebox", "disk.root.used_pct"); ok {
		t.Error("a fact missing from the latest push should be dropped")
	}
	if f, _ := store.Get("gamebox", "n"); f.Value != 13.0 {
		t.Errorf("n = %v", f.Value)
	}
}

func TestPushListCap(t *testing.T) {
	store := engine.NewFactStore()
	h := Handler(store, func(context.Context, string) (string, string, error) {
		return "gamebox", "nGAMEBOX001CNTRL", nil
	}, func(string) bool { return true }, admitOf, time.Now, t.Logf)
	list := func(n int) string {
		lines := make([]string, n)
		for i := range lines {
			lines[i] = fmt.Sprintf(`"unit-%03d running"`, i)
		}
		return strings.Join(lines, ",")
	}

	// A machine with many services keeps them all: the old cap of 40 hid every unit past the 40th.
	if w := post(t, h, `{"interval": "1m", "facts": {"units": "ok"}, "lists": {"units": [`+list(120)+`]}}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if f, _ := store.Get("gamebox", "units"); len(f.List) != 120 || f.List[119] != "unit-119 running" {
		t.Errorf("kept %d lines, want all 120", len(f.List))
	}

	// A list past the cap is cut to MaxList lines, and the body still fits in MaxBody.
	body := `{"interval": "1m", "facts": {"units": "ok"}, "lists": {"units": [` + list(MaxList+50) + `]}}`
	if len(body) > MaxBody {
		t.Fatalf("test body is %d bytes, over MaxBody", len(body))
	}
	if w := post(t, h, body); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if f, _ := store.Get("gamebox", "units"); len(f.List) != MaxList {
		t.Errorf("kept %d lines, want MaxList (%d)", len(f.List), MaxList)
	}

	// MaxList full-length lines fit in one push.
	if MaxList*(MaxNote+3) > MaxBody {
		t.Errorf("MaxList lines of MaxNote bytes (%d) don't fit in MaxBody (%d)", MaxList*(MaxNote+3), MaxBody)
	}
}

func TestPushTakesTheLongestInterval(t *testing.T) {
	h := Handler(engine.NewFactStore(), func(context.Context, string) (string, string, error) { return "laptop", "nLAPTOP0001CNTRL", nil },
		func(string) bool { return true }, admitOf, time.Now, t.Logf)
	if w := post(t, h, `{"interval": "15m", "facts": {"a": "x"}}`); w.Code != 200 {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

func TestPushRefusals(t *testing.T) {
	store := engine.NewFactStore()
	yes := func(string) bool { return true }
	ok := Handler(store, func(context.Context, string) (string, string, error) { return "laptop", "nLAPTOP0001CNTRL", nil }, yes, admitOf, time.Now, t.Logf)
	for _, tc := range []struct {
		body string
		code int
		want string
	}{
		{`{"interval": "1m", "facts": {"a": {"nested": 1}}}`, 400, "want a string"},
		{`{"interval": "1m", "facts": {"a": null}}`, 400, "want a string"},
		{`{"interval": "1s", "facts": {"a": "x"}}`, 400, "interval"},
		{`{"interval": "2d", "facts": {"a": "x"}}`, 400, "interval"},
		{`{"interval": "24h", "facts": {"a": "x"}}`, 400, "interval"},
		{`{"interval": "16m", "facts": {"a": "x"}}`, 400, "interval"},
		{`{"facts": {"a": "x"}}`, 400, "interval"},
		{`{"interval": "1m", "facts": {}, "from": "oldbox"}`, 400, "unknown field"},
		{`{"interval": "1m", "facts": {"a": "x"}, "notes": {"b": "y"}}`, 400, "isn't in facts"},
		{`not json`, 400, "bad push"},
		{`{"interval": "1m", "facts": {"a": "` + strings.Repeat("x", MaxBody) + `"}}`, 400, "too large"},
	} {
		w := post(t, ok, tc.body)
		if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("%.60s: %d %q, want %d %q", tc.body, w.Code, w.Body, tc.code, tc.want)
		}
	}
	if _, ok := store.Get("laptop", "a"); ok {
		t.Error("a refused push was stored")
	}

	stranger := Handler(store, func(context.Context, string) (string, string, error) {
		return "", "", errors.New("203.0.113.9:1 is not on the tailnet")
	}, yes, admitOf, time.Now, t.Logf)
	if w := post(t, stranger, `{"interval": "1m", "facts": {"a": "x"}}`); w.Code != 403 {
		t.Errorf("unidentified sender: %d", w.Code)
	}

	phone := Handler(store, func(context.Context, string) (string, string, error) {
		return "phone", "nPHONE00002CNTRL", nil
	},
		func(name string) bool { return name == "gamebox" }, admitOf, time.Now, t.Logf)
	if w := post(t, phone, `{"interval": "1m", "facts": {"a": "x"}}`); w.Code != 403 {
		t.Errorf("a device checks.yaml reads nothing from: %d", w.Code)
	}
	if _, ok := store.Get("phone", "a"); ok {
		t.Error("a refused push was stored")
	}
}

// A node whose name matches a machine but whose stable ID is not the listed one is refused
// with 403, its facts are not stored, and the refusal is logged once a minute per node
func TestPushNeedsTheListedNode(t *testing.T) {
	store := engine.NewFactStore()
	clock := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var logs []string
	logf := func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
	id := "nImposter11CNTRL"
	h := Handler(store, func(context.Context, string) (string, string, error) { return "gamebox", id, nil },
		func(string) bool { return true }, admitOf, func() time.Time { return clock }, logf)
	const body = `{"interval": "1m", "facts": {"a": "x"}}`

	if w := post(t, h, body); w.Code != 403 || !strings.Contains(w.Body.String(), "its own node") {
		t.Fatalf("a node that only borrows the name: %d %q", w.Code, w.Body)
	}
	if _, ok := store.Get("gamebox", "a"); ok {
		t.Error("a refused push was stored")
	}
	if len(logs) != 1 || !strings.Contains(logs[0], id) || !strings.Contains(logs[0], "nGAMEBOX001CNTRL") {
		t.Fatalf("log after the first refusal: %q", logs)
	}

	// The same node again inside a minute is refused but not logged; after a minute, logged again.
	clock = clock.Add(30 * time.Second)
	if w := post(t, h, body); w.Code != 403 {
		t.Errorf("second push: %d", w.Code)
	}
	if len(logs) != 1 {
		t.Errorf("logged twice inside a minute: %q", logs)
	}
	clock = clock.Add(31 * time.Second)
	post(t, h, body)
	if len(logs) != 2 {
		t.Errorf("not logged again after a minute: %q", logs)
	}

	// Another node is logged on its own clock.
	id = "nOther22CNTRL"
	post(t, h, body)
	if len(logs) != 3 {
		t.Errorf("a second node's refusal wasn't logged: %q", logs)
	}

	// A machine checks.yaml lists no node for is refused too, whoever calls.
	none := Handler(store, func(context.Context, string) (string, string, error) { return "newbox", "nNew33CNTRL", nil },
		func(string) bool { return true }, admitOf, time.Now, t.Logf)
	if w := post(t, none, body); w.Code != 403 {
		t.Errorf("a machine with no node listed: %d", w.Code)
	}
}

// A body that stalls while the node is revoked stores nothing.
func TestPushRevokedMidBody(t *testing.T) {
	store := engine.NewFactStore()
	var mu sync.Mutex
	revoked := false
	admit := func(name, id string, st func()) (string, bool) {
		mu.Lock()
		defer mu.Unlock()
		if revoked {
			return "", false
		}
		return admitOf(name, id, st)
	}
	h := Handler(store, func(context.Context, string) (string, string, error) { return "laptop", "nLAPTOP0001CNTRL", nil },
		func(string) bool { return true }, admit, time.Now, t.Logf)
	pr, pw := io.Pipe()
	req := httptest.NewRequest(http.MethodPost, "/api/push", pr)
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { h.ServeHTTP(w, req); close(done) }()
	pw.Write([]byte(`{"interval": "1m", `))
	mu.Lock()
	revoked = true // a reload removes the node while the body is in flight
	mu.Unlock()
	pw.Write([]byte(`"facts": {"n": 1}}`))
	pw.Close()
	<-done
	if w.Code != 403 {
		t.Errorf("code %d, want 403", w.Code)
	}
	if _, ok := store.Get("laptop", "n"); ok {
		t.Error("facts stored after the node was revoked")
	}
}
