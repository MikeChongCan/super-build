package xcode

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"

	"github.com/MikeChongCan/super-build/internal/model"
)

// EnvWithDeveloperDir returns a copy of base (or os.Environ() when base is nil)
// with DEVELOPER_DIR set to developerDir when non-empty.
func EnvWithDeveloperDir(base []string, developerDir string) []string {
	if base == nil {
		base = os.Environ()
	}
	out := make([]string, 0, len(base)+1)
	for _, kv := range base {
		if developerDir != "" && strings.HasPrefix(kv, "DEVELOPER_DIR=") {
			continue
		}
		out = append(out, kv)
	}
	if developerDir != "" {
		out = append(out, "DEVELOPER_DIR="+developerDir)
	}
	return out
}

// ParseSimctlDevices parses `xcrun simctl list devices available -j` JSON output,
// sorting available simulators newest runtime first (by numeric version).
func ParseSimctlDevices(data []byte) ([]model.SimulatorInfo, error) {
	var raw struct {
		Devices map[string][]struct {
			UDID        string `json:"udid"`
			Name        string `json:"name"`
			State       string `json:"state"`
			IsAvailable bool   `json:"isAvailable"`
		} `json:"devices"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse simctl json: %w", err)
	}
	var sims []model.SimulatorInfo
	for runtimeID, list := range raw.Devices {
		rt := strings.TrimPrefix(runtimeID, "com.apple.CoreSimulator.SimRuntime.")
		for _, d := range list {
			if !d.IsAvailable {
				continue
			}
			sims = append(sims, model.SimulatorInfo{
				UDID:    d.UDID,
				Name:    d.Name,
				Runtime: rt,
				State:   d.State,
			})
		}
	}
	sort.Slice(sims, func(i, j int) bool {
		if cmp := compareRuntimeVersion(sims[i].Runtime, sims[j].Runtime); cmp != 0 {
			return cmp > 0
		}
		if sims[i].Name != sims[j].Name {
			return sims[i].Name < sims[j].Name
		}
		return sims[i].UDID < sims[j].UDID
	})
	return sims, nil
}

// ListSimulators queries available simulators via `xcrun simctl list devices available -j`
// using the selected DEVELOPER_DIR.
func ListSimulators(ctx context.Context, developerDir string) ([]model.SimulatorInfo, error) {
	cmd := exec.CommandContext(ctx, "xcrun", "simctl", "list", "devices", "available", "-j")
	cmd.Env = EnvWithDeveloperDir(nil, developerDir)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("xcrun simctl list: %w", err)
	}
	return ParseSimctlDevices(out)
}

// SelectSimulator returns the simulator with the name or UDID `device`. Without a device it returns
// a booted iPhone simulator, else one with the newest iOS.
func SelectSimulator(sims []model.SimulatorInfo, device string) (model.SimulatorInfo, error) {
	best := -1
	for i, s := range sims { // sorted: newest runtime first
		switch {
		case device != "":
			if s.UDID == device || s.Name == device {
				return s, nil
			}
		case !strings.HasPrefix(s.Runtime, "iOS-") || !strings.Contains(s.Name, "iPhone"):
		case s.State == "Booted":
			return s, nil
		case best < 0:
			best = i
		}
	}
	if best >= 0 {
		return sims[best], nil
	}
	if device != "" {
		return model.SimulatorInfo{}, model.Errorf(model.CodeSimulatorNotFound, "no simulator has the name or UDID %q", device)
	}
	return model.SimulatorInfo{}, model.Errorf(model.CodeSimulatorNotFound, "no iPhone simulator is installed").
		Steps("xcodebuild -downloadPlatform iOS", "super-build targets list")
}

// compareRuntimeVersion compares runtime strings like "iOS-18-2" and "iOS-26-0"
// by platform prefix then numeric version components.
func compareRuntimeVersion(a, b string) int {
	pa, va := splitRuntime(a)
	pb, vb := splitRuntime(b)
	if pa != pb {
		if pa < pb {
			return -1
		}
		return 1
	}
	maxLen := len(va)
	if len(vb) > maxLen {
		maxLen = len(vb)
	}
	for i := 0; i < maxLen; i++ {
		var ai, bi int
		if i < len(va) {
			ai = va[i]
		}
		if i < len(vb) {
			bi = vb[i]
		}
		if ai != bi {
			if ai < bi {
				return -1
			}
			return 1
		}
	}
	return strings.Compare(a, b)
}

func splitRuntime(rt string) (string, []int) {
	parts := strings.Split(rt, "-")
	if len(parts) == 0 {
		return rt, nil
	}
	nums := make([]int, 0, len(parts)-1)
	for _, p := range parts[1:] {
		n, err := strconv.Atoi(p)
		if err != nil {
			return parts[0], nums
		}
		nums = append(nums, n)
	}
	return parts[0], nums
}
