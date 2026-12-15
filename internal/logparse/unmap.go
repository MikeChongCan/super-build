package logparse

import (
	"path/filepath"
	"strings"

	"github.com/MikeChongCan/super-build/internal/paths"
)

// UnmapPath changes a path from compiler or test output into a path that the reader can open: the
// mapped prefixes /^wt and /^dd become the real folders, and a path in the repository becomes
// relative to it. rawOut is the unchanged input.
func UnmapPath(raw, repoRoot, derivedData string) (display, rawOut string) {
	if rest, ok := strings.CutPrefix(raw, "/^wt/"); ok {
		return rest, raw
	}
	if rest, ok := strings.CutPrefix(raw, "/^dd/"); ok && derivedData != "" {
		return filepath.Join(derivedData, rest), raw
	}
	if repoRoot != "" {
		for _, root := range paths.Spellings(filepath.Clean(repoRoot)) {
			if rest, ok := strings.CutPrefix(raw, root+"/"); ok {
				return rest, raw
			}
		}
	}
	return raw, raw
}
