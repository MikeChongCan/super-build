package slots

import (
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

func TestDecide(t *testing.T) {
	a, b, c := record{Repository: "a"}, record{Repository: "b"}, record{Repository: "c"}
	old := record{Project: "old"}
	alone := record{Repository: "a", Alone: true}
	ci := record{Repository: "a", CI: true, HeadStart: ciHeadStart}
	test := record{Repository: "a", NoExtra: true}
	release := record{Repository: "a", NoProjectLimit: true}
	both := record{Repository: "a", NoExtra: true, NoProjectLimit: true}
	normal := Limits{Max: 2, MaxPerProject: 1}
	quiet := Limits{Max: 1, ExtraBuilds: 2, MaxPerProject: 1}
	for _, tc := range []struct {
		name             string
		running, waiting []record
		limits           Limits
		room             bool
		want             []decision
	}{
		{"no extra while running", []record{test}, []record{b}, quiet, true, []decision{waitCapacity}},
		{"no extra at front blocks passing", []record{a}, []record{test, b}, quiet, true, []decision{waitCapacity, waitCapacity}},
		{"no extra waits for normal count", []record{a, b}, []record{test}, quiet, true, []decision{waitCapacity}},
		{"no extra behind eligible", []record{a}, []record{b, test}, quiet, true, []decision{startNow, waitCapacity}},
		{"no extra shares normal places", nil, []record{test, b}, normal, true, []decision{startNow, startNow}},
		{"no extra starts beside normal", []record{b}, []record{test}, normal, true, []decision{startNow}},
		{"no extra leaves normal capacity", []record{test}, []record{b}, normal, true, []decision{startNow}},
		{"no extra still capped", []record{a}, []record{test, b}, normal, true, []decision{waitProject, startNow}},
		{"release stays behind its own project without competition", []record{a}, []record{a, release}, normal, false, []decision{startNow, waitTurn}},
		{"release keeps position", []record{a}, []record{release, b}, normal, false, []decision{startNow, waitTurn}},
		{"release counts while running", []record{release}, []record{a, b}, normal, false, []decision{waitProject, startNow}},
		{"release counts on admission", nil, []record{release, a, b}, normal, false, []decision{startNow, waitProject, startNow}},
		{"release can use extra", []record{a}, []record{release, b}, quiet, true, []decision{startNow, waitCapacity}},
		{"release waits its turn", []record{a}, []record{b, release}, normal, true, []decision{startNow, waitTurn}},
		{"both normal", []record{a}, []record{both, b}, normal, true, []decision{startNow, waitTurn}},
		{"both full", []record{a}, []record{both, b}, quiet, true, []decision{waitCapacity, waitCapacity}},
		{"disabled", []record{a}, []record{a, b}, Limits{ExtraBuilds: 1, MaxPerProject: 1}, false, []decision{startNow, startNow}},
		{"defaults", []record{a}, []record{a, b}, Limits{Max: 2}, true, []decision{startNow, waitTurn}},
		{"full", []record{a, b}, []record{c}, normal, true, []decision{waitCapacity}},
		{"busy", []record{a}, []record{b}, quiet, false, []decision{waitCapacity}},
		{"one extra at a time", []record{a}, []record{b, c}, quiet, true, []decision{startNow, waitCapacity}},
		{"second extra", []record{a, b}, []record{c}, quiet, true, []decision{startNow}},
		{"ceiling", []record{a, b, c}, []record{c}, quiet, true, []decision{waitCapacity}},
		{"extra respects cap", []record{a}, []record{ci, b}, quiet, true, []decision{waitProject, startNow}},
		{"exclusive running", []record{alone}, []record{b}, quiet, true, []decision{waitAlone}},
		{"exclusive after increase", []record{alone}, []record{b}, normal, false, []decision{waitAlone}},
		{"exclusive reserves", []record{a}, []record{alone, b}, normal, false, []decision{reserve, waitTurn}},
		{"exclusive front", nil, []record{alone, b}, normal, true, []decision{startNow, waitTurn}},
		{"exclusive cannot take extra", []record{a}, []record{alone, b}, quiet, true, []decision{reserve, waitCapacity}},
		{"exclusive cannot pass or be passed", []record{a}, []record{a, alone, b}, quiet, true, []decision{startNow, waitCapacity, waitCapacity}},
		{"old holder", []record{old}, []record{b}, quiet, true, []decision{waitCapacity}},
		{"old ahead", []record{a}, []record{old, b}, quiet, true, []decision{waitCapacity, waitCapacity}},
		{"old behind", []record{a}, []record{b, old}, quiet, true, []decision{startNow, waitCapacity}},
		{"never promote old", []record{a}, []record{a, old}, normal, false, []decision{startNow, waitTurn}},
		{"old first", []record{a}, []record{old, a}, normal, false, []decision{startNow, waitTurn}},
		{"CI capped", []record{a}, []record{ci, b, c}, normal, false, []decision{waitProject, startNow, waitTurn}},
		{"CI first", nil, []record{ci, a, b}, normal, false, []decision{startNow, waitProject, startNow}},
		{"all capped", []record{a, b}, []record{b, a}, Limits{Max: 3, MaxPerProject: 1}, false, []decision{startNow, waitTurn}},
		{"spare places", []record{a}, []record{a, a, b}, Limits{Max: 3, MaxPerProject: 1}, false, []decision{startNow, waitProject, startNow}},
		{"single repository", []record{a}, []record{a}, normal, false, []decision{startNow}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := decide(tc.running, tc.waiting, tc.limits, tc.room); !slices.Equal(got, tc.want) {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
}

// The previous version knows CI head starts but uses only absolute position
// and free slots. Its own --alone flag is private to that process.
func TestMixedLineProgress(t *testing.T) {
	rng := rand.New(rand.NewPCG(72, 13))
	for range 10000 {
		limits := Limits{Max: 1 + rng.IntN(4), ExtraBuilds: rng.IntN(3), MaxPerProject: rng.IntN(4)}
		line := make([]record, 1+rng.IntN(9))
		exclusive := map[int]bool{}
		for i := range line {
			r := record{pid: i + 1, Project: string(rune('a' + rng.IntN(3))), Since: time.Unix(int64(rng.IntN(7200)), 0), CI: rng.IntN(2) == 1}
			if r.CI {
				r.HeadStart = ciHeadStart
			}
			exclusive[r.pid] = rng.IntN(4) == 0
			if rng.IntN(3) != 0 {
				r.Repository = r.Project
				r.Alone = exclusive[r.pid]
				r.NoExtra = rng.IntN(4) == 0
				r.NoProjectLimit = rng.IntN(4) == 0
			}
			line[i] = r
		}
		inOrder(line)
		room := rng.IntN(2) == 0
		running := make([]record, rng.IntN(limits.Max+limits.ExtraBuilds+1))
		for i := range running {
			running[i] = record{Project: "a"}
			if rng.IntN(4) != 0 {
				running[i].Repository = string(rune('a' + rng.IntN(3)))
				running[i].NoExtra = rng.IntN(4) == 0
				running[i].NoProjectLimit = rng.IntN(4) == 0
			}
		}
		for {
			want := decide(running, line, limits, room)
			starts := 0
			blocked := slices.ContainsFunc(running, func(r record) bool { return r.NoExtra })
			for i, d := range want {
				blocked = blocked || line[i].NoExtra
				if line[i].NoProjectLimit && d == waitProject {
					t.Fatal("exempt ticket deferred")
				}
				if d == startNow && len(running) >= limits.Max && blocked {
					t.Fatal("extra start despite opt-out")
				}
				if d == startNow {
					starts++
				}
			}
			capacity := max(0, limits.Max-len(running))
			if room && len(running) >= limits.Max && len(running) < limits.Max+limits.ExtraBuilds {
				capacity = 1
			}
			if starts > capacity {
				t.Fatalf("%d starts with %d places", starts, capacity)
			}
			progress := false
			for i, r := range line {
				if r.Repository == "" {
					oldStarts := i < limits.Max-len(running)
					if exclusive[r.pid] {
						oldStarts = i == 0 && len(running) == 0
					}
					if want[i] == startNow && i >= limits.Max-len(running) {
						t.Fatal("promoted an old ticket")
					}
					progress = progress || oldStarts
					continue
				}
				// Each waiter reads the other tickets in file order and adds itself last.
				view := slices.Clone(line)
				view[i], view[len(view)-1] = view[len(view)-1], view[i]
				inOrder(view)
				got := decide(running, view, limits, room)
				if !slices.Equal(got, want) || view[i].pid != r.pid {
					t.Fatal("waiters disagree")
				}
				progress = progress || got[i] == startNow
			}
			if !progress && len(running) < limits.Max && (len(running) == 0 || !exclusive[line[0].pid]) {
				t.Fatalf("stalled with %+v running, %+v waiting, limits %+v", running, line, limits)
			}
			if len(running) == 0 {
				break
			}
			running = nil
		}
	}
}
