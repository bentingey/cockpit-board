package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// When GitHub doesn't answer, an old release list stands for a while, but not for ever:
// past releaseStaleMax the check must fail, not keep reading "up to date".
func TestStaleReleaseCacheExpires(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	old := fetchRelease
	t.Cleanup(func() { fetchRelease = old })
	fetchRelease = func(string) ([]byte, error) { return nil, errors.New("github is down") }
	dir, _ := stateDir()
	path := filepath.Join(dir, "releases.a_b.json")
	os.WriteFile(path, []byte(`[]`), 0o644)
	now := time.Now()
	os.Chtimes(path, now.Add(-24*time.Hour), now.Add(-24*time.Hour))
	if _, err := cachedReleases("a/b", now); err != nil {
		t.Errorf("a day-old list while GitHub is down: %v", err)
	}
	os.Chtimes(path, now.Add(-4*24*time.Hour), now.Add(-4*24*time.Hour))
	if _, err := cachedReleases("a/b", now); err == nil {
		t.Error("a 4-day-old list still read as current")
	}
}
