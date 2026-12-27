package slots

import (
	"encoding/binary"
	"testing"
)

func TestIdleSample(t *testing.T) {
	for _, tc := range []struct {
		load, cores, pressure, level uint32
		want                         bool
	}{
		{3999, 10, 1, 40, true},
		{4000, 10, 1, 40, false},
		{1200, 3, 1, 40, false},
		{3999, 10, 2, 40, false},
		{3999, 10, 1, 39, false},
		{0, 0, 1, 60, false},
	} {
		var raw [24]byte
		binary.NativeEndian.PutUint32(raw[:], tc.load)
		binary.NativeEndian.PutUint64(raw[16:], 1000)
		if idleSample(raw[:], tc.cores, tc.pressure, tc.level) != tc.want {
			t.Errorf("sample %+v", tc)
		}
	}
	if idleSample(nil, 10, 1, 60) || idleSample(make([]byte, 24), 10, 1, 60) {
		t.Fatal("invalid load accepted")
	}
}
