package cache

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/paths"
)

func TestXcodeHostToolsOwnershipAndPrune(t *testing.T) {
	root := paths.AbsReal(t.TempDir())
	s := newStore(t, func(c *config.Settings) { c.XcodeCacheRoot = root })
	base := filepath.Join(root, xcodeHostToolsDir)
	existing := filepath.Join(base, "existing")
	write(t, filepath.Join(existing, "data"), "keep")
	if p, err := s.Ensure(HostTools, "existing", ""); err != nil || p != existing {
		t.Fatalf("%s %v", p, err)
	}
	if exists(filepath.Join(existing, markerFile)) {
		t.Fatal("marked existing directory")
	}
	old := makeUnit(t, s, HostTools, "old", "", 30*24*time.Hour)
	locked := makeUnit(t, s, HostTools, "locked", "", 30*24*time.Hour)
	lock, err := s.LockShared(HostTools, "locked", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	unrelated := filepath.Join(root, "unrelated", "data")
	write(t, unrelated, "keep")
	report, err := s.Prune(PruneOptions{Force: true, Limits: config.Limits{MaxIdleDays: 14}})
	if err != nil {
		t.Fatal(err)
	}
	if exists(old.path) || !exists(existing) || !exists(locked.path) || !exists(unrelated) {
		t.Fatalf("unexpected cleanup: %+v", report)
	}
}

func TestXcodeHostToolsOldOverrideLockCompatibility(t *testing.T) {
	root := paths.AbsReal(t.TempDir())
	s := newStore(t, func(c *config.Settings) { c.XcodeCacheRoot = root })
	old := newStore(t, func(c *config.Settings) {
		c.XcodeCacheRoot = root
		c.HostToolsRoot = filepath.Join(root, xcodeHostToolsDir)
	})
	if s.lockFile(HostTools, "key") != old.lockFile(HostTools, "key") {
		t.Fatalf("locks differ: %s %s", s.lockFile(HostTools, "key"), old.lockFile(HostTools, "key"))
	}
	lock, err := old.LockShared(HostTools, "key", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	if _, err := s.Lock(HostTools, "key", 0); err == nil {
		t.Fatal("lock did not block")
	}
}

func TestXcodeHostToolsOverrideAndOverlap(t *testing.T) {
	root := paths.AbsReal(t.TempDir())
	custom := filepath.Join(t.TempDir(), "tools")
	s := newStore(t, func(c *config.Settings) { c.XcodeCacheRoot = root; c.HostToolsRoot = custom })
	p, err := s.Ensure(HostTools, "key", "")
	if err != nil || p != filepath.Join(custom, "key") || exists(filepath.Join(p, markerFile)) {
		t.Fatalf("override %s %v", p, err)
	}
	for _, p := range []string{filepath.Join(root, "SK-HOST-TOOLS.NOINDEX"), filepath.Join(root, xcodeHostToolsDir, "child")} {
		if _, err := Open(config.Settings{XcodeCacheRoot: root, DerivedData: p}); err == nil {
			t.Fatalf("accepted overlap %s", p)
		}
		if _, err := Open(config.Settings{XcodeCacheRoot: root, HostToolsRoot: filepath.Join(p, "child")}); err == nil {
			t.Fatalf("accepted nested host root %s", p)
		}
	}
}

func TestXcodeHostToolsSymlinks(t *testing.T) {
	root := paths.AbsReal(t.TempDir())
	outside := paths.AbsReal(t.TempDir())
	s := newStore(t, func(c *config.Settings) { c.XcodeCacheRoot = root })
	if err := os.Symlink(outside, filepath.Join(root, xcodeHostToolsDir)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Ensure(HostTools, "key", ""); err == nil {
		t.Fatal("accepted symlink container")
	}
	if exists(filepath.Join(outside, "key")) || len(s.list(HostTools)) != 0 {
		t.Fatal("followed container symlink")
	}
	if err := os.Remove(filepath.Join(root, xcodeHostToolsDir)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, xcodeHostToolsDir), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, xcodeHostToolsDir, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Ensure(HostTools, "link", ""); err == nil {
		t.Fatal("accepted symlink unit")
	}
	u, err := s.inspect(HostTools, "link")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.remove(u, nil); !errors.Is(err, refuseSymlink) {
		t.Fatalf("remove symlink: %v", err)
	}
}
