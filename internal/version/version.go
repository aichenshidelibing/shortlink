// Package version holds the runtime-mutable version string.
//
// The default is a compile-time constant, but the admin panel can override it
// at runtime via the settings JSON (key: "version"). All external readers
// should use Get() so they observe hot-updates.
package version

import "sync/atomic"

// Default is the build-time default. Overridable at runtime via Set().
const Default = "1.5"

var current atomic.Value // string

func init() {
	current.Store(Default)
}

// Get returns the current runtime version string.
func Get() string {
	if v, ok := current.Load().(string); ok && v != "" {
		return v
	}
	return Default
}

// Set updates the display version. Empty input and the legacy default reset
// to Default so existing deployments display the current release after upgrade.
func Set(v string) {
	if v == "" || v == "BETA2.0-ALPHA" {
		current.Store(Default)
		return
	}
	current.Store(v)
}
