// Package version holds build-time version metadata injected via -ldflags.
package version

import "fmt"

// Build metadata variables overridden at link time via -ldflags.
var (
	Version = "dev"
	Commit  = "none"
	Date    = "unknown"
)

// String returns a human-readable version summary.
func String() string {
	return fmt.Sprintf("polario %s (commit: %s, built: %s)", Version, Commit, Date)
}
