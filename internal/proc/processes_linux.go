package proc

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func processes() ([]process, error) {
	dirs, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	uid := uint32(os.Getuid())
	var out []process
	for _, d := range dirs {
		pid, err := strconv.Atoi(d.Name())
		if err != nil {
			continue
		}
		dir := filepath.Join("/proc", d.Name())
		info, err := os.Stat(dir)
		if err != nil {
			continue // it ended after ReadDir
		}
		if st, ok := info.Sys().(*syscall.Stat_t); !ok || st.Uid != uid {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, "stat"))
		if err != nil {
			continue
		}
		if p, ok := parseStat(string(data)); ok {
			p.pid = pid
			out = append(out, p)
		}
	}
	return out, nil
}

// parseStat reads one /proc/PID/stat, see proc_pid_stat(5). The program name can contain spaces and
// parentheses, so the fields start after the last one.
func parseStat(text string) (process, bool) {
	f := strings.Fields(text[strings.LastIndex(text, ")")+1:])
	if len(f) < 20 || f[0] == "Z" || f[0] == "X" {
		return process{}, false
	}
	parent, err1 := strconv.Atoi(f[1])
	group, err2 := strconv.Atoi(f[2])
	start, err3 := strconv.ParseInt(f[19], 10, 64)
	return process{parent: parent, group: group, start: start}, err1 == nil && err2 == nil && err3 == nil
}
