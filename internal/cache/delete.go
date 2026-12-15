package cache

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/paths"
)

// refusal says why remove did not delete something.
type refusal string

const (
	refuseOutsideRoot refusal = "outside_root"
	refuseUserPath    refusal = "user_path"
	refuseLocked      refusal = "locked"
	refuseMissing     refusal = "missing"
	refuseSymlink     refusal = "symlink"
	refuseReplaced    refusal = "replaced"
	refuseNotOwned    refusal = "not_owned"

	refuseRecentlyUsed refusal = "recently_used"
)

func (r refusal) Error() string { return "not deleted: " + string(r) }

// logFile is one raw log inside a log folder.
type logFile struct {
	path string
	id   fileID
}

// remove is the only function that deletes cache data. It deletes the folder u, or only the raw
// log file inside u when file is not nil. u and file come from an earlier inspection, so remove
// takes the lock and checks everything again before it changes anything.
func (s *Store) remove(u unit, file *logFile) error {
	container := filepath.Join(s.Root, string(u.kind))
	if u.name == "" || u.name == "." || u.name == ".." || filepath.Base(u.name) != u.name ||
		s.userPaths[u.kind] == "" && u.path != filepath.Join(container, u.name) {
		return refuseOutsideRoot
	}
	for _, p := range s.userPaths {
		if paths.IsSameOrAncestor(p, u.path) || paths.IsSameOrAncestor(u.path, p) {
			return refuseUserPath
		}
	}

	if u.kind != trash { // only the pruner works in the trash, and it holds its own lock
		lock, err := s.Lock(u.kind, u.name, 0)
		if err != nil {
			var e *model.Error
			if errors.As(err, &e) && e.Code == model.CodeBusy {
				return refuseLocked
			}
			return err
		}
		defer lock.Release()
	}

	// A symlink as container would move the whole tree out of the root.
	if info, err := os.Lstat(container); err != nil || !info.IsDir() {
		return refuseOutsideRoot
	}
	now, err := s.inspect(u.kind, u.name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return refuseMissing
	case err != nil:
		return err
	case now.symlink:
		return refuseSymlink
	case now.id != u.id:
		return refuseReplaced
	case !now.owned:
		return refuseNotOwned
	case file == nil && !now.lastUsed.Equal(u.lastUsed):
		return refuseRecentlyUsed
	}

	if file != nil {
		info, err := os.Lstat(file.path)
		if err != nil {
			return refuseMissing
		}
		if filepath.Dir(file.path) != u.path {
			return refuseOutsideRoot
		}
		if !info.Mode().IsRegular() {
			return refuseSymlink
		}
		if idOf(info) != file.id {
			return refuseReplaced
		}
		return os.Remove(file.path)
	}
	if u.kind == trash {
		return emptyTrash(u.path)
	}
	return s.discard(u)
}

// discard moves the folder u into the trash and empties it. The caller holds the lock and checked
// u, but a program that ignores our locks can replace the folder before the rename. So discard
// checks what it moved, and puts a wrong folder back.
func (s *Store) discard(u unit) error {
	if err := s.makeTrash(); err != nil {
		return err
	}
	moved := s.trashPath(deletedPrefix)
	if err := os.Rename(u.path, moved); err != nil {
		return fmt.Errorf("move %s to the trash: %w", u.path, err)
	}
	info, err := os.Lstat(moved)
	if err == nil && info.IsDir() && idOf(info) == u.id {
		if now, err := s.inspect(trash, filepath.Base(moved)); err == nil && now.owned {
			return emptyTrash(moved)
		}
	}
	if err := unix.RenamexNp(moved, u.path, unix.RENAME_EXCL); err != nil {
		return fmt.Errorf("%w; it is now at %s: %w", refuseReplaced, moved, err)
	}
	return refuseReplaced
}

// emptyTrash deletes a folder in the trash. The marker goes last: when the process is killed, the
// next run still sees that the rest belongs to super-build.
func emptyTrash(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name() == markerFile {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	if err := os.Remove(filepath.Join(dir, markerFile)); err != nil {
		return err
	}
	return os.Remove(dir)
}
