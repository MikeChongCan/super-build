package cache

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/paths"
)

// TestMain lets a test start this binary as another process that holds a lock.
func TestMain(m *testing.M) {
	if path := os.Getenv("TEST_HOLD_LOCK"); path != "" {
		if _, err := acquire(path, path, true, 0); err != nil {
			fmt.Println("error", err)
			os.Exit(1)
		}
		fmt.Println("held")
		_, _ = bufio.NewReader(os.Stdin).ReadByte() // until the test closes stdin
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func holdInOtherProcess(t *testing.T, path string) (pid int) {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "TEST_HOLD_LOCK="+path)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(); _ = cmd.Wait() })
	line, _ := bufio.NewReader(out).ReadString('\n')
	if line != "held\n" {
		t.Fatalf("helper said %q", line)
	}
	return cmd.Process.Pid
}

func newStore(t *testing.T, edit func(*config.Settings)) *Store {
	t.Helper()
	s := config.Settings{CacheRoot: filepath.Join(paths.AbsReal(t.TempDir()), "cache")}
	if edit != nil {
		edit(&s)
	}
	st, err := Open(s)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// makeUnit creates a marked folder with some data in it, last used `age` ago.
func makeUnit(t *testing.T, s *Store, k Kind, name, worktree string, age time.Duration) unit {
	t.Helper()
	dir, err := s.Ensure(k, name, worktree)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "data", "file"), "x")
	then := time.Now().Add(-age)
	if err := os.Chtimes(filepath.Join(dir, markerFile), then, then); err != nil {
		t.Fatal(err)
	}
	u, err := s.inspect(k, name)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func TestRemoveDeletesAnOwnedFolder(t *testing.T) {
	s := newStore(t, nil)
	for _, k := range []Kind{DerivedData, CAS, HostTools, Logs} {
		u := makeUnit(t, s, k, "a", "", 0)
		if !u.owned {
			t.Fatalf("%s: a new folder must have our marker", k)
		}
		if err := s.remove(u, nil); err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		if exists(u.path) {
			t.Errorf("%s: folder still exists", k)
		}
	}
	if left, _ := os.ReadDir(filepath.Join(s.Root, "trash")); len(left) != 0 {
		t.Errorf("trash is not empty: %v", left)
	}
}

func TestRemoveRefusals(t *testing.T) {
	mustRefuse := func(t *testing.T, s *Store, u unit, file *logFile, want refusal, keep ...string) {
		t.Helper()
		var got refusal
		if err := s.remove(u, file); !errors.As(err, &got) || got != want {
			t.Errorf("remove = %v, want %s", err, want)
		}
		for _, p := range keep {
			if !exists(p) {
				t.Errorf("%s was deleted", p)
			}
		}
	}

	t.Run("outside root", func(t *testing.T) {
		s := newStore(t, nil)
		u := makeUnit(t, s, DerivedData, "a", "", 0)
		outside := u
		outside.path = filepath.Join(filepath.Dir(s.Root), "other")
		write(t, filepath.Join(outside.path, "file"), "x")
		mustRefuse(t, s, outside, nil, refuseOutsideRoot, outside.path)
		for _, name := range []string{"..", ".", "", "../logs", "a/data"} {
			bad := u
			bad.name, bad.path = name, filepath.Join(s.Root, "dd", name)
			mustRefuse(t, s, bad, nil, refuseOutsideRoot, u.path)
		}
	})

	t.Run("container is a symlink", func(t *testing.T) {
		s := newStore(t, nil)
		u := makeUnit(t, s, DerivedData, "a", "", 0)
		elsewhere := filepath.Join(filepath.Dir(s.Root), "elsewhere")
		if err := os.Rename(filepath.Join(s.Root, "dd"), elsewhere); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(elsewhere, filepath.Join(s.Root, "dd")); err != nil {
			t.Fatal(err)
		}
		mustRefuse(t, s, u, nil, refuseOutsideRoot, filepath.Join(elsewhere, "a", "data"))
	})

	t.Run("no marker", func(t *testing.T) {
		s := newStore(t, nil)
		dir := s.Path(DerivedData, "theirs")
		write(t, filepath.Join(dir, "file"), "x")
		if _, err := s.Ensure(DerivedData, "theirs", ""); err != nil { // using it must not mark it
			t.Fatal(err)
		}
		u, _ := s.inspect(DerivedData, "theirs")
		mustRefuse(t, s, u, nil, refuseNotOwned, filepath.Join(dir, "file"))
	})

	t.Run("marker of another folder", func(t *testing.T) {
		s := newStore(t, nil)
		u := makeUnit(t, s, DerivedData, "a", "", 0)
		dir := s.Path(DerivedData, "b")
		if err := os.CopyFS(dir, os.DirFS(u.path)); err != nil {
			t.Fatal(err)
		}
		b, _ := s.inspect(DerivedData, "b")
		mustRefuse(t, s, b, nil, refuseNotOwned, dir)
	})

	t.Run("symlink", func(t *testing.T) {
		s := newStore(t, nil)
		u := makeUnit(t, s, DerivedData, "a", "", 0)
		real := filepath.Join(filepath.Dir(s.Root), "real")
		if err := os.Rename(u.path, real); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(real, u.path); err != nil {
			t.Fatal(err)
		}
		link, _ := s.inspect(DerivedData, "a")
		mustRefuse(t, s, link, nil, refuseSymlink, real, u.path)
	})

	t.Run("replaced inode", func(t *testing.T) {
		s := newStore(t, nil)
		u := makeUnit(t, s, DerivedData, "a", "", 0)
		if err := os.Rename(u.path, u.path+"-old"); err != nil {
			t.Fatal(err)
		}
		makeUnit(t, s, DerivedData, "a", "", 0)
		mustRefuse(t, s, u, nil, refuseReplaced, u.path)
	})

	t.Run("missing", func(t *testing.T) {
		s := newStore(t, nil)
		u := makeUnit(t, s, DerivedData, "a", "", 0)
		if err := os.Rename(u.path, u.path+"-old"); err != nil {
			t.Fatal(err)
		}
		mustRefuse(t, s, u, nil, refuseMissing)
	})

	t.Run("locked by another process", func(t *testing.T) {
		s := newStore(t, nil)
		u := makeUnit(t, s, DerivedData, "a", "", 0)
		pid := holdInOtherProcess(t, s.lockFile(DerivedData, "a"))
		mustRefuse(t, s, u, nil, refuseLocked, u.path)
		if locked, got := probe(s.lockFile(DerivedData, "a")); !locked || got != pid {
			t.Errorf("probe = %v %d, want true %d", locked, got, pid)
		}
	})

	t.Run("locked by this process", func(t *testing.T) {
		s := newStore(t, nil)
		u := makeUnit(t, s, HostTools, "a", "", 0)
		lock, err := s.LockShared(HostTools, "a", 0)
		if err != nil {
			t.Fatal(err)
		}
		mustRefuse(t, s, u, nil, refuseLocked, u.path)
		lock.Release()
		if err := s.remove(u, nil); err != nil {
			t.Errorf("after release: %v", err)
		}
	})

	t.Run("user path", func(t *testing.T) {
		for _, k := range []Kind{DerivedData, CAS, HostTools} {
			mine := filepath.Join(paths.AbsReal(t.TempDir()), "mine")
			s := newStore(t, func(c *config.Settings) {
				switch k {
				case DerivedData:
					c.DerivedData = mine
				case CAS:
					c.CASPath = mine
				case HostTools:
					c.HostToolsRoot = mine
				}
			})
			dir, err := s.Ensure(k, "a", "")
			if err != nil {
				t.Fatal(err)
			}
			if exists(filepath.Join(dir, markerFile)) {
				t.Errorf("%s: a user path must never get a marker", k)
			}
			u, _ := s.inspect(k, "a")
			mustRefuse(t, s, u, nil, refuseUserPath, dir)
		}
	})

	t.Run("folder of the user in other case", func(t *testing.T) {
		if !oneCase(t) {
			t.Skip("the disk is case-sensitive")
		}
		s := newStore(t, nil)
		u := makeUnit(t, s, DerivedData, "a", "", 0)
		s.userPaths[CAS] = filepath.Join(filepath.Dir(u.path), "A", "Mine") // Open refuses this
		mustRefuse(t, s, u, nil, refuseUserPath, u.path)
	})

	t.Run("used after the inspection", func(t *testing.T) {
		s := newStore(t, nil)
		u := makeUnit(t, s, DerivedData, "a", "", time.Hour)
		if _, err := s.Ensure(DerivedData, "a", ""); err != nil { // a build that started and ended
			t.Fatal(err)
		}
		mustRefuse(t, s, u, nil, refuseRecentlyUsed, u.path)
	})

	t.Run("log file", func(t *testing.T) {
		s := newStore(t, nil)
		u := makeUnit(t, s, Logs, "a", "", 0)
		p := filepath.Join(u.path, "1.log")
		write(t, p, "x")
		info, _ := os.Lstat(p)
		file := &logFile{p, idOf(info)}

		other := filepath.Join(filepath.Dir(s.Root), "other.log")
		write(t, other, "x")
		otherInfo, _ := os.Lstat(other)
		mustRefuse(t, s, u, &logFile{other, idOf(otherInfo)}, refuseOutsideRoot, other)

		write(t, p+".new", "y")
		if err := os.Rename(p+".new", p); err != nil {
			t.Fatal(err)
		}
		mustRefuse(t, s, u, file, refuseReplaced, p)

		info, _ = os.Lstat(p)
		if err := s.remove(u, &logFile{p, idOf(info)}); err != nil || exists(p) {
			t.Errorf("remove log: %v", err)
		}
	})
}

func TestOpenRejectsNestedFolders(t *testing.T) {
	root := paths.AbsReal(t.TempDir())
	_, err := Open(config.Settings{CacheRoot: root, CASPath: filepath.Join(root, "x"), HostToolsRoot: filepath.Join(root, "x", "y")})
	var e *model.Error
	if !errors.As(err, &e) || e.Code != model.CodeCacheLayout {
		t.Errorf("err = %v", err)
	}
}

func TestOpenRejectsUserPathsInManagedFolders(t *testing.T) {
	dir := paths.AbsReal(t.TempDir())
	root, elsewhere := filepath.Join(dir, "cache"), filepath.Join(dir, "elsewhere")
	write(t, filepath.Join(elsewhere, "x"), "")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(root, "logs")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"cache/cas/mine", "cache/dd/mine", "cache/trash", "cache/locks/x", "elsewhere/mine", "cache/host-tools", "cache/DD/mine", "CACHE/Cas", "Cache/LOGS/x"} {
		if p != strings.ToLower(p) && !oneCase(t) {
			continue // another folder on this disk
		}
		p = filepath.Join(dir, p)
		for name, settings := range map[string]config.Settings{"dd": {DerivedData: p}, "cas": {CASPath: p}, "host tools": {HostToolsRoot: p}} {
			settings.CacheRoot = root
			var e *model.Error
			if _, err := Open(settings); !errors.As(err, &e) || e.Code != model.CodeCacheLayout {
				t.Errorf("%s at %s: %v", name, p, err)
			}
		}
	}
	var e *model.Error
	if _, err := Open(config.Settings{CacheRoot: root, CASPath: filepath.Join(dir, "Mine"), DerivedData: filepath.Join(dir, "mine", "x")}); !errors.As(err, &e) || e.Code != model.CodeCacheLayout {
		t.Errorf("two folders that differ only in case: %v", err)
	}
	if _, err := Open(config.Settings{CacheRoot: root, CASPath: filepath.Join(root, "my-cas")}); err != nil {
		t.Errorf("a folder of its own in the cache root: %v", err)
	}
}

// Something replaces the folder after the last check and before the rename.
func TestDiscardChecksWhatItMoved(t *testing.T) {
	for name, replace := range map[string]func(t *testing.T, s *Store, path string){
		"other folder": func(t *testing.T, s *Store, path string) { write(t, filepath.Join(path, "file"), "x") },
		"other folder with a marker": func(t *testing.T, s *Store, path string) {
			makeUnit(t, s, DerivedData, "a", "", 0)
		},
		"symlink": func(t *testing.T, s *Store, path string) {
			if err := os.Symlink(path+"-old", path); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newStore(t, nil)
			u := makeUnit(t, s, DerivedData, "a", "", 0)
			if err := os.Rename(u.path, u.path+"-old"); err != nil {
				t.Fatal(err)
			}
			replace(t, s, u.path)
			if err := s.discard(u); !errors.Is(err, refuseReplaced) {
				t.Errorf("discard = %v, want %s", err, refuseReplaced)
			}
			if !exists(u.path) || !exists(filepath.Join(u.path+"-old", "data", "file")) {
				t.Error("the replacement was deleted or stays in the trash")
			}
		})
	}
	t.Run("marker is gone", func(t *testing.T) {
		s := newStore(t, nil)
		u := makeUnit(t, s, DerivedData, "a", "", 0)
		if err := os.Remove(filepath.Join(u.path, markerFile)); err != nil {
			t.Fatal(err)
		}
		if err := s.discard(u); !errors.Is(err, refuseReplaced) || !exists(filepath.Join(u.path, "data", "file")) {
			t.Errorf("discard = %v", err)
		}
	})
	t.Run("trash is a symlink", func(t *testing.T) {
		s := newStore(t, nil)
		u := makeUnit(t, s, DerivedData, "a", "", 0)
		elsewhere := filepath.Join(filepath.Dir(s.Root), "elsewhere")
		if err := os.Rename(filepath.Join(s.Root, "trash"), elsewhere); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(elsewhere, filepath.Join(s.Root, "trash")); err != nil {
			t.Fatal(err)
		}
		if err := s.remove(u, nil); err == nil || !exists(u.path) {
			t.Errorf("remove = %v", err)
		}
		if _, err := s.Ensure(DerivedData, "b", ""); err == nil {
			t.Error("Ensure works through a trash folder that is a symlink")
		}
	})
}

func TestTrashRecovery(t *testing.T) {
	s := newStore(t, nil)
	const good = `{"tool":"super-build","kind":"dd","name":"a"}`
	old := time.Now().Add(-48 * time.Hour)
	for name, marker := range map[string]string{
		"deleted-ABCDEFGHIJ23":  good,
		"new-ABCDEFGHIJ23":      good,
		"deleted-ABCDEFGHIJK":   good, // too short
		"deleted-klmnopqrst23":  good,
		"deleted-ABCDEFGHIJ23x": good,
		"notes":                 good,
		"deleted-AAAAAAAAAAAA":  `{"tool":"super-build"}`,
		"deleted-BBBBBBBBBBBB":  `{"tool":"super-build","kind":"photos","name":"a"}`,
		"deleted-CCCCCCCCCCCC":  `{"tool":"super-build","kind":"dd"}`,
	} {
		path := filepath.Join(s.Root, "trash", name, markerFile)
		write(t, path, marker)
		_ = os.Chtimes(path, old, old)
	}
	if _, err := s.Prune(PruneOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	left, _ := os.ReadDir(filepath.Join(s.Root, "trash"))
	if len(left) != 7 || exists(filepath.Join(s.Root, "trash", "deleted-ABCDEFGHIJ23")) || exists(filepath.Join(s.Root, "trash", "new-ABCDEFGHIJ23")) {
		t.Errorf("left: %v", left)
	}
}

func TestPruneStampDoesNotFollowLinks(t *testing.T) {
	s := newStore(t, nil)
	makeUnit(t, s, DerivedData, "a", "", 0)
	mine := filepath.Join(filepath.Dir(s.Root), "mine")
	write(t, mine, "important")
	for _, p := range []string{"last-prune", "locks/last-prune"} {
		p = filepath.Join(s.Root, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(mine, p); err != nil {
			t.Fatal(err)
		}
	}
	before, _ := os.Stat(mine)
	if _, err := s.Prune(PruneOptions{Now: time.Now().Add(24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(mine)
	if data, _ := os.ReadFile(mine); string(data) != "important" || !after.ModTime().Equal(before.ModTime()) {
		t.Errorf("the target of the link changed: %q", data)
	}
}

func TestPruneLowDiskDeletesHostTools(t *testing.T) {
	s := newStore(t, nil)
	tools := makeUnit(t, s, HostTools, "a", "", 5*time.Hour)
	_, err := s.Prune(PruneOptions{Limits: config.Limits{MinFreeGB: 40}, Free: func(string) int64 { return 1 }})
	if err != nil || exists(tools.path) {
		t.Errorf("host tools stay on a full disk: %v", err)
	}
}

func TestDryRunReportsLockedFolders(t *testing.T) {
	s := newStore(t, nil)
	c := makeUnit(t, s, CAS, CASName, "", 0)
	l := makeUnit(t, s, Logs, "a", "", 30*24*time.Hour)
	for _, u := range []unit{c, l} {
		lock, err := s.LockShared(u.kind, u.name, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Release()
	}
	rep, err := s.Prune(PruneOptions{DryRun: true, Limits: config.Limits{MinFreeGB: 40, MaxIdleDays: 14}, Free: func(string) int64 { return 1 }})
	if err != nil || len(rep.Actions) != 0 || len(rep.Skipped) != 2 || rep.Skipped[0].Reason != string(refuseLocked) || rep.Skipped[0].HolderPID == 0 {
		t.Errorf("%+v, %v", rep, err)
	}
}

func TestPlan(t *testing.T) {
	now := time.Now()
	c := func(name string, gb, idleDays int64, orphan bool) candidate {
		return candidate{unit{path: name, bytes: gb * gib, lastUsed: now.Add(-time.Duration(idleDays) * 24 * time.Hour)}, orphan}
	}
	all := []candidate{c("new", 10, 1, false), c("old", 10, 5, false), c("orphan", 10, 0, true), c("idle", 10, 20, false)}
	for _, tc := range []struct {
		name                           string
		free, total, minFree, maxTotal int64
		maxIdleDays                    int
		want                           []string
	}{
		{"inside limits", 100, 40, 40, 200, 14, []string{"idle:idle"}},
		{"no limits", 0, 1000, 0, 0, 0, nil},
		{"low disk: orphan before old", 15, 40, 40, 0, 14, []string{"idle:idle", "orphan:low_disk", "old:low_disk"}},
		{"over size", 100, 40, 0, 15, 14, []string{"idle:idle", "orphan:over_size", "old:over_size"}},
	} {
		var got []string
		for _, d := range plan(all, tc.free*gib, tc.total*gib, tc.minFree*gib, tc.maxTotal*gib, time.Duration(tc.maxIdleDays)*24*time.Hour, now) {
			got = append(got, d.path+":"+d.reason)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestPlanOrphans(t *testing.T) {
	now := time.Now()
	c := func(name string, idle time.Duration, orphan bool) candidate {
		return candidate{unit{path: name, bytes: gib, lastUsed: now.Add(-idle)}, orphan}
	}
	all := []candidate{c("fresh", 23*time.Hour, true), c("gone", 25*time.Hour, true), c("in use", 25*time.Hour, false)}
	if got := plan(all, 0, 0, 0, 0, 14*24*time.Hour, now); len(got) != 1 || got[0].path != "gone" || got[0].reason != "orphaned" {
		t.Errorf("%+v", got)
	}
	if got := plan(all, 0, 0, 0, 0, 0, now); len(got) != 0 {
		t.Errorf("no limit for the idle time: %+v", got)
	}
}

func TestWorktreeGone(t *testing.T) {
	volumes := t.TempDir() // like /Volumes, but no disk is mounted here
	repos := t.TempDir()
	if err := os.Mkdir(filepath.Join(volumes, "unmounted"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, worktree, volumes string
		want                    bool
	}{
		{"unknown worktree", "", volumes, false},
		{"it exists", repos, volumes, false},
		{"deleted", filepath.Join(repos, "deleted"), volumes, true},
		{"deleted with its parent", filepath.Join(repos, "no", "deleted"), volumes, true},
		{"the disk is not connected", filepath.Join(volumes, "away", "repo"), volumes, false},
		{"the disk itself is the worktree", filepath.Join(volumes, "away"), volumes, false},
		{"an unmounted disk left its folder", filepath.Join(volumes, "unmounted", "repo"), volumes, false},
		{"deleted on a mounted disk", "/dev/no-such-worktree", "/", true}, // /dev is always a mount point
	} {
		if got := worktreeGone(tc.worktree, tc.volumes); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestPruneOrphans(t *testing.T) {
	s := newStore(t, nil)
	gone := filepath.Join(t.TempDir(), "deleted")
	old := makeUnit(t, s, DerivedData, "old", gone, 25*time.Hour)
	fresh := makeUnit(t, s, DerivedData, "fresh", gone, 23*time.Hour)
	unplugged := makeUnit(t, s, DerivedData, "unplugged", "/Volumes/no-such-disk/repo", 25*time.Hour)
	used := makeUnit(t, s, DerivedData, "used", gone, 25*time.Hour)
	// The build of a worktree that somebody just deleted still runs.
	holdInOtherProcess(t, s.lockFile(DerivedData, "used"))

	rep, err := s.Prune(PruneOptions{Limits: config.Limits{MaxIdleDays: 14}})
	if err != nil || len(rep.Actions) != 1 || rep.Actions[0].Path != old.path || rep.Actions[0].Reason != "orphaned" || exists(old.path) {
		t.Errorf("%+v, %v", rep, err)
	}
	for _, u := range []unit{fresh, unplugged, used} {
		if !exists(u.path) {
			t.Errorf("%s was deleted", u.name)
		}
	}
	if len(rep.Skipped) != 1 || rep.Skipped[0].Path != used.path || rep.Skipped[0].Reason != string(refuseLocked) {
		t.Errorf("skipped: %+v", rep.Skipped)
	}
}

func TestPrune(t *testing.T) {
	s := newStore(t, nil)
	old := makeUnit(t, s, DerivedData, "old", "", 30*24*time.Hour)
	fresh := makeUnit(t, s, DerivedData, "fresh", "", 0)
	orphan := makeUnit(t, s, DerivedData, "orphan", "/no/such/worktree", 0)
	oldTools := makeUnit(t, s, HostTools, "old", "", 30*24*time.Hour)
	oldLogs := makeUnit(t, s, Logs, "old", "", 30*24*time.Hour)
	compCache := makeUnit(t, s, CAS, CASName, "", 30*24*time.Hour)
	sibling := filepath.Join(s.Root, "dd", "sibling")
	write(t, filepath.Join(sibling, "file"), "x")
	long := time.Now().Add(-365 * 24 * time.Hour)
	_ = os.Chtimes(sibling, long, long)

	logs := makeUnit(t, s, Logs, "many", "", 0)
	for i := range keepLogs + 2 {
		p := filepath.Join(logs.path, fmt.Sprintf("%02d.log", i))
		write(t, p, "x")
		then := time.Now().Add(-time.Duration(i) * time.Minute)
		_ = os.Chtimes(p, then, then)
	}
	// Two killed processes left these behind.
	leftover := makeUnit(t, s, DerivedData, "leftover", "", 0)
	if err := os.Rename(leftover.path, s.trashPath(deletedPrefix)); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(s.Root, "trash", "deleted-foreign")
	write(t, filepath.Join(foreign, "file"), "x")

	opts := PruneOptions{Limits: config.Limits{MaxIdleDays: 14, MaxTotalGB: 200}, DryRun: true}
	rep, err := s.Prune(opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Actions) != 6 || rep.Actions[0].Removed || !exists(old.path) {
		t.Errorf("dry run: %+v", rep.Actions)
	}

	opts.DryRun = false
	if rep, err = s.Prune(opts); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{old.path, oldTools.path, oldLogs.path, filepath.Join(logs.path, "20.log"), filepath.Join(logs.path, "21.log")} {
		if exists(p) {
			t.Errorf("%s still exists", p)
		}
	}
	for _, p := range []string{fresh.path, orphan.path, compCache.path, sibling, foreign, filepath.Join(logs.path, "19.log")} {
		if !exists(p) {
			t.Errorf("%s was deleted", p)
		}
	}
	if len(rep.Actions) != 6 || !rep.Actions[0].Removed {
		t.Errorf("actions: %+v", rep.Actions)
	}

	// The next build does not scan again, except when the disk is almost full.
	old = makeUnit(t, s, DerivedData, "old", "", 30*24*time.Hour)
	if rep, _ = s.Prune(opts); len(rep.Actions) != 0 {
		t.Errorf("second prune: %+v", rep.Actions)
	}
	opts.Limits.MinFreeGB = 40
	opts.Free = func(string) int64 { return 1 }
	if rep, _ = s.Prune(opts); exists(old.path) || exists(orphan.path) || exists(compCache.path) || !exists(fresh.path) || len(rep.Warnings) != 1 {
		t.Errorf("low disk: %+v", rep)
	}
}

func TestOnlyOnePruneRuns(t *testing.T) {
	s := newStore(t, nil)
	old := makeUnit(t, s, DerivedData, "old", "", 30*24*time.Hour)
	holdInOtherProcess(t, filepath.Join(s.Root, "locks", "prune.lock"))
	rep, err := s.Prune(PruneOptions{Limits: config.Limits{MaxIdleDays: 14}})
	if err != nil || len(rep.Warnings) != 1 || !exists(old.path) {
		t.Errorf("prune = %+v, %v", rep, err)
	}
}

func TestSharedLocks(t *testing.T) {
	s := newStore(t, nil)
	a, err := s.LockShared(CAS, CASName, 0)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.LockShared(CAS, CASName, 0)
	if err != nil {
		t.Fatal(err)
	}
	a.Release()
	a.Release()
	if _, err := s.Lock(CAS, CASName, 0); err == nil {
		t.Error("exclusive lock while shared")
	}
	b.Release()
	c, err := s.Lock(CAS, CASName, 0)
	if err != nil {
		t.Fatal(err)
	}
	var e *model.Error
	if _, err := s.LockShared(CAS, CASName, 60*time.Millisecond); !errors.As(err, &e) || e.Code != model.CodeBusy {
		t.Errorf("err = %v", err)
	}
	c.Release()
}

func TestStatus(t *testing.T) {
	s := newStore(t, nil)
	makeUnit(t, s, DerivedData, "a", "/no/such/worktree", 49*time.Hour)
	makeUnit(t, s, CAS, CASName, "", 0)
	write(t, filepath.Join(s.Root, "dd", "theirs", "f"), "x")
	rep := s.Status(time.Now())
	if len(rep.DerivedData) != 2 || !rep.DerivedData[0].Orphaned || rep.DerivedData[0].IdleDays != 2 || rep.DerivedData[1].Owned {
		t.Errorf("derived data: %+v", rep.DerivedData)
	}
	if !rep.CAS.Owned || rep.CAS.Bytes == 0 {
		t.Errorf("cas: %+v", rep.CAS)
	}
}

// On a case-insensitive volume, two spellings of a user path are one folder and need one lock.
func TestUserPathLockIgnoresCase(t *testing.T) {
	dir := paths.AbsReal(t.TempDir())
	lockOf := func(name string) string {
		s := newStore(t, func(c *config.Settings) {
			c.CacheRoot, c.DerivedData = filepath.Join(dir, "cache"), filepath.Join(dir, name)
		})
		return s.lockFile(DerivedData, "unit")
	}
	if a, b := lockOf("Mine"), lockOf("mine"); a != b {
		t.Errorf("two locks for one folder: %s and %s", a, b)
	}
}

// A cleanup that somebody asked for must not end with an empty report because of one in the background.
func TestPruneWaits(t *testing.T) {
	s := newStore(t, nil)
	old := makeUnit(t, s, DerivedData, "old", "", 30*24*time.Hour).path
	opts := PruneOptions{Force: true, Limits: config.Limits{MaxIdleDays: 14}}
	pid := holdInOtherProcess(t, filepath.Join(s.Root, string(locks), "prune.lock"))

	opts.Wait = 100 * time.Millisecond
	var e *model.Error
	if _, err := s.Prune(opts); !errors.As(err, &e) || e.Code != model.CodeBusy || !exists(old) {
		t.Errorf("the other cleanup did not end: %v", err)
	}
	opts.Wait = time.Minute
	time.AfterFunc(200*time.Millisecond, func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if _, err := s.Prune(opts); err != nil || exists(old) {
		t.Errorf("the other cleanup ended: %v, old folder there: %v", err, exists(old))
	}
}

// oneCase reports whether the disk treats upper and lower case letters as equal, like most Macs.
func oneCase(t *testing.T) bool {
	t.Helper()
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a"), "")
	return exists(filepath.Join(dir, "A"))
}
