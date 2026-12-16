// Package cache owns the folders that super-build keeps on disk: it creates, marks, locks,
// measures and deletes them.
package cache

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/MikeChongCan/super-build/internal/model"
)

// Lock is a held fcntl lock. Release it when the work is done.
type Lock struct {
	path   string
	once   sync.Once
	compat []*Lock
}

type heldLock struct {
	file      *os.File
	exclusive bool
	refs      int
}

// held lists the locks of this process. fcntl locks belong to the process, and the kernel drops
// them when any file descriptor of the same file closes. So one table for the whole process must
// know every open lock file, and nothing may open a file that is in it.
var held = struct {
	sync.Mutex
	locks map[string]*heldLock
}{locks: map[string]*heldLock{}}

// Release gives the lock back. Calling it again does nothing.
func (l *Lock) Release() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		for _, lock := range l.compat {
			lock.Release()
		}
		held.Lock()
		defer held.Unlock()
		h := held.locks[l.path]
		if h.refs--; h.refs == 0 {
			delete(held.locks, l.path)
			_ = h.file.Close()
		}
	})
}

// acquire takes a lock on the file at path, which it creates when needed. Lock files are never
// deleted, so a lock always protects the same inode. `what` names the locked thing in errors.
func acquire(path, what string, exclusive bool, wait time.Duration) (*Lock, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create lock folder: %w", err)
	}
	kind := int16(unix.F_RDLCK)
	if exclusive {
		kind = unix.F_WRLCK
	}
	for deadline := time.Now().Add(wait); ; {
		ok, pid, err := tryAcquire(&path, kind)
		if err != nil {
			return nil, fmt.Errorf("lock %s: %w", path, err)
		}
		if ok {
			return &Lock{path: path}, nil
		}
		left := time.Until(deadline)
		if left <= 0 {
			return nil, model.Errorf(model.CodeBusy, "%s is in use by another super-build run (pid %d)", what, pid)
		}
		time.Sleep(min(left, 50*time.Millisecond))
	}
}

// Resolve aliases before opening a second descriptor. Closing that descriptor
// would drop every fcntl lock this process holds on the same inode.
func heldPath(path string) string {
	if len(held.locks) == 0 || held.locks[path] != nil {
		return path
	}
	info, err := os.Stat(path)
	if err != nil {
		return path
	}
	for key, h := range held.locks {
		if other, err := h.file.Stat(); err == nil && os.SameFile(info, other) {
			return key
		}
	}
	return path
}

func tryAcquire(requested *string, kind int16) (ok bool, holder int, err error) {
	held.Lock()
	defer held.Unlock()
	path := heldPath(*requested)
	if h := held.locks[path]; h != nil {
		if h.exclusive || kind == unix.F_WRLCK {
			return false, os.Getpid(), nil
		}
		h.refs++
		*requested = path
		return true, 0, nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return false, 0, err
	}
	for {
		err = unix.FcntlFlock(f.Fd(), unix.F_SETLK, &unix.Flock_t{Type: kind, Whence: io.SeekStart})
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	if err == nil {
		held.locks[path] = &heldLock{file: f, exclusive: kind == unix.F_WRLCK, refs: 1}
		return true, 0, nil
	}
	defer f.Close()
	if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EACCES) {
		return false, holderPID(f), nil
	}
	return false, 0, err
}

func holderPID(f *os.File) int {
	q := unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart}
	if err := unix.FcntlFlock(f.Fd(), unix.F_GETLK, &q); err != nil || q.Type == unix.F_UNLCK {
		return 0
	}
	return int(q.Pid)
}

// probe reports who holds a lock on the file at path, without taking a lock.
func probe(path string) (locked bool, pid int) {
	held.Lock()
	defer held.Unlock()
	if held.locks[heldPath(path)] != nil {
		return true, os.Getpid()
	}
	f, err := os.Open(path)
	if err != nil {
		return false, 0
	}
	defer f.Close()
	pid = holderPID(f)
	return pid != 0, pid
}
