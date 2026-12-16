package xcode

import "golang.org/x/sys/unix"

// HostArch returns the architecture of the Mac, also when this binary runs under Rosetta.
func HostArch() string {
	if arm, err := unix.SysctlUint32("hw.optional.arm64"); err == nil && arm == 1 {
		return "arm64"
	}
	return "x86_64"
}
