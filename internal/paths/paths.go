// Package paths has the path helpers that every other package shares.
package paths

import (
	"os"
	"path/filepath"
	"strings"
)

// AbsReal resolves p to an absolute clean path. It resolves symlinks on the part that exists,
// so the result is the same before and after the last folders are created.
func AbsReal(p string) string {
	if p == "" {
		return ""
	}
	base, rest := split(p)
	return filepath.Join(append([]string{base}, rest...)...)
}

// split returns the part of p that exists, without symlinks, and the names after it.
func split(p string) (base string, rest []string) {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	for cur := abs; ; cur = filepath.Dir(cur) {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			return resolved, rest
		}
		if filepath.Dir(cur) == cur {
			return abs, nil
		}
		rest = append([]string{filepath.Base(cur)}, rest...)
	}
}

// IsSameOrAncestor reports whether dir is target or a folder above it. It compares the folders on
// the disk and not their names, because most volumes of a Mac ignore case. Names that do not exist
// yet are compared without case, also on a volume where case matters.
func IsSameOrAncestor(dir, target string) bool {
	if dir == "" || target == "" {
		return false
	}
	dirBase, dirRest := split(dir)
	base, rest := split(target)
	if len(dirRest) > 0 {
		// dir does not exist, so it can only be target or above it when both end in the same folder.
		if len(dirRest) > len(rest) || !sameFile(dirBase, base) {
			return false
		}
		return strings.EqualFold(filepath.Join(dirRest...), filepath.Join(rest[:len(dirRest)]...))
	}
	for cur := base; ; cur = filepath.Dir(cur) {
		if sameFile(dirBase, cur) {
			return true
		}
		if filepath.Dir(cur) == cur {
			return false
		}
	}
}

func sameFile(a, b string) bool {
	if a == b {
		return true
	}
	ia, errA := os.Stat(a)
	ib, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ia, ib)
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
