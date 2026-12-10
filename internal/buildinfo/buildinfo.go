// Package buildinfo holds values injected at build time.
package buildinfo

var (
	// Version is the release version, injected via -ldflags.
	Version = "dev"
	// Commit is the source revision, injected via -ldflags.
	Commit = "none"
	// BuildDate is the UTC build timestamp, injected via -ldflags.
	BuildDate = "unknown"
)
