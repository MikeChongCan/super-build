package cache

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/paths"
)

func TestXcodeLayoutOwnershipAndCleanup(t *testing.T) {
	root := paths.AbsReal(t.TempDir())
	s := newStore(t, func(c *config.Settings) { c.XcodeCacheRoot = root })
	if got := s.Path(CAS, CASName); got != filepath.Join(root, "CompilationCache.noindex") {
		t.Fatal(got)
	}
	unrelated := filepath.Join(root, "unrelated")
	write(t, filepath.Join(unrelated, "data"), "keep")
	unowned := filepath.Join(root, "wt-existing")
	write(t, filepath.Join(unowned, "data"), "keep")
	if _, err := s.Ensure(DerivedData, "wt-existing", ""); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(unowned, markerFile)) {
		t.Fatal("adopted existing directory")
	}
	dd := makeUnit(t, s, DerivedData, "wt-new", "", 30*24*time.Hour)
	cas := makeUnit(t, s, CAS, CASName, "", 30*24*time.Hour)
	if len(s.list(DerivedData)) != 2 {
		t.Fatal("included unrelated siblings")
	}
	if err := s.remove(dd, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.remove(cas, nil); err != nil {
		t.Fatal(err)
	}
	if !exists(unowned) || !exists(unrelated) {
		t.Fatal("removed unowned directory")
	}
	if exists(dd.path) || exists(cas.path) {
		t.Fatal("owned cache was not removed")
	}
}

func TestXcodeLayoutOverrides(t *testing.T) {
	root := paths.AbsReal(t.TempDir())
	dd := filepath.Join(t.TempDir(), "dd")
	cas := filepath.Join(t.TempDir(), "cas")
	s := newStore(t, func(c *config.Settings) { c.XcodeCacheRoot, c.DerivedData, c.CASPath = root, dd, cas })
	for _, tc := range []struct {
		k          Kind
		name, want string
	}{{DerivedData, "wt-a", dd}, {CAS, CASName, cas}} {
		p, err := s.Ensure(tc.k, tc.name, "")
		if err != nil || p != tc.want {
			t.Fatalf("%s %s %v", tc.k, p, err)
		}
		if _, err := os.Stat(filepath.Join(p, markerFile)); !os.IsNotExist(err) {
			t.Fatal("override marked")
		}
	}
}

func TestXcodeLayoutRejectsOverlappingOverridesAndSymlink(t *testing.T) {
	root := paths.AbsReal(t.TempDir())
	for _, p := range []string{root, filepath.Join(root, "WT-existing", "nested"), filepath.Join(root, "compilationcache.NOINDEX"), filepath.Join(root, ".super-build", "outside")} {
		_, err := Open(config.Settings{CacheRoot: t.TempDir(), XcodeCacheRoot: root, CASPath: p})
		if err == nil {
			t.Errorf("accepted overlapping path %s", p)
		}
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, ".super-build")); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(config.Settings{CacheRoot: t.TempDir(), XcodeCacheRoot: root}); err == nil {
		t.Fatal("accepted symlink control directory")
	}
}

func TestXcodeLayoutStatusAndPrune(t *testing.T) {
	root := paths.AbsReal(t.TempDir())
	s := newStore(t, func(c *config.Settings) { c.XcodeCacheRoot = root })
	cas := makeUnit(t, s, CAS, CASName, "", 30*24*time.Hour)
	status := s.Status(time.Now())
	if status.CAS.Path != cas.path || !status.CAS.Owned {
		t.Fatalf("bad CAS status: %+v", status.CAS)
	}
	report, err := s.Prune(PruneOptions{Force: true, Limits: config.Limits{MinFreeGB: 1}, Free: func(string) int64 { return 0 }})
	if err != nil || exists(cas.path) {
		t.Fatalf("CAS was not pruned: %+v %v", report, err)
	}
}

func TestXcodeLayoutNameCollision(t *testing.T) {
	root := paths.AbsReal(t.TempDir())
	s := newStore(t, func(c *config.Settings) { c.XcodeCacheRoot = root })
	for _, tc := range []struct {
		short, unique, want string
		dry                 bool
	}{
		{"wt-app", "wt-app-1111", "wt-app", true},
		{"wt-app", "wt-app-2222", "wt-app", false},
		{"wt-App", "wt-App-3333", "wt-App-3333", false},
		{"wt-app", "wt-app-1111", "wt-app-1111", true},
		{"wt-app", "wt-app-1111", "wt-app-1111", false},
		{"wt-app", "wt-app-2222", "wt-app", false},
	} {
		got, err := s.XcodeUnit(tc.short, tc.unique, tc.dry)
		if err != nil || got != tc.want {
			t.Fatalf("%+v: %q %v", tc, got, err)
		}
	}
}

func TestXcodeLayoutRejectsSymlinkUnits(t *testing.T) {
	root := paths.AbsReal(t.TempDir())
	s := newStore(t, func(c *config.Settings) { c.XcodeCacheRoot = root })
	parent := makeUnit(t, s, DerivedData, "wt-b", "", 0)
	for _, tc := range []struct {
		k    Kind
		name string
	}{{DerivedData, "wt-a"}, {CAS, CASName}} {
		if err := os.Symlink(parent.path, s.Path(tc.k, tc.name)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Ensure(tc.k, tc.name, ""); err == nil {
			t.Fatal("followed symlink", tc)
		}
	}
}

func TestXcodeFirstCleanupPreview(t *testing.T) {
	root := paths.AbsReal(t.TempDir())
	s := newStore(t, func(c *config.Settings) { c.XcodeCacheRoot = root })
	write(t, filepath.Join(root, "wt-existing", "file"), "keep")
	write(t, filepath.Join(root, "CompilationCache.noindex", "file"), "keep")
	report, err := s.Prune(PruneOptions{DryRun: true})
	if err != nil || len(report.Skipped) != 2 || exists(s.Root) {
		t.Fatal(report, err)
	}
}

func TestXcodeLayoutSPMUnit(t *testing.T) {
	root := paths.AbsReal(t.TempDir())
	s := newStore(t, func(c *config.Settings) { c.XcodeCacheRoot = root })
	spm := makeUnit(t, s, DerivedData, "spm-pkg-1234", "", 30*24*time.Hour)
	status := s.Status(time.Now())
	if len(status.DerivedData) != 1 || status.DerivedData[0].Name != spm.name || !status.DerivedData[0].Owned {
		t.Fatalf("bad SPM unit status: %+v", status.DerivedData)
	}
	if _, err := Open(config.Settings{CacheRoot: t.TempDir(), XcodeCacheRoot: root, CASPath: filepath.Join(spm.path, "nested")}); err == nil {
		t.Error("accepted overlapping path inside spm-* unit")
	}
	report, err := s.Prune(PruneOptions{Force: true, Limits: config.Limits{MaxIdleDays: 1}})
	if err != nil || exists(spm.path) {
		t.Fatalf("SPM unit was not pruned: %+v %v", report, err)
	}
}
