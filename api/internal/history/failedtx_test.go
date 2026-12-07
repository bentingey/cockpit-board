package history

import (
	"path/filepath"
	"testing"
	"time"

	"cockpit/api/internal/engine"
)

// A write that fails must not lose the state change: the next good write records it.
func TestFailedWriteKeepsTheChange(t *testing.T) {
	h, err := Open(filepath.Join(t.TempDir(), "h.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	at := run(t, h, t0, time.Minute, engine.GO)
	if _, err := h.db.Exec(`CREATE TRIGGER broken BEFORE INSERT ON hourly BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	if err := h.Observe(board(at, rowA(engine.FAULT))); err == nil {
		t.Fatal("the broken write succeeded")
	}
	if _, err := h.db.Exec(`DROP TRIGGER broken`); err != nil {
		t.Fatal(err)
	}
	run(t, h, at.Add(30*time.Second), time.Minute, engine.FAULT)
	var n int
	if err := h.db.QueryRow(`SELECT COUNT(*) FROM changes WHERE check_id = 'g/A'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("%d changes for g/A, want 2 (none, then GO to FAULT)", n)
	}
}
