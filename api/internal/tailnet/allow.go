package tailnet

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Allow is the allowlist file (-allow, such as allow.conf), one setting per line:
//
//	person=alex 1234567890123456       a person and their Tailscale user ID
//	allow=nAAAAAAAAA11CNTRL alex laptop a device's stable ID, its person, a name
//	deny=nBBBBBBBBB11CNTRL server       refused whatever else says
type Allow struct {
	people  map[string]int64
	allowed map[string]device
	denied  map[string]string
}

type device struct{ person, name string }

// ParseAllow reads allow.conf. It must allow at least one device.
func ParseAllow(text string) (*Allow, error) {
	a := &Allow{people: map[string]int64{}, allowed: map[string]device{}, denied: map[string]string{}}
	for i, line := range strings.Split(text, "\n") {
		line, _, _ = strings.Cut(line, "#")
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			if strings.TrimSpace(line) != "" {
				return nil, fmt.Errorf("allow.conf line %d: want key=value", i+1)
			}
			continue
		}
		words := strings.Fields(value)
		switch key = strings.TrimSpace(key); {
		case key == "person" && len(words) == 2:
			id, err := strconv.ParseInt(words[1], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("allow.conf line %d: user ID %q is not a number", i+1, words[1])
			}
			a.people[words[0]] = id
		case key == "allow" && len(words) >= 2:
			name := strings.Join(words[2:], " ")
			if name == "" {
				name = words[0]
			}
			a.allowed[words[0]] = device{person: words[1], name: name}
		case key == "deny" && len(words) >= 1:
			a.denied[words[0]] = strings.Join(words[1:], " ")
		default:
			return nil, fmt.Errorf("allow.conf line %d: can't read %q", i+1, strings.TrimSpace(line))
		}
	}
	for id, d := range a.allowed {
		if _, ok := a.people[d.person]; !ok {
			return nil, fmt.Errorf("allow.conf: allow=%s names %q, who has no person= line", id, d.person)
		}
	}
	if len(a.allowed) == 0 {
		return nil, fmt.Errorf("allow.conf allows no device")
	}
	return a, nil
}

// Check says whether who may read the board, and if not, why, in words that end with
// the line to add. It fails closed: a tagged node, or one whose user isn't the
// device's person, is refused even when its ID is listed.
func (a *Allow) Check(who *Who) (ok bool, why string) {
	if _, denied := a.denied[who.StableID]; denied {
		return false, fmt.Sprintf("%s (%s) is denied in allow.conf.", who.Name, who.StableID)
	}
	d, listed := a.allowed[who.StableID]
	if !listed {
		person := "PERSON"
		for p, id := range a.people {
			if id == who.User {
				person = p
			}
		}
		return false, fmt.Sprintf("%s (%s, Tailscale user %d) is not on the cockpit's allowlist.\n\n"+
			"To let it in, add this line to the cockpit's allowlist file (-allow) on %s:\n\n  allow=%s %s %s\n",
			who.Name, who.StableID, who.User, Host, who.StableID, person, who.Name)
	}
	want := a.people[d.person]
	if len(who.Tags) > 0 || who.User != want || who.ProfileID != want {
		return false, fmt.Sprintf("%s (%s) is listed for %s, but it belongs to Tailscale user %d "+
			"(or is tagged), not %s's %d.", who.Name, who.StableID, d.person, who.User, d.person, want)
	}
	return true, ""
}

// Gate lets allowed devices through to next and refuses everyone else with a page
// that names the device. allow.conf is re-read when it changes; if it's missing or
// broken, everyone is refused.
type Gate struct {
	path  string
	whois WhoIs

	mu      sync.Mutex
	allow   *Allow
	err     error
	modTime time.Time
	checked time.Time
}

func NewGate(path string, whois WhoIs) *Gate {
	return &Gate{path: path, whois: whois}
}

func (g *Gate) current() (*Allow, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if time.Since(g.checked) < 2*time.Second && (g.allow != nil || g.err != nil) {
		return g.allow, g.err
	}
	g.checked = time.Now()
	fi, err := os.Stat(g.path)
	if err != nil {
		g.allow, g.err = nil, err
		return nil, err
	}
	if fi.ModTime().Equal(g.modTime) && (g.allow != nil || g.err != nil) {
		return g.allow, g.err
	}
	g.modTime = fi.ModTime()
	text, err := os.ReadFile(g.path)
	if err == nil {
		g.allow, err = ParseAllow(string(text))
	}
	if err != nil {
		g.allow = nil
		log.Printf("gate: %v (refusing everyone)", err)
	}
	g.err = err
	return g.allow, g.err
}

func (g *Gate) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		allow, err := g.current()
		if err != nil {
			refuse(w, "The cockpit's allowlist can't be read, so nobody gets in: "+err.Error())
			return
		}
		who, err := g.whois(r.Context(), r.RemoteAddr)
		if err != nil {
			refuse(w, "Couldn't tell who you are: "+err.Error())
			return
		}
		if ok, why := allow.Check(who); !ok {
			log.Printf("gate: refused %s (%s)", who.Name, who.StableID)
			refuse(w, why)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func refuse(w http.ResponseWriter, why string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusForbidden)
	fmt.Fprintln(w, why)
}
