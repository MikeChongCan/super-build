package config

import "golang.org/x/sys/unix"

// memoryBytes returns the memory of this Mac, or 0.
func memoryBytes() uint64 {
	n, _ := unix.SysctlUint64("hw.memsize")
	return n
}
