package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// In strict mode an owner write must have come through Caddy's socket, whatever wrapper a
// listener has: the routes themselves refuse one that didn't, however it dresses.
func TestStrictOwnerWritesNeedCaddy(t *testing.T) {
	s := &server{strict: true}
	for _, path := range []string{"/api/dismiss/g/A", "/api/restore/g/A"} {
		r := httptest.NewRequest(http.MethodPost, "http://board"+path, nil)
		for k, v := range map[string]string{"X-Cockpit": "1", "Sec-Fetch-Site": "same-origin", "Origin": "http://board"} {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
}
