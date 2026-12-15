package version

import (
	"runtime/debug"
	"testing"
)

func TestResolve(t *testing.T) {
	mod := func(v string) *debug.BuildInfo { return &debug.BuildInfo{Main: debug.Module{Version: v}} }
	for _, tc := range []struct {
		linked string
		info   *debug.BuildInfo
		want   string
	}{
		{"v1.2.3", mod("v0.0.1"), "1.2.3"},
		{"0.2.0-rc.1", nil, "0.2.0-rc.1"},
		{"", mod("v0.0.1"), "0.0.1"},
		{"", mod("(devel)"), "dev"},
		{"", mod(""), "dev"},
		{"", nil, "dev"},
	} {
		if got := resolve(tc.linked, tc.info); got != tc.want {
			t.Errorf("resolve(%q, %+v) = %q, want %q", tc.linked, tc.info, got, tc.want)
		}
	}
}
