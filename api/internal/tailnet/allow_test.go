package tailnet

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const conf = `# who may read the board
person=owner 1234567890123456
allow=nLAPTOP0001CNTRL owner laptop
allow=nPHONE00001CNTRL owner phone   # the phone
deny=nOLDBOX0001CNTRL oldbox
`

var (
	laptop  = &Who{StableID: "nLAPTOP0001CNTRL", Name: "laptop", User: 1234567890123456, ProfileID: 1234567890123456}
	gamebox = &Who{StableID: "nGAMEBOX001CNTRL", Name: "gamebox", User: 1234567890123456, ProfileID: 1234567890123456}
)

func TestParseAllow(t *testing.T) {
	if _, err := ParseAllow(conf); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		"",
		"person=owner 1234567890123456\n",
		"allow=nLAPTOP0001CNTRL owner laptop\n",
		"person=owner notanumber\nallow=x owner y\n",
		"person=owner 1\nallow=x owner\nbogus line\n",
		"person=owner 1\nallow=x owner\ncolour=red\n",
	} {
		if _, err := ParseAllow(bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}

func TestCheck(t *testing.T) {
	a, _ := ParseAllow(conf)
	if ok, why := a.Check(laptop); !ok {
		t.Errorf("laptop refused: %s", why)
	}
	ok, why := a.Check(gamebox)
	if ok || !strings.Contains(why, "allow=nGAMEBOX001CNTRL owner gamebox") {
		t.Errorf("an unlisted device should be told the line to add: %v %q", ok, why)
	}
	if ok, _ := a.Check(&Who{StableID: "nOLDBOX0001CNTRL", Name: "oldbox", User: 1234567890123456, ProfileID: 1234567890123456}); ok {
		t.Error("a denied device got in")
	}
	tagged := *laptop
	tagged.Tags = []string{"tag:server"}
	if ok, _ := a.Check(&tagged); ok {
		t.Error("a tagged node got in")
	}
	shared := *laptop
	shared.ProfileID = 99 // someone else's login on a shared device
	if ok, _ := a.Check(&shared); ok {
		t.Error("the wrong user got in")
	}
}

func TestGate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allow.conf")
	var whoFor = map[string]*Who{"100.64.0.1:1": laptop, "100.64.0.4:1": gamebox}
	g := NewGate(path, func(_ context.Context, addr string) (*Who, error) {
		if w, ok := whoFor[addr]; ok {
			return w, nil
		}
		return nil, errors.New(addr + " is not on the tailnet")
	})
	h := g.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("board")) }))
	get := func(addr string) (int, string) {
		req := httptest.NewRequest("GET", "/api/board", nil)
		req.RemoteAddr = addr
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}

	if code, body := get("100.64.0.1:1"); code != 403 || !strings.Contains(body, "allowlist can't be read") {
		t.Errorf("no allow.conf must lock everyone out: %d %q", code, body)
	}

	os.WriteFile(path, []byte(conf), 0o644)
	g.checked = time.Time{}
	if code, body := get("100.64.0.1:1"); code != 200 || body != "board" {
		t.Errorf("laptop: %d %q", code, body)
	}
	if code, body := get("100.64.0.4:1"); code != 403 || !strings.Contains(body, "allow=nGAMEBOX001CNTRL") {
		t.Errorf("gamebox: %d %q", code, body)
	}
	if code, _ := get("203.0.113.9:1"); code != 403 {
		t.Errorf("off the tailnet: %d", code)
	}

	// Adding the suggested line lets gamebox in without a restart.
	os.WriteFile(path, []byte(conf+"allow=nGAMEBOX001CNTRL owner gamebox\n"), 0o644)
	later := time.Now().Add(time.Minute)
	os.Chtimes(path, later, later)
	g.checked = time.Time{}
	if code, _ := get("100.64.0.4:1"); code != 200 {
		t.Errorf("gamebox after adding it: %d", code)
	}

	// A broken edit locks everyone out rather than opening the board.
	os.WriteFile(path, []byte("allow everyone\n"), 0o644)
	later = later.Add(time.Minute)
	os.Chtimes(path, later, later)
	g.checked = time.Time{}
	if code, _ := get("100.64.0.1:1"); code != 403 {
		t.Errorf("broken allow.conf: %d", code)
	}
}

func TestShortName(t *testing.T) {
	for _, tc := range []struct{ computed, fqdn, want string }{
		{"gamebox", "gamebox.tail0000.ts.net.", "gamebox"},
		{"", "OLDBOX.tail0000.ts.net.", "oldbox"},
	} {
		if got, err := ShortName(tc.computed, tc.fqdn); err != nil || got != tc.want {
			t.Errorf("%q %q: got %q %v", tc.computed, tc.fqdn, got, err)
		}
	}
	if _, err := ShortName("", ""); err == nil {
		t.Error("no name should be an error")
	}
}
