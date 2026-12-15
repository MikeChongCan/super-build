// Package paths has the path helpers that every other package shares.
package paths

import (
	"path/filepath"
	"strings"
)

// AbsReal resolves p to an absolute clean path. It resolves symlinks on the part that exists,
// so the result is the same before and after the last folders are created.
func AbsReal(p string) string {
	if p == "" {
		return ""
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	rest := ""
	for cur := abs; ; cur = filepath.Dir(cur) {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(resolved, rest)
		}
		if filepath.Dir(cur) == cur {
			return abs
		}
		rest = filepath.Join(filepath.Base(cur), rest)
	}
}

// IsSameOrAncestor reports whether dir is target or a folder above it.
func IsSameOrAncestor(dir, target string) bool {
	if dir == "" || target == "" {
		return false
	}
	dir, target = filepath.Clean(dir), filepath.Clean(target)
	if dir == target || dir == string(filepath.Separator) {
		return true
	}
	return strings.HasPrefix(target, dir+string(filepath.Separator))
}

// Spellings returns the names that macOS tools use for one real path. /var, /tmp and /etc are
// symlinks into /private, and xcodebuild removes the /private prefix from the paths it prints
// and passes to compilers.
func Spellings(real string) []string {
	for _, dir := range []string{"/private/var/", "/private/tmp/", "/private/etc/"} {
		if strings.HasPrefix(real, dir) {
			return []string{real, strings.TrimPrefix(real, "/private")}
		}
	}
	return []string{real}
}
