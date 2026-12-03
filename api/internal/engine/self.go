package engine

import (
	"os"
	"strings"
)

// Self names the machine the cockpit runs on, as its checks and pushes name it: the short host name unless main
// sets it from -machine. The board's own rows (the config error, the dead-man's switch) are on it.
var Self = shortHostname()

func shortHostname() string {
	h, err := os.Hostname()
	if err != nil || h == "" {
		return "localhost"
	}
	name, _, _ := strings.Cut(h, ".")
	return name
}
