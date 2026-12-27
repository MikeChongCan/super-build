package slots

import "slices"

type Limits struct {
	Max, ExtraBuilds, MaxPerProject int
}

type decision string

const (
	startNow     decision = ""
	waitCapacity decision = "no free slot"
	waitTurn     decision = "behind another build"
	waitProject  decision = "project limit"
	waitAlone    decision = "exclusive build"
	reserve      decision = "waiting for other builds to finish"
)

// decide gives one decision per ticket. Running includes all occupied slots,
// including any reservations held by other processes.
func decide(running, waiting []record, limits Limits, room bool) []decision {
	out := make([]decision, len(waiting))
	if limits.Max == 0 || len(waiting) == 0 {
		return out
	}
	free := limits.Max - len(running)
	extra := free <= 0 && room && limits.ExtraBuilds > -free
	counts := map[string]int{}
	for _, r := range running {
		if r.Alone {
			for i := range out {
				out[i] = waitAlone
			}
			return out
		}
		if r.Repository == "" || r.NoExtra {
			extra = false
		}
		counts[r.repository()]++
	}
	for i := range out {
		out[i] = waitTurn
		if free <= 0 {
			out[i] = waitCapacity
		}
	}
	if waiting[0].Alone {
		out[0] = reserve
		if len(running) == 0 {
			out[0] = startNow
		}
		return out
	}
	// The first extra start resets every waiter's observation window.
	if extra {
		free = 1
		// An extra start behind a normal-only ticket would delay that ticket.
		// Older versions cannot report whether they need to run alone.
		if i := slices.IndexFunc(waiting, func(r record) bool { return r.NoExtra || r.Repository == "" }); i >= 0 {
			waiting = waiting[:i]
		}
	}
	if free <= 0 {
		return out
	}
	places := free
	// Old tickets keep their original positions. They cannot see a promotion
	// and might wait for the very build that yielded to them.
	for i := 0; i < len(waiting) && free > 0; {
		if waiting[i].Alone {
			break
		}
		if waiting[i].Repository == "" {
			out[i] = startNow
			counts[waiting[i].repository()]++
			free--
			i++
			continue
		}
		// An exemption must not move a release ahead of its own project
		// when no other repository can compete for these places.
		end := i
		competing := false
		for end < len(waiting) && !waiting[end].Alone && waiting[end].Repository != "" {
			if waiting[end].Repository != waiting[i].Repository {
				competing = true
			}
			end++
		}
		var deferred []int
		for ; i < end && free > 0; i++ {
			r := waiting[i]
			if competing && !r.NoProjectLimit && limits.MaxPerProject > 0 && counts[r.Repository] >= limits.MaxPerProject {
				if i < places {
					out[i] = waitProject
				}
				deferred = append(deferred, i)
				continue
			}
			out[i] = startNow
			counts[r.Repository]++
			free--
		}
		// Fill spare places in original order when everyone is at the cap.
		for _, j := range deferred {
			if free == 0 {
				break
			}
			out[j] = startNow
			free--
		}
	}
	return out
}

func (r record) repository() string {
	if r.Repository != "" {
		return r.Repository
	}
	if r.legacyRepository != "" {
		return r.legacyRepository
	}
	return r.Project
}
