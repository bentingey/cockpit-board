package engine

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"os/exec"
	"strings"
	"sync"
	"time"

	"cockpit/api/internal/config"
)

// Prober runs one pull or exec check. ctx carries the check's timeout.
type Prober func(ctx context.Context, c config.Check) Result

// NewProber returns the real prober: tcp and http over the network, exec as a local
// command. The http client is shared and holds no connections between runs, so every
// run measures a fresh connection.
func NewProber() Prober {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableKeepAlives = true
	client := &http.Client{
		Transport: transport,
		// The expected status is compared with what the URL itself answers, so a
		// redirect is reported as the 3xx it is rather than followed.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return func(ctx context.Context, c config.Check) Result {
		switch c.Kind {
		case config.TCP:
			return probeTCP(ctx, c)
		case config.Minecraft:
			return probeMinecraft(ctx, c)
		case config.HTTP:
			return probeHTTP(ctx, client, c)
		case config.Exec:
			return probeExec(ctx, c)
		}
		return Result{State: UNKNOWN, Detail: "not a pull check: " + string(c.Kind)}
	}
}

func probeTCP(ctx context.Context, c config.Check) Result {
	start := time.Now()
	ctx, ph := traced(ctx)
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", c.Target)
	r := Result{Latency: time.Since(start)}
	if err != nil {
		host, _, _ := net.SplitHostPort(c.Target)
		r.State, r.Detail = failed(ctx, host, err)
		r.Detail += ph.where(r.Detail)
		return r
	}
	if !c.TLS {
		conn.Close()
		r.State, r.Detail = GO, "connected in "+ms(r.Latency)
		return r
	}
	host, _, _ := net.SplitHostPort(c.Target)
	tc := tls.Client(conn, &tls.Config{ServerName: host, InsecureSkipVerify: true})
	err = tc.HandshakeContext(ctx)
	r.Latency = time.Since(start)
	tc.Close()
	if err != nil {
		r.State, r.Detail = FAULT, "TLS: "+netError(ctx, err)
		return r
	}
	r.State, r.Detail = GO, "TLS in "+ms(r.Latency)
	return r
}

func probeHTTP(ctx context.Context, client *http.Client, c config.Check) Result {
	key := c.Target + " " + c.Timeout.String()
	f := sharedFrom(ctx).do(ctx, key, func() fetched { return fetch(ctx, client, c.Target) })
	r := Result{Latency: f.latency}
	if f.state != "" {
		r.State, r.Detail = f.state, f.detail
		return r
	}
	if f.status != c.Status {
		r.State = FAULT
		r.Detail = fmt.Sprintf("status %d in %s, expected %d", f.status, ms(r.Latency), c.Status)
		return r
	}
	if c.Field != "" {
		// A field read from a reply that was cut off, or from part of one, would be judged
		// on the wrong text: say what went wrong instead of "reply is not JSON".
		switch {
		case f.readErr != nil:
			r.State, r.Detail = FAULT, "reply cut off: "+f.readErr.Error()
			return r
		case f.over:
			r.State, r.Detail = UNKNOWN, fmt.Sprintf("reply is over %d KB", maxBody>>10)
			return r
		}
		return judgeField(c, f.body, r.Latency)
	}
	r.State = GO
	r.Detail = fmt.Sprintf("%d in %s", f.status, ms(r.Latency))
	return r
}

// fetched is one GET's answer, before any check judges it. state is set only when the
// request itself failed.
// readErr is why the first maxBody bytes of the reply could not be read, and over says the
// reply is longer than maxBody (body then holds only its start).
type fetched struct {
	status  int
	body    []byte
	readErr error
	over    bool
	latency time.Duration
	state   State
	detail  string
}

// maxBody is how much of a reply a check reads for its field; maxDrain is how much more
// it reads and discards before hanging up.
const (
	maxBody  = 64 << 10
	maxDrain = 8 << 20
)

func fetch(ctx context.Context, client *http.Client, target string) fetched {
	ctx, ph := traced(ctx)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return fetched{state: FAULT, detail: err.Error()}
	}
	req.Header.Set("User-Agent", "cockpit")
	start := time.Now()
	resp, err := client.Do(req)
	f := fetched{latency: time.Since(start)}
	if err != nil {
		f.state, f.detail = failed(ctx, req.URL.Hostname(), err)
		f.detail += ph.where(f.detail)
		return f
	}
	f.body, f.readErr = io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if len(f.body) > maxBody {
		f.body, f.over = f.body[:maxBody], true
	}
	// Read the rest and throw it away, so the server sees its reply taken to the end.
	// Hanging up mid-reply logs an error on its side (Caddy: "aborting with incomplete
	// response") every time the check runs. The check's timeout still bounds this.
	io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrain))
	resp.Body.Close()
	f.status = resp.StatusCode
	return f
}

// shared lets the checks of one cycle that GET the same URL share one request. Several
// rows that read fields of one health endpoint would otherwise land on it at once, which
// can be more than a small server's listen queue holds.
// A cycle's context carries one; without it every check makes its own request.
type shared struct {
	mu   sync.Mutex
	gets map[string]*sharedGet
}

type sharedGet struct {
	done chan struct{}
	f    fetched
}

type sharedKey struct{}

func withShared(ctx context.Context) context.Context {
	return context.WithValue(ctx, sharedKey{}, &shared{gets: map[string]*sharedGet{}})
}

// unshared drops the cycle's answers, for a retry that must ask again.
func unshared(ctx context.Context) context.Context {
	return context.WithValue(ctx, sharedKey{}, (*shared)(nil))
}

func sharedFrom(ctx context.Context) *shared {
	s, _ := ctx.Value(sharedKey{}).(*shared)
	return s
}

// do returns key's answer from earlier in the cycle, waits for one in flight, or runs get.
func (s *shared) do(ctx context.Context, key string, get func() fetched) fetched {
	if s == nil {
		return get()
	}
	s.mu.Lock()
	g, ok := s.gets[key]
	if !ok {
		g = &sharedGet{done: make(chan struct{})}
		s.gets[key] = g
	}
	s.mu.Unlock()
	if !ok {
		g.f = get()
		close(g.done)
		return g.f
	}
	select {
	case <-g.done:
		return g.f
	case <-ctx.Done():
		return fetched{state: FAULT, detail: "timed out"}
	}
}

// judgeField reads one field of a JSON reply ("a.b" for a nested one) and judges it like
// a fact. A reply without it is UNKNOWN: the page answered, but not with what was asked.
func judgeField(c config.Check, body []byte, latency time.Duration) Result {
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return Result{State: UNKNOWN, Detail: "reply is not JSON", Latency: latency}
	}
	for _, k := range strings.Split(c.Field, ".") {
		m, ok := v.(map[string]any)
		if ok && c.NullOK {
			if val, present := m[k]; present && val == nil {
				return Result{State: GO, Value: "none", Detail: "", Latency: latency}
			}
		}
		if !ok || m[k] == nil {
			return Result{State: UNKNOWN, Detail: "no " + c.Field + " in the reply", Latency: latency}
		}
		v = m[k]
	}
	r := judgeValue(c, v, time.Now())
	r.Latency = latency
	return r
}

// probeExec runs a local command and reads its exit status the way monitoring
// plugins do: 0 GO, 1 HOLD, 2 FAULT, anything else UNKNOWN. The first line of stdout
// is the value. A command that times out or won't start is UNKNOWN: the cockpit failed
// to ask, which says nothing about the thing being asked about.
func probeExec(ctx context.Context, c config.Check) Result {
	cmd := exec.CommandContext(ctx, c.Argv[0], c.Argv[1:]...)
	cmd.WaitDelay = time.Second // don't wait on grandchildren holding stdout open
	var out bytes.Buffer
	cmd.Stdout = &limitWriter{w: &out, n: 4096}
	start := time.Now()
	err := cmd.Run()
	r := Result{Latency: time.Since(start)}
	line, _, _ := strings.Cut(out.String(), "\n")
	r.Value = strings.TrimSpace(line)

	if ctx.Err() != nil {
		r.State, r.Detail = UNKNOWN, "timed out after "+ms(r.Latency)
		return r
	}
	code := 0
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			r.State, r.Detail = UNKNOWN, "could not run: "+err.Error()
			return r
		}
		code = exit.ExitCode()
	}
	switch code {
	case 0:
		r.State = GO
	case 1:
		r.State = HOLD
	case 2:
		r.State = FAULT
	default:
		r.State = UNKNOWN
	}
	if code != 0 {
		r.Detail = fmt.Sprintf("exit %d", code)
		if r.Value != "" {
			r.Detail += ": " + r.Value
		}
	}
	return r
}

// phases records how far a pull got, so a timeout can say where it stopped. "timed out"
// alone can't tell a slow resolver on another host from a server that didn't answer, and a
// row that blinks now and then needs to say which.
type phases struct {
	mu                    sync.Mutex
	dnsStart, dnsDone     time.Time
	addr                  string // the address of the newest connect attempt
	connecting, connected bool
	tlsStart, tlsDone     time.Time
	wrote                 bool
}

// traced hooks ph into ctx. The net package reports lookups and connects through the
// same trace as net/http, so this serves tcp checks too.
func traced(ctx context.Context) (context.Context, *phases) {
	ph := &phases{}
	set := func(f func()) { ph.mu.Lock(); f(); ph.mu.Unlock() }
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		DNSStart: func(httptrace.DNSStartInfo) { set(func() { ph.dnsStart = time.Now() }) },
		DNSDone:  func(httptrace.DNSDoneInfo) { set(func() { ph.dnsDone = time.Now() }) },
		ConnectStart: func(_, addr string) {
			set(func() { ph.addr, ph.connecting = addr, true })
		},
		ConnectDone: func(_, addr string, err error) {
			if err == nil {
				set(func() { ph.addr, ph.connected = addr, true })
			}
		},
		TLSHandshakeStart: func() { set(func() { ph.tlsStart = time.Now() }) },
		TLSHandshakeDone:  func(tls.ConnectionState, error) { set(func() { ph.tlsDone = time.Now() }) },
		WroteRequest:      func(httptrace.WroteRequestInfo) { set(func() { ph.wrote = true }) },
	}), ph
}

// where says which step a timed-out pull was in, as a suffix for its detail: " in lookup",
// " connecting to 203.0.113.7:25565 (lookup 18ms)". Any other failure gets nothing;
// its error already names the step.
func (ph *phases) where(detail string) string {
	if detail != "timed out" {
		return ""
	}
	ph.mu.Lock()
	defer ph.mu.Unlock()
	if !ph.dnsStart.IsZero() && ph.dnsDone.IsZero() {
		return " in lookup"
	}
	var step string
	switch {
	case ph.wrote:
		step = " waiting for " + ph.addr + " to answer"
	case !ph.tlsStart.IsZero() && ph.tlsDone.IsZero():
		step = " in TLS with " + ph.addr
	case ph.connecting && !ph.connected:
		step = " connecting to " + ph.addr
	case ph.connected:
		step = " after connecting to " + ph.addr
	}
	if !ph.dnsDone.IsZero() {
		step += " (lookup " + ms(ph.dnsDone.Sub(ph.dnsStart)) + ")"
	}
	return step
}

// failed turns a dial or request error into a result. A tailnet name that won't resolve
// is UNKNOWN: the cockpit failed to ask, which says nothing about the thing being asked
// about. Losing MagicDNS for a night would otherwise read FAULT on every tailnet row
// while the services were up. A public name that won't resolve stays FAULT, because
// that record going missing is the outage.
func failed(ctx context.Context, host string, err error) (State, string) {
	var dns *net.DNSError
	if errors.As(err, &dns) && strings.HasSuffix(strings.TrimSuffix(host, "."), ".ts.net") {
		return UNKNOWN, "could not resolve: " + netError(ctx, err)
	}
	return FAULT, netError(ctx, err)
}

// netError shortens a dial or request error to what a row can show.
func netError(ctx context.Context, err error) string {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "timed out"
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Err != nil {
		err = op.Err
	}
	msg := err.Error()
	// syscall errors read "connect: connection refused"; keep the last clause.
	if i := strings.LastIndex(msg, ": "); i >= 0 {
		msg = msg[i+2:]
	}
	return msg
}

func ms(d time.Duration) string {
	return fmt.Sprintf("%dms", d.Milliseconds())
}

// limitWriter keeps the first n bytes and drops the rest without failing the command.
type limitWriter struct {
	w io.Writer
	n int
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.n > 0 {
		k := min(len(p), l.n)
		l.w.Write(p[:k])
		l.n -= k
	}
	return len(p), nil
}
