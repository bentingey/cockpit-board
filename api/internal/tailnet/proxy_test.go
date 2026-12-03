package tailnet

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBehindProxy(t *testing.T) {
	proxies, err := ParseProxies("127.0.0.1, 100.64.0.6")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseProxies("caddy"); err == nil {
		t.Error("a name is not an address")
	}
	var saw string
	h := BehindProxy(proxies, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { saw = r.RemoteAddr }))
	for _, c := range []struct {
		why, peer string
		xff       []string
		want      string
	}{
		{"the proxy passes the device on", "127.0.0.1:4000", []string{"100.64.0.1"}, "100.64.0.1:0"},
		{"the tailnet-address proxy too", "100.64.0.6:4000", []string{"100.64.0.1"}, "100.64.0.1:0"},
		{"only the proxy's own entry counts", "127.0.0.1:4000", []string{"100.64.0.1, 100.64.0.4"}, "100.64.0.4:0"},
		{"across repeated headers too", "127.0.0.1:4000", []string{"100.64.0.1", "100.64.0.4"}, "100.64.0.4:0"},
		{"a device can't name itself", "100.64.0.4:4000", []string{"100.64.0.1"}, "100.64.0.4:4000"},
		{"the host itself, no proxy involved", "100.64.0.6:4000", nil, "100.64.0.6:4000"},
		{"junk is refused, not treated as the proxy", "127.0.0.1:4000", []string{"laptop"}, "invalid:0"},
	} {
		req := httptest.NewRequest("GET", "/api/board", nil)
		req.RemoteAddr = c.peer
		for _, v := range c.xff {
			req.Header.Add("X-Forwarded-For", v)
		}
		h.ServeHTTP(httptest.NewRecorder(), req)
		if saw != c.want {
			t.Errorf("%s: saw %q, want %q", c.why, saw, c.want)
		}
	}

	// With no proxies configured the header is never read.
	plain := BehindProxy(nil, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { saw = r.RemoteAddr }))
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:4000"
	req.Header.Set("X-Forwarded-For", "100.64.0.1")
	plain.ServeHTTP(httptest.NewRecorder(), req)
	if saw != "127.0.0.1:4000" {
		t.Errorf("no proxies: saw %q", saw)
	}
}
