//go:build !darwin

package slots

func machineIdle() bool { return false }
