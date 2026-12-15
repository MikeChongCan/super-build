// Package version holds the one version string that the CLI and the MCP server share.
package version

import (
	"runtime/debug"
	"strings"
)

// version is set at build time with
// -ldflags "-X github.com/MikeChongCan/super-build/internal/version.version=0.1.0".
var version string

// String returns the linked version, else the module version that `go install` records, else "dev".
// It has no leading "v", so a release and `go install` of the same tag print the same text.
func String() string {
	info, _ := debug.ReadBuildInfo()
	return resolve(version, info)
}

func resolve(linked string, info *debug.BuildInfo) string {
	if linked != "" {
		return strings.TrimPrefix(linked, "v")
	}
	if info != nil && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return strings.TrimPrefix(info.Main.Version, "v")
	}
	return "dev"
}
