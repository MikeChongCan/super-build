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
	s := newStore(t, func(c *config.Settings) { c.XcodeCacheRoot = root; c.XcodeHostTools = true })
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
	s := newStore(t, func(c *config.Settings) { c.XcodeCacheRoot = root; c.XcodeHostTools = true })
	old := newStore(t, func(c *config.Settings) {
		c.XcodeCacheRoot = root
		c.XcodeHostTools = true
		c.HostToolsRoot = filepath.Join(root, xcodeHostToolsDir)
	})
	if s.legacyLocks(HostTools, "key")[0] != old.lockFile(HostTools, "key") {
		t.Fatal("missing old override lock")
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
	s := newStore(t, func(c *config.Settings) { c.XcodeCacheRoot = root; c.XcodeHostTools = true; c.HostToolsRoot = custom })
	p, err := s.Ensure(HostTools, "key", "")
	if err != nil || p != filepath.Join(custom, "key") || exists(filepath.Join(p, markerFile)) {
		t.Fatalf("override %s %v", p, err)
	}
	for _, p := range []string{filepath.Join(root, "SK-HOST-TOOLS.NOINDEX"), filepath.Join(root, xcodeHostToolsDir, "child")} {
		if _, err := Open(config.Settings{XcodeCacheRoot: root, XcodeHostTools: true, DerivedData: p}); err == nil {
			t.Fatalf("accepted overlap %s", p)
		}
		if _, err := Open(config.Settings{XcodeCacheRoot: root, XcodeHostTools: true, HostToolsRoot: filepath.Join(p, "child")}); err == nil {
			t.Fatalf("accepted nested host root %s", p)
		}
	}
}

func TestXcodeHostToolsSymlinks(t *testing.T) {
	root := paths.AbsReal(t.TempDir())
	outside := paths.AbsReal(t.TempDir())
	write(t, filepath.Join(outside, "other", "data"), "keep")
	s := newStore(t, func(c *config.Settings) { c.XcodeCacheRoot = root; c.XcodeHostTools = true })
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

func TestXcodeHostToolsDefaultStillPrunesOriginalLayout(t *testing.T) {
	root := paths.AbsReal(t.TempDir())
	s := newStore(t, func(c *config.Settings) { c.XcodeCacheRoot = root })
	old := makeUnit(t, s, HostTools, "old", "", 30*24*time.Hour)
	if old.path != filepath.Join(root, ".super-build", "host-tools", "old") || len(s.Status(time.Now()).HostTools) != 1 {
		t.Fatalf("lost original host tools: %s", old.path)
	}
	if _, err := s.Prune(PruneOptions{Force: true, Limits: config.Limits{MaxIdleDays: 14}}); err != nil || exists(old.path) {
		t.Fatalf("old cache not pruned: %v", err)
	}
}

func TestXcodeHostToolsVolumeAliases(t *testing.T) {
	root := paths.AbsReal(t.TempDir())
	s := newStore(t, func(c *config.Settings) { c.XcodeCacheRoot = root; c.XcodeHostTools = true })
	alias := newStore(t, func(c *config.Settings) { c.XcodeCacheRoot = "/System/Volumes/Data" + root; c.XcodeHostTools = true })
	if filepath.Base(s.lockFile(HostTools, "active")) != filepath.Base(alias.lockFile(HostTools, "active")) {
		t.Fatal("different locks through volume alias")
	}
	old := makeUnit(t, s, HostTools, "active", "", 30*24*time.Hour)
	alt := s.pathLock("/System/Volumes/Data" + old.path)
	if len(s.legacyLocks(HostTools, "active")) < 2 {
		return
	}
	lock, err := acquire(alt, old.path, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	if busy, _ := s.probeUnit(HostTools, "active"); !busy {
		t.Fatal("missed old lock")
	}
	if err := s.remove(old, nil); !errors.Is(err, refuseLocked) {
		t.Fatalf("old build in progress: %v", err)
	}
	lock.Release()
	if err := s.remove(old, nil); err != nil {
		t.Fatal(err)
	}
}

func TestXcodeHostToolLockAliasInProcess(t *testing.T) {
	root := paths.AbsReal(t.TempDir())
	s := newStore(t, func(c *config.Settings) { c.XcodeCacheRoot = root; c.XcodeHostTools = true })
	lock, err := s.LockShared(HostTools, "busy", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(s.Root, alias); err != nil {
		t.Fatal(err)
	}
	other := *s
	other.Root = alias
	if busy, _ := other.probeUnit(HostTools, "busy"); !busy {
		t.Fatal("missed active lock")
	}
	if l, err := other.Lock(HostTools, "busy", 0); err == nil {
		l.Release()
		t.Fatal("acquired lock through alias")
	}
}

func TestXcodeLegacyLockMixedCaseDataVolume(t *testing.T) {
	s := &Store{Root: "locks-root", xcodeRoot: "/system/Volumes/DATA/Users/Dev/cache", xcodeHostTools: true}
	want := s.pathLock("/Users/Dev/cache/sk-host-tools.noindex/busy")
	keys := s.legacyLocks(HostTools, "busy")
	if len(keys) != 2 || keys[1] != want {
		t.Fatalf("missing compatibility lock %q: %v", want, keys)
	}
}
