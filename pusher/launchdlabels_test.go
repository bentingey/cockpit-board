package main

// The tests' launchd jobs are com.example.* and com.vendor.* (listed as vendor-<name>), on top of the build's own.
func init() {
	launchdLabels = append(launchdLabels, launchdLabel{"com.example.", ""}, launchdLabel{"com.vendor.", "vendor-"})
}
