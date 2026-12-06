// Package version holds build-time version information.
package version

// Version is overridden at build time:
//
//	go build -ldflags "-X chimeralink/internal/version.Version=1.1.1"
var Version = "1.1.1-dev"

// Commit is optionally set at build time (short git hash).
var Commit = ""

// AppName is the user-visible product name.
const AppName = "ChimeraLink"

// BundleID is the macOS bundle identifier of the Swift shell.
const BundleID = "engineering.chimera.link"
