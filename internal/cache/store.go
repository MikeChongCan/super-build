package cache

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/paths"
)

// Kind is one type of cache folder. It is also the name of the folder in the cache root that
// contains all folders of this kind.
type Kind string

const (
	DerivedData Kind = "dd"
	CAS         Kind = "cas"
	HostTools   Kind = "host-tools"
	Logs        Kind = "logs"
	trash       Kind = "trash"
	locks       Kind = "locks"
)

// markerFile shows that super-build created a folder. Its modification time is the last use.
const markerFile = ".super-build-owner"

const xcodeHostToolsDir = "sk-host-tools.noindex"

type marker struct {
	Tool     string `json:"tool"`
	Kind     Kind   `json:"kind"`
	Name     string `json:"name"`
	Worktree string `json:"worktree,omitempty"`
}

type fileID struct{ dev, ino uint64 }

// Store is the cache root: <root>/{dd,cas,host-tools,logs}/<name>, plus lock files and trash.
type Store struct {
	Root           string
	xcodeRoot      string
	xcodeHostTools bool
	// userPaths replace the managed folder of a kind. They are never marked and never deleted.
	userPaths map[Kind]string
}

// Open checks the folder layout and returns the store. It does not create anything.
func Open(s config.Settings) (*Store, error) {
	st := &Store{Root: s.CacheRoot, xcodeRoot: paths.AbsReal(s.XcodeCacheRoot), userPaths: map[Kind]string{}}
	if st.xcodeRoot != "" {
		st.Root = filepath.Join(st.xcodeRoot, ".super-build")
		st.xcodeHostTools = s.XcodeHostTools && s.HostToolsRoot == ""
		if info, err := os.Lstat(st.Root); err == nil && !info.IsDir() {
			return nil, model.Errorf(model.CodeCacheLayout, "%s is not a real folder", st.Root).Steps("Choose a separate SUPER_BUILD_XCODE_CACHE_ROOT")
		}
	}
	for kind, p := range map[Kind]string{DerivedData: s.DerivedData, CAS: s.CASPath, HostTools: s.HostToolsRoot} {
		if p != "" {
			st.userPaths[kind] = p
		}
	}

	if st.xcodeRoot != "" {
		for kind, p := range st.userPaths {
			if paths.IsSameOrAncestor(p, st.xcodeRoot) {
				return nil, model.Errorf(model.CodeCacheLayout, "the %s folder overlaps the Xcode cache root", kind).Steps("Choose separate folders")
			}
			if paths.IsSameOrAncestor(st.xcodeRoot, p) {
				rel, err := filepath.Rel(strings.ToLower(st.xcodeRoot), strings.ToLower(paths.AbsReal(p)))
				first := strings.Split(rel, string(filepath.Separator))[0]
				// An inode match through a volume alias can give a relative
				// path starting with "..". Reject it rather than guessing the unit.
				hostOverlap := s.XcodeHostTools && strings.EqualFold(first, xcodeHostToolsDir) && !(kind == HostTools && strings.EqualFold(rel, xcodeHostToolsDir))
				if err != nil || first == ".." || xcodeDataName(first) || strings.EqualFold(first, "CompilationCache.noindex") || strings.EqualFold(first, ".super-build") || hostOverlap {
					return nil, model.Errorf(model.CodeCacheLayout, "the %s folder overlaps an Xcode cache unit", kind).Steps("Choose separate folders")
				}
			}
		}
	}
	// Cleanup owns everything in these folders, so a folder of the user must not be there.
	for _, managed := range []Kind{DerivedData, CAS, HostTools, Logs, trash, locks} {
		dir := paths.AbsReal(filepath.Join(st.Root, string(managed)))
		for kind, p := range st.userPaths {
			if paths.IsSameOrAncestor(dir, paths.AbsReal(p)) {
				return nil, model.Errorf(model.CodeCacheLayout, "the %s folder %s is inside %s, which super-build manages", kind, p, dir).
					Steps("Set it to a folder outside " + st.Root + ", or unset it to use the managed folder")
			}
		}
	}
	kinds := []Kind{DerivedData, CAS, HostTools}
	for i, a := range kinds {
		for _, b := range kinds[i+1:] {
			// In Xcode mode all managed units are siblings. The checks above
			// already exclude overrides inside them. Only pairs of overrides remain.
			if st.xcodeRoot != "" && (st.userPaths[a] == "" || st.userPaths[b] == "") {
				continue
			}
			pa, pb := st.base(a), st.base(b)
			if paths.IsSameOrAncestor(pa, pb) || paths.IsSameOrAncestor(pb, pa) {
				return nil, model.Errorf(model.CodeCacheLayout, "the %s folder %s and the %s folder %s must not contain each other", a, pa, b, pb).
					Steps("Set SUPER_BUILD_DERIVED_DATA, SUPER_BUILD_CAS_PATH and SUPER_BUILD_HOST_TOOLS_ROOT to separate folders, or unset them")
			}
		}
	}
	return st, nil
}

// base returns the folder that holds all units of a kind.
func (s *Store) base(k Kind) string {
	if p := s.userPaths[k]; p != "" {
		return p
	}
	if s.xcodeRoot != "" {
		switch k {
		case DerivedData, CAS:
			return s.xcodeRoot
		case HostTools:
			if s.xcodeHostTools {
				return filepath.Join(s.xcodeRoot, xcodeHostToolsDir)
			}
		}
	}
	return filepath.Join(s.Root, string(k))
}

// Path returns the folder of one unit. A DerivedData or CAS folder that the user picked is the unit itself.
func (s *Store) Path(k Kind, name string) string {
	if p := s.userPaths[k]; p != "" && k != HostTools {
		return p
	}
	if s.xcodeRoot != "" && k == CAS {
		return filepath.Join(s.xcodeRoot, "CompilationCache.noindex")
	}
	return filepath.Join(s.base(k), name)
}

func (s *Store) lockFile(k Kind, name string) string {
	id := string(k) + "-" + name
	if s.userPaths[k] != "" || s.xcodeRoot != "" && (k == DerivedData || k == CAS || (s.xcodeHostTools && k == HostTools)) {
		// Without case, because most Mac volumes ignore it. Two folders that differ only in case
		// then share a lock, which is safe.
		key := paths.AbsReal(s.Path(k, name))
		if s.userPaths[k] == "" {
			// The root may also be reached through a different volume alias.
			key = filepath.Base(s.Path(k, name))
			if k == HostTools {
				key = filepath.Join(xcodeHostToolsDir, key)
			}
		}
		return s.pathLock(key)
	}
	return filepath.Join(s.Root, string(locks), id+".lock")
}

func (s *Store) pathLock(key string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(key)))
	return filepath.Join(s.Root, string(locks), "path-"+hex.EncodeToString(sum[:8])+".lock")
}

// Older clients use an explicit override and lock the full path. Check both
// macOS data-volume spellings before deleting a managed unit.
func (s *Store) legacyLocks(k Kind, name string) []string {
	if k != HostTools || !s.xcodeHostTools {
		return nil
	}
	path := strings.ToLower(s.Path(k, name))
	out := []string{s.pathLock(path)}
	const prefix = "/system/volumes/data"
	if strings.HasPrefix(path, prefix+"/") {
		out = append(out, s.pathLock(strings.TrimPrefix(path, prefix)))
	} else if runtime.GOOS == "darwin" {
		out = append(out, s.pathLock(prefix+path))
	}
	return out
}

func (s *Store) probeUnit(k Kind, name string) (bool, int) {
	for _, path := range s.legacyLocks(k, name) {
		if busy, pid := probe(path); busy {
			return true, pid
		}
	}
	return probe(s.lockFile(k, name))
}

// Lock takes an exclusive lock on one unit.
func (s *Store) Lock(k Kind, name string, wait time.Duration) (*Lock, error) {
	lock, err := acquire(s.lockFile(k, name), s.Path(k, name), true, wait)
	if err != nil {
		return nil, err
	}
	for _, path := range s.legacyLocks(k, name) {
		old, err := acquire(path, s.Path(k, name), true, wait)
		if err != nil {
			lock.Release()
			return nil, err
		}
		lock.compat = append(lock.compat, old)
	}
	return lock, nil
}

// LockShared takes a shared lock on one unit: many builds can use it, and nothing can delete it.
func (s *Store) LockShared(k Kind, name string, wait time.Duration) (*Lock, error) {
	return acquire(s.lockFile(k, name), s.Path(k, name), false, wait)
}

// LockMachine takes an exclusive lock for work that must run only once on this Mac.
func (s *Store) LockMachine(name, what string, wait time.Duration) (*Lock, error) {
	return acquire(filepath.Join(s.Root, string(locks), name+".lock"), what, true, wait)
}

// LockSimulator waits until no other super-build run starts or slims the simulator. The holder can
// restart it, so there is no wait limit after which a caller could use it anyway: only ctx ends the
// wait. dir is the same for all cache folders, because simulators belong to the whole Mac.
func LockSimulator(ctx context.Context, dir, udid string) (*Lock, error) {
	path := filepath.Join(dir, "simulators", udid+".lock")
	for {
		lock, err := acquire(path, "the simulator "+udid, true, 200*time.Millisecond)
		var e *model.Error
		if err == nil || !errors.As(err, &e) || e.Code != model.CodeBusy {
			return lock, err
		}
		if ctx.Err() != nil {
			return nil, err
		}
	}
}

// Ensure creates the folder of a unit when it does not exist, and records its use. The caller
// holds a lock on the unit. A folder that exists without our marker is used but never marked, so
// it is never deleted.
func (s *Store) Ensure(k Kind, name, worktree string) (string, error) {
	path := s.Path(k, name)
	if s.userPaths[k] != "" {
		return path, os.MkdirAll(path, 0o755)
	}
	if s.xcodeHostTools && k == HostTools {
		if err := os.MkdirAll(s.xcodeRoot, 0o755); err != nil {
			return "", err
		}
		base := s.base(k)
		if err := os.Mkdir(base, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return "", err
		}
		if info, err := os.Lstat(base); err != nil || !info.IsDir() {
			return "", model.Errorf(model.CodeCacheLayout, "%s is not a real folder", base).Steps("Choose a separate SUPER_BUILD_XCODE_CACHE_ROOT")
		}
	}
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		if err := s.create(path, marker{Tool: "super-build", Kind: k, Name: name, Worktree: worktree}); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	if info, err := os.Lstat(path); err != nil || !info.IsDir() {
		return "", model.Errorf(model.CodeCacheLayout, "%s is not a folder", path).Steps("mv " + path + " " + path + ".old")
	}
	if u, err := s.inspect(k, name); err == nil && u.owned {
		now := time.Now()
		_ = os.Chtimes(filepath.Join(path, markerFile), now, now)
	}
	return path, nil
}

// create makes the folder and its marker in one atomic step, so a folder without a marker is
// always a folder that somebody else made.
func (s *Store) create(path string, m marker) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := s.makeTrash(); err != nil {
		return err
	}
	tmp := s.trashPath(newPrefix)
	if err := os.Mkdir(tmp, 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(tmp, markerFile), data, 0o644); err != nil {
		return err
	}
	err = renameNoReplace(tmp, path)
	if err != nil {
		// tmp holds only the marker that this call wrote.
		_ = os.Remove(filepath.Join(tmp, markerFile))
		_ = os.Remove(tmp)
	}
	if errors.Is(err, fs.ErrExist) {
		return nil // another process created it at the same time
	}
	return err
}

const (
	newPrefix     = "new-"
	deletedPrefix = "deleted-"
)

// trashName matches only the names that trashPath makes.
var trashName = regexp.MustCompile(`^(` + newPrefix + `|` + deletedPrefix + `)[A-Z2-7]{12}$`)

// makeTrash creates the trash folder. A symlink there would move data out of the root.
func (s *Store) makeTrash() error {
	dir := filepath.Join(s.Root, string(trash))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return model.Errorf(model.CodeCacheLayout, "%s is not a real folder", dir).Steps("mv " + dir + " " + dir + ".old")
	}
	return nil
}

func (s *Store) trashPath(prefix string) string {
	return filepath.Join(s.Root, string(trash), prefix+rand.Text()[:12])
}

// unit is a cache folder as seen at one moment.
type unit struct {
	kind     Kind
	name     string
	path     string
	id       fileID
	owned    bool
	symlink  bool
	worktree string
	lastUsed time.Time
	bytes    int64 // filled by the callers that need it
}

// inspect reads the state of a folder without following a symlink.
func (s *Store) inspect(k Kind, name string) (unit, error) {
	u := unit{kind: k, name: name, path: s.Path(k, name)}
	info, err := os.Lstat(u.path)
	if err != nil {
		return u, err
	}
	u.id = idOf(info)
	u.symlink = info.Mode()&fs.ModeSymlink != 0
	u.lastUsed = info.ModTime()
	if !info.IsDir() || s.userPaths[k] != "" {
		return u, nil
	}
	mpath := filepath.Join(u.path, markerFile)
	minfo, err := os.Lstat(mpath)
	if err != nil || !minfo.Mode().IsRegular() {
		return u, nil
	}
	data, err := os.ReadFile(mpath)
	if err != nil {
		return u, nil
	}
	var m marker
	if json.Unmarshal(data, &m) != nil || m.Tool != "super-build" {
		return u, nil
	}
	if k == trash { // the marker is the one of the place where the folder was
		known := m.Kind == DerivedData || m.Kind == CAS || m.Kind == HostTools || m.Kind == Logs
		if !known || m.Name == "" || !trashName.MatchString(name) {
			return u, nil
		}
	} else if m.Kind != k || m.Name != name {
		return u, nil
	}
	u.owned, u.worktree, u.lastUsed = true, m.Worktree, minfo.ModTime()
	return u, nil
}

// Platform discovery and SwiftPM builds also place units in the DerivedData root.
func xcodeDataName(name string) bool {
	name = strings.ToLower(name)
	return strings.HasPrefix(name, "wt-") || strings.HasPrefix(name, "probe-") || strings.HasPrefix(name, "spm-")
}

// list returns all folders of one kind, sorted by name.
func (s *Store) list(k Kind) []unit {
	if p := s.userPaths[k]; p != "" && k != HostTools {
		if u, err := s.inspect(k, filepath.Base(p)); err == nil {
			return []unit{u}
		}
		return nil
	}
	if s.xcodeRoot != "" && k == CAS {
		if u, err := s.inspect(k, CASName); err == nil {
			return []unit{u}
		}
		return nil
	}
	if s.xcodeHostTools && k == HostTools {
		if info, err := os.Lstat(s.base(k)); err != nil || !info.IsDir() {
			return nil
		}
	}
	entries, _ := os.ReadDir(s.base(k))
	var out []unit
	for _, e := range entries {
		if s.xcodeRoot != "" && k == DerivedData && !xcodeDataName(e.Name()) {
			continue
		}
		if strings.HasPrefix(e.Name(), ".") || (!e.IsDir() && e.Type()&fs.ModeSymlink == 0) {
			continue
		}
		if u, err := s.inspect(k, e.Name()); err == nil {
			out = append(out, u)
		}
	}
	return out
}

func (u unit) orphaned() bool { return worktreeGone(u.worktree, "/Volumes") }

// worktreeGone says if a worktree was deleted. Its disk can also be away for a while: macOS mounts
// disks in the folder volumes, and an unmounted disk can leave its folder there. Without the disk
// nothing is known, so the answer is no.
func worktreeGone(worktree, volumes string) bool {
	if worktree == "" {
		return false
	}
	if _, err := os.Stat(worktree); !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	rel, err := filepath.Rel(volumes, worktree)
	if err != nil || !filepath.IsLocal(rel) {
		return true // not on another disk
	}
	name, _, _ := strings.Cut(rel, string(filepath.Separator))
	return isMountPoint(filepath.Join(volumes, name))
}

// isMountPoint says if a volume is mounted at path: then it is not on the volume of its parent.
func isMountPoint(path string) bool {
	var st, parent unix.Stat_t
	return unix.Stat(path, &st) == nil && unix.Stat(filepath.Dir(path), &parent) == nil && st.Dev != parent.Dev
}

func idOf(info os.FileInfo) fileID {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fileID{}
	}
	return fileID{dev: uint64(st.Dev), ino: st.Ino}
}

// DiskFree returns the free bytes of the volume that holds path, or of its nearest existing parent.
func DiskFree(path string) int64 {
	for {
		var st unix.Statfs_t
		if err := unix.Statfs(path, &st); err == nil {
			return int64(st.Bavail) * int64(st.Bsize)
		}
		parent := filepath.Dir(path)
		if parent == path {
			return 0
		}
		path = parent
	}
}

// diskUsage returns the allocated bytes of a folder. It counts a hard-linked file once.
func diskUsage(root string) int64 {
	seen := map[fileID]bool{}
	var blocks int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return nil
		}
		if st.Nlink > 1 && !info.IsDir() {
			id := idOf(info)
			if seen[id] {
				return nil
			}
			seen[id] = true
		}
		blocks += st.Blocks
		return nil
	})
	return blocks * 512
}

// NewLog returns the path of a new raw log in the log folder `name`. The caller holds a shared
// lock on the folder.
func (s *Store) NewLog(name, worktree, label string, now time.Time) (string, error) {
	dir, err := s.Ensure(Logs, name, worktree)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, fmt.Sprintf("%s-%s-%s.log", now.UTC().Format("20060102T150405Z"), label, rand.Text()[:6])), nil
}

// XcodeUnit reserves the short name for one worktree, project and platform.
// Keep the binding next to the locks so deleting DerivedData cannot change
// which project a later app-path or test-without-building call sees.
func (s *Store) XcodeUnit(preferred, unique string, dry bool) (string, error) {
	if s.xcodeRoot == "" || s.userPaths[DerivedData] != "" {
		return unique, nil
	}
	if !dry {
		lock, err := s.LockMachine("xcode-names", "Xcode folder assignment", 5*time.Second)
		if err != nil {
			return "", err
		}
		defer lock.Release()
	}
	for _, name := range []string{preferred, unique} {
		binding := s.lockFile(DerivedData, name) + ".target"
		data, err := os.ReadFile(binding)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			if !dry {
				f, err := os.OpenFile(binding, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
				if err != nil {
					return "", err
				}
				_, err = f.WriteString(unique)
				closeErr := f.Close()
				if err != nil {
					return "", err
				}
				if closeErr != nil {
					return "", closeErr
				}
			}
			return name, nil
		case err != nil:
			return "", err
		case string(data) == unique:
			return name, nil
		}
	}
	return "", model.Errorf(model.CodeCacheLayout, "both Xcode folder names are already in use for %s", preferred).Steps("Set SUPER_BUILD_DERIVED_DATA to a dedicated folder")
}
