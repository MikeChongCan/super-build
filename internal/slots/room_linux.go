package slots

import (
	"os"
	"runtime"
	"strconv"
	"strings"
)

func machineIdle() bool {
	load, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return false
	}
	memory, err := os.ReadFile("/proc/meminfo")
	return err == nil && idleSample(string(load), string(memory), runtime.NumCPU())
}

// idleSample uses the limits of the Mac: a load below 40 % of the cores, and 40 % of the memory free.
func idleSample(load, memory string, cores int) bool {
	first, _, _ := strings.Cut(load, " ")
	one, err := strconv.ParseFloat(first, 64)
	if err != nil {
		return false
	}
	kb := map[string]float64{}
	for line := range strings.Lines(memory) {
		if f := strings.Fields(line); len(f) >= 2 {
			kb[f[0]], _ = strconv.ParseFloat(f[1], 64)
		}
	}
	total, available := kb["MemTotal:"], kb["MemAvailable:"]
	return total > 0 && available >= 0.4*total && one < 0.4*float64(cores)
}
