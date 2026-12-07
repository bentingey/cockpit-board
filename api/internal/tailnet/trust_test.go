package tailnet

import (
	"net/netip"
	"testing"
)

func TestParseSelf(t *testing.T) {
	s, err := ParseSelf("100.64.0.6, ::ffff:100.64.0.7,,", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"100.64.0.6", "100.64.0.7", "127.0.0.1"} {
		if !s.Has(netip.MustParseAddr(a)) {
			t.Errorf("%s is not this machine", a)
		}
	}
	if s.Has(netip.MustParseAddr("100.64.0.1")) {
		t.Error("another device counts as this machine")
	}
	if _, err := ParseSelf("caddy", false); err == nil {
		t.Error("a name is not an address")
	}
	if s, err := ParseSelf("", false); err != nil || s.Has(netip.MustParseAddr("100.64.0.6")) {
		t.Errorf("an empty list: %v", err)
	}
}
