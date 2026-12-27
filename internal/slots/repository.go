package slots

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/MikeChongCan/super-build/internal/paths"
)

// Git resolves gitdir relative to the worktree and commondir relative to gitdir.
func repository(worktree string) string {
	dir := filepath.Join(worktree, ".git")
	info, err := os.Stat(dir)
	if err != nil {
		return worktree
	}
	if info.Mode().IsRegular() {
		data, err := os.ReadFile(dir)
		name, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir: ")
		if err != nil || !ok || name == "" {
			return worktree
		}
		dir = relativeTo(worktree, name)
	} else if !info.IsDir() {
		return worktree
	}
	common := filepath.Join(dir, "commondir")
	if info, err := os.Stat(common); err == nil {
		if !info.Mode().IsRegular() {
			return worktree
		}
		data, err := os.ReadFile(common)
		if err != nil {
			return worktree
		}
		name := strings.TrimSpace(string(data))
		if name == "" {
			return worktree
		}
		dir = relativeTo(dir, name)
	} else if !os.IsNotExist(err) {
		return worktree
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return worktree
	}
	return paths.AbsReal(dir)
}

func relativeTo(base, name string) string {
	if filepath.IsAbs(name) {
		return name
	}
	return filepath.Join(base, name)
}

// An older build may still occupy a place in this repository. Keep its
// missing record field intact so it never qualifies for extra capacity.
func identifyLegacy(records []record) {
	for i, r := range records {
		if r.Repository == "" && filepath.IsAbs(r.Project) {
			records[i].legacyRepository = repository(r.Project)
		}
	}
}
