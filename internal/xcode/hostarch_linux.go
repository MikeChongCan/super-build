package xcode

import "runtime"

// HostArch returns the architecture used by the current binary.
func HostArch() string {
	if runtime.GOARCH == "amd64" {
		return "x86_64"
	}
	return runtime.GOARCH
}
