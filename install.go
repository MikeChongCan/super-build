// Package superbuild holds the installer, which `super-build update` runs. So there is only one
// place that downloads, checks and replaces the binary.
package superbuild

import _ "embed"

// Installer is install.sh.
//
//go:embed install.sh
var Installer string
