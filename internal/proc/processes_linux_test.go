package proc

import (
	"os"
	"slices"
	"testing"
)

func TestParseStat(t *testing.T) {
	const rest = " 5 6 7 0 -1 4194560 1 0 0 0 0 0 0 0 20 0 1 0 987 1 1"
	if p, ok := parseStat("9 (a) b (c) S" + rest); !ok || p.parent != 5 || p.group != 6 || p.start != 987 {
		t.Errorf("%+v, %v", p, ok)
	}
	for _, bad := range []string{"", "9 (a) S 1", "9 (a) Z" + rest} {
		if p, ok := parseStat(bad); ok {
			t.Errorf("%q gives %+v", bad, p)
		}
	}
}

func TestProcessesHasThisOne(t *testing.T) {
	all, err := processes()
	if err != nil || !slices.ContainsFunc(all, func(p process) bool { return p.pid == os.Getpid() && p.parent == os.Getppid() && p.start > 0 }) {
		t.Errorf("%+v, %v", all, err)
	}
}
