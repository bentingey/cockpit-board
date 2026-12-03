//go:build !overlay

package main

// launchdLabels starts empty in the core: the owner names their launchd label prefixes with
// launchd_labels in push.yaml or --label. With none named, units and failed fail on macOS
// instead of listing nothing, so the row reads UNKNOWN, never GO.
var launchdLabels []launchdLabel
