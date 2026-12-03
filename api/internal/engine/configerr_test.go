package engine

import (
	"strings"
	"testing"
	"time"
)

// The panel prints one line of a long error and cuts it short.
func TestConfigPanelCutsALongError(t *testing.T) {
	failed := time.Now()
	b := Board{Config: ConfigStatus{Error: "yaml:\n  " + strings.Repeat("é", 2000), FailedAt: &failed}}
	got := b.withConfig(nil)
	if len(got) != 1 || !strings.HasPrefix(got[0].Body, "yaml: é") || len([]rune(got[0].Body)) != configErrorMax+1 {
		t.Errorf("%+v", got)
	}
}
