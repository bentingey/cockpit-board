//go:build !overlay

package main

// offWhenMissing are helper commands whose facts are off, logging nothing, while their file isn't there.
var offWhenMissing = map[string]string{}
