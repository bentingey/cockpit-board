package main

import "testing"

// The sample push job loads, and every helper it calls is in the default build.
func TestExamplePushConfig(t *testing.T) {
	c, err := loadConfig("hosts/example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if c.URL == "" || len(c.Facts) == 0 {
		t.Errorf("example push config: %+v", c)
	}
}
