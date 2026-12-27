package proc

import "golang.org/x/sys/unix"

// process is one running process of this user. Zombies do not count.
type process struct {
	pid, parent, group int
	start              int64
}

// strays are the processes of a build outside its process group. `swift test` starts the test process
// in a group of its own, so a signal to the group of swift never reaches it, and it would go on after a
// stopped run and use the processor.
//
// A process that lost its parent belongs to launchd, and then nobody can say who started it. So the
// first look has to come before the first signal.
type strays struct {
	group int
	root  int           // direct child when the group belongs to the caller
	known map[int]int64 // start time by pid, because the system uses a pid again
}

// look finds new strays, forgets those that ended, and returns the new ones.
func (s *strays) look(reaped bool) []int {
	all, _ := processes() // A failed snapshot leaves known descendants intact.
	return s.track(all, reaped)
}

func (s *strays) track(all []process, reaped bool) (added []int) {
	// Use the root for this last snapshot only. The system can reuse its PID
	// while we wait for descendants we already identified.
	root := s.root
	if reaped {
		s.root = 0
	}
	if all == nil {
		return nil
	}
	alive := map[int]int64{}
	family := map[int]bool{}
	for _, p := range all {
		if start, ok := s.known[p.pid]; ok && start == p.start {
			alive[p.pid] = start
			family[p.pid] = true
		} else if (s.group != 0 && p.group == s.group) || (root != 0 && p.pid == root) {
			family[p.pid] = true
		}
	}
	for grew := true; grew; {
		grew = false
		for _, p := range all {
			if !family[p.pid] && family[p.parent] {
				family[p.pid], grew = true, true
				alive[p.pid] = p.start
				added = append(added, p.pid)
			}
		}
	}
	s.known = alive
	return added
}

func (s *strays) kill() error {
	for pid := range s.known {
		_ = unix.Kill(pid, unix.SIGKILL)
	}
	if s.group != 0 {
		return unix.Kill(-s.group, unix.SIGKILL)
	}
	return nil
}
