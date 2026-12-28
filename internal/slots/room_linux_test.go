package slots

import "testing"

func TestIdleSample(t *testing.T) {
	const free = "MemTotal: 100 kB\nMemFree: 1 kB\nMemAvailable: 40 kB\n"
	for _, tc := range []struct {
		name, load, memory string
		want               bool
	}{
		{"idle", "3.9 9 9 1/2 3\n", free, true},
		{"load", "4.0 0 0 1/2 3\n", free, false},
		{"memory", "0.1 0 0 1/2 3\n", "MemTotal: 100 kB\nMemAvailable: 39 kB\n", false},
		{"no memory value", "0.1 0 0 1/2 3\n", "MemTotal: 100 kB\n", false},
		{"no load", "", free, false},
	} {
		if got := idleSample(tc.load, tc.memory, 10); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}
