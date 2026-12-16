package device

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

func parentPID(pid int) (int, error) {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	return parseParentPID(string(stat))
}

func parseParentPID(stat string) (int, error) {
	// The process name may contain spaces and parentheses.
	end := strings.LastIndexByte(stat, ')')
	if end < 0 {
		return 0, fmt.Errorf("unexpected process stat")
	}
	fields := strings.Fields(stat[end+1:])
	if len(fields) < 2 {
		return 0, fmt.Errorf("unexpected process stat")
	}
	return strconv.Atoi(fields[1])
}
