package slots

import (
	"encoding/binary"

	"golang.org/x/sys/unix"
)

func machineIdle() bool {
	load, err := unix.SysctlRaw("vm.loadavg")
	if err != nil {
		return false
	}
	cores, err := unix.SysctlUint32("hw.logicalcpu")
	if err != nil {
		return false
	}
	pressure, err := unix.SysctlUint32("kern.memorystatus_vm_pressure_level")
	if err != nil {
		return false
	}
	level, err := unix.SysctlUint32("kern.memorystatus_level")
	return err == nil && idleSample(load, cores, pressure, level)
}

func idleSample(load []byte, cores, pressure, level uint32) bool {
	// Darwin's 64-bit struct loadavg has three uint32 values, padding,
	// and a signed long scale. The scale varies across kernels.
	if len(load) != 24 || cores == 0 || pressure != 1 || level < 40 || level > 100 {
		return false
	}
	scale := int64(binary.NativeEndian.Uint64(load[16:]))
	one := binary.NativeEndian.Uint32(load)
	return scale > 0 && 5*float64(one) < 2*float64(cores)*float64(scale)
}
