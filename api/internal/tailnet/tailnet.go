// Package tailnet asks tailscaled who is connecting (LocalAPI WhoIs), and decides
// whether that device may read the board: an allowlist of devices, each tied to a person, failing
// closed on anything unexpected.
package tailnet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Who is the part of a WhoIs answer the cockpit uses.
type Who struct {
	StableID  string   // the device, e.g. nEXAMPLE001CNTRL
	Name      string   // its short MagicDNS name, e.g. laptop
	User      int64    // the node's owner
	ProfileID int64    // the connecting user's profile
	Tags      []string // a tagged node belongs to no person
}

// WhoIs identifies the peer at remoteAddr ("ip:port").
type WhoIs func(ctx context.Context, remoteAddr string) (*Who, error)

// LocalAPI asks the tailscaled listening on socket.
func LocalAPI(socket string) WhoIs {
	client := &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", socket)
			},
		},
	}
	return func(ctx context.Context, remoteAddr string) (*Who, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet,
			"http://local-tailscaled.sock/localapi/v0/whois?addr="+url.QueryEscape(remoteAddr), nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("tailscaled: %w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("%s is not on the tailnet", remoteAddr)
		}
		var answer struct {
			Node struct {
				StableID     string
				Name         string
				ComputedName string
				User         int64
				Tags         []string
			}
			UserProfile struct{ ID int64 }
		}
		if err := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 1<<20)).Decode(&answer); err != nil {
			return nil, fmt.Errorf("tailscaled: %w", err)
		}
		n := answer.Node
		name, err := ShortName(n.ComputedName, n.Name)
		if err != nil {
			return nil, err
		}
		if n.StableID == "" {
			return nil, errors.New("tailscaled gave no device ID")
		}
		return &Who{StableID: n.StableID, Name: name, User: n.User, ProfileID: answer.UserProfile.ID, Tags: n.Tags}, nil
	}
}

// ShortName is a node's name as checks.yaml's from: uses it.
func ShortName(computed, fqdn string) (string, error) {
	name := computed
	if name == "" {
		name, _, _ = strings.Cut(fqdn, ".")
	}
	name = strings.ToLower(name)
	if name == "" {
		return "", errors.New("tailscaled gave no node name")
	}
	return name, nil
}
