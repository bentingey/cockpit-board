package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"time"

	"cockpit/api/internal/config"
)

// probeMinecraft asks a Minecraft server for its server list entry (the status
// protocol, no login). Online, max and a sample of names come back. A server that
// answers is GO whether or not anyone is on; one that doesn't is FAULT, so 0 players
// and unreachable never look alike.
func probeMinecraft(ctx context.Context, c config.Check) Result {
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
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		conn.SetDeadline(dl)
	}
	host, port, _ := net.SplitHostPort(c.Target)
	p, err := statusPing(conn, host, port)
	r.Latency = time.Since(start)
	if err != nil {
		r.State = FAULT
		if ctx.Err() != nil {
			r.Detail = "timed out waiting for the server list ping"
		} else {
			r.Detail = "no server list reply: " + err.Error()
		}
		return r
	}
	r.State, r.Players, r.Value = GO, p, strconv.Itoa(p.Online)
	r.Detail = fmt.Sprintf("%d/%d players", p.Online, p.Max)
	if len(p.Names) > 0 {
		r.Detail += ": " + joinNames(p.Names)
	}
	return r
}

func joinNames(n []string) string {
	s := ""
	for i, x := range n {
		if i > 0 {
			s += ", "
		}
		s += x
	}
	return s
}

func putVarInt(b []byte, v int) []byte {
	u := uint32(v)
	for u >= 0x80 {
		b = append(b, byte(u)|0x80)
		u >>= 7
	}
	return append(b, byte(u))
}

func readVarInt(r io.ByteReader) (int, error) {
	var n uint32
	for i := 0; i < 5; i++ {
		b, err := r.ReadByte()
		if err != nil {
			return 0, err
		}
		n |= uint32(b&0x7f) << (7 * i)
		if b&0x80 == 0 {
			return int(int32(n)), nil
		}
	}
	return 0, errors.New("varint too long")
}

// statusPing speaks the status handshake on conn and parses the JSON reply.
func statusPing(conn net.Conn, host, port string) (*Players, error) {
	pn, _ := strconv.Atoi(port)
	body := putVarInt(nil, 0)   // packet id: handshake
	body = putVarInt(body, 767) // protocol version; servers answer status for any
	body = putVarInt(body, len(host))
	body = append(body, host...)
	body = binary.BigEndian.AppendUint16(body, uint16(pn))
	body = putVarInt(body, 1) // next state: status
	pkt := append(putVarInt(nil, len(body)), body...)
	pkt = append(pkt, 1, 0) // status request: length 1, id 0
	if _, err := conn.Write(pkt); err != nil {
		return nil, err
	}

	br := bufio.NewReader(io.LimitReader(conn, 1<<20))
	length, err := readVarInt(br)
	if err != nil {
		return nil, err
	}
	if length <= 0 || length > 1<<20 {
		return nil, fmt.Errorf("bad reply length %d", length)
	}
	buf := make([]byte, length)
	if _, err := io.ReadFull(br, buf); err != nil {
		return nil, err
	}
	rd := bufio.NewReader(bytes.NewReader(buf))
	if id, err := readVarInt(rd); err != nil || id != 0 {
		return nil, errors.New("unexpected packet")
	}
	n, err := readVarInt(rd)
	if err != nil || n < 0 || n > len(buf) {
		return nil, errors.New("bad status string")
	}
	js := make([]byte, n)
	if _, err := io.ReadFull(rd, js); err != nil {
		return nil, err
	}
	var st struct {
		Players *struct {
			Online int `json:"online"`
			Max    int `json:"max"`
			Sample []struct {
				Name string `json:"name"`
			} `json:"sample"`
		} `json:"players"`
	}
	if err := json.Unmarshal(js, &st); err != nil {
		return nil, err
	}
	if st.Players == nil {
		return nil, errors.New("reply has no players (hide-online-players?)")
	}
	p := &Players{Online: st.Players.Online, Max: st.Players.Max, Names: []string{}}
	for _, s := range st.Players.Sample {
		if s.Name != "" {
			p.Names = append(p.Names, s.Name)
		}
	}
	return p, nil
}
