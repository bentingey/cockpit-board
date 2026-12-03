package engine

import (
	"bufio"
	"net"
	"strings"
	"testing"
)

// fakeMC answers one status ping with reply as the JSON, or hangs up on a bad one.
func fakeMC(t *testing.T, reply string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				br := bufio.NewReader(c)
				n, _ := readVarInt(br) // handshake length
				for i := 0; i < n; i++ {
					br.ReadByte()
				}
				br.ReadByte() // status request length
				br.ReadByte() // id
				if reply == "" {
					return
				}
				body := putVarInt(nil, 0)
				body = putVarInt(body, len(reply))
				body = append(body, reply...)
				c.Write(append(putVarInt(nil, len(body)), body...))
			}()
		}
	}()
	return ln.Addr().String()
}

func TestMinecraft(t *testing.T) {
	addr := fakeMC(t, `{"version":{"name":"1.21"},"players":{"max":10,"online":2,"sample":[{"name":"Alex","id":"x"},{"name":"Steve","id":"y"}]}}`)
	r := pull(t, `[{name: A, group: g, minecraft: "`+addr+`"}]`)
	if r.State != GO || r.Value != "2" || r.Players == nil || r.Players.Max != 10 ||
		strings.Join(r.Players.Names, ",") != "Alex,Steve" {
		t.Errorf("two players: %+v %+v", r, r.Players)
	}

	addr = fakeMC(t, `{"players":{"max":10,"online":0}}`)
	r = pull(t, `[{name: A, group: g, minecraft: "`+addr+`"}]`)
	if r.State != GO || r.Value != "0" || r.Players.Online != 0 || len(r.Players.Names) != 0 {
		t.Errorf("empty server must be GO with 0 players: %+v", r)
	}

	// An answering port that isn't a Minecraft server, and a closed port, are FAULT:
	// never GO and never "0 players".
	r = pull(t, `[{name: A, group: g, minecraft: "`+fakeMC(t, "")+`"}]`)
	if r.State != FAULT || r.Players != nil {
		t.Errorf("hang up: %+v", r)
	}
	r = pull(t, `[{name: A, group: g, minecraft: "`+fakeMC(t, `{"version":{}}`)+`"}]`)
	if r.State != FAULT || r.Players != nil {
		t.Errorf("hidden players: %+v", r)
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	closed := ln.Addr().String()
	ln.Close()
	r = pull(t, `[{name: A, group: g, minecraft: "`+closed+`"}]`)
	if r.State != FAULT || r.Players != nil {
		t.Errorf("closed: %+v", r)
	}
}
