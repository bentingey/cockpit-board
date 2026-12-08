package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

// heartbeat is the dead-man's switch (docs/design.md, "Phone alerts"): every cycle it
// pings a Healthchecks.io check, and if the pings stop, Healthchecks emails. It says
// nothing about the checks themselves; it only proves the cycles are still running.
type heartbeat struct {
	url    string
	client *http.Client
	busy   atomic.Bool
	status atomic.Value // "OK", "FAILING" or "OFF"
	// every is the cycle interval: an OK older than three of them reads STALE, because the
	// cycles that send the pings have stopped. Zero never goes stale.
	every  time.Duration
	lastOK atomic.Int64 // unix nanoseconds of the last good ping
	now    func() time.Time
}

// staleAfter is how many intervals without a good ping turn OK into STALE.
const staleAfter = 3

// newHeartbeat reads the ping URL from path, or else from the systemd credential
// "healthchecks". No URL means the switch is off, which the board's footer shows.
func newHeartbeat(path string) *heartbeat {
	h := &heartbeat{client: &http.Client{Timeout: 10 * time.Second}, now: time.Now}
	h.status.Store("OFF")
	if path == "" {
		if dir := os.Getenv("CREDENTIALS_DIRECTORY"); dir != "" {
			path = filepath.Join(dir, "healthchecks")
		}
	}
	if path == "" {
		log.Printf("heartbeat: no Healthchecks URL; the dead-man's switch is off")
		return h
	}
	data, err := os.ReadFile(path)
	h.url = strings.TrimSpace(string(data))
	if err != nil || !strings.HasPrefix(h.url, "https://") {
		log.Printf("heartbeat: no Healthchecks URL in %s; the dead-man's switch is off", path)
		h.url = ""
	}
	return h
}

// ping sends one ping in the background, unless the last is still going.
func (h *heartbeat) ping() {
	if h.url == "" || !h.busy.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer h.busy.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, h.url, nil)
		resp, err := h.client.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		if err != nil || resp.StatusCode != http.StatusOK {
			if h.status.Swap("FAILING") != "FAILING" {
				log.Printf("heartbeat: ping failed: %s", pingError(resp, err))
			}
			return
		}
		h.lastOK.Store(h.now().UnixNano())
		if h.status.Swap("OK") != "OK" {
			log.Printf("heartbeat: ping OK")
		}
	}()
}

// pingError says why a ping failed without the ping URL, which is the check's only secret:
// net/http's errors quote the URL in full (so a failed ping would put it in the journal).
func pingError(resp *http.Response, err error) string {
	if err == nil {
		return resp.Status
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err.Error()
	}
	return "request failed"
}

// state is what the footer shows after "HC": OK, FAILING, OFF, or STALE once the last good
// ping is more than three intervals old (the result of the last ping says nothing once the
// pings have stopped going out).
func (h *heartbeat) state() string {
	s := h.status.Load().(string)
	if s == "OK" && h.every > 0 && h.now().Sub(time.Unix(0, h.lastOK.Load())) > staleAfter*h.every {
		return "STALE"
	}
	return s
}

// off says there is no ping URL. state() also reads "OFF" until the first ping, so the
// board's switch panel must ask this, not state().
func (h *heartbeat) off() bool { return h.url == "" }
