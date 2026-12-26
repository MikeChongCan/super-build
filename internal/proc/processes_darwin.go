package proc

import (
	"os"

	"golang.org/x/sys/unix"
)

const zombie = 5 // SZOMB in sys/proc.h

func processes() ([]process, error) {
	all, err := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Getuid())
	if err != nil {
		return nil, err
	}
	var out []process
	for _, p := range all {
		if p.Proc.P_stat != zombie {
			out = append(out, process{
				pid: int(p.Proc.P_pid), parent: int(p.Eproc.Ppid), group: int(p.Eproc.Pgid), start: p.Proc.P_starttime.Nano(),
			})
		}
	}
	return out, nil
}
