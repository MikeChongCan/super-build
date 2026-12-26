package proc

import (
	"os"

	"golang.org/x/sys/unix"
)

// strays are the processes of a build outside its process group. `swift test` starts the test process
// in a group of its own, so a signal to the group of swift never reaches it, and it would go on after a
// stopped run and use the processor.
//
// A process that lost its parent belongs to launchd, and then nobody can say who started it. So the
// first look has to come before the first signal.
type strays struct {
	group int
	known map[int]unix.Timeval // by pid, with the start time, because the system uses a pid again
}

const zombie = 5 // SZOMB in sys/proc.h

// look finds new strays, forgets those that ended, and returns the new ones.
func (s *strays) look() (added []int) {
	all, err := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Getuid())
	if err != nil {
		return nil // the process group still gets its signals
	}
	alive := map[int]unix.Timeval{}
	family := map[int]bool{}
	for _, p := range all {
		pid := int(p.Proc.P_pid)
		if p.Proc.P_stat == zombie {
			continue
		}
		if start, ok := s.known[pid]; ok && start == p.Proc.P_starttime {
			alive[pid] = start
			family[pid] = true
		} else if int(p.Eproc.Pgid) == s.group {
			family[pid] = true
		}
	}
	for grew := true; grew; {
		grew = false
		for _, p := range all {
			pid := int(p.Proc.P_pid)
			if p.Proc.P_stat != zombie && !family[pid] && family[int(p.Eproc.Ppid)] {
				family[pid], grew = true, true
				alive[pid] = p.Proc.P_starttime
				added = append(added, pid)
			}
		}
	}
	s.known = alive
	return added
}

func (s *strays) kill() {
	for pid := range s.known {
		_ = unix.Kill(pid, unix.SIGKILL)
	}
}
