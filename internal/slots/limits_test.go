package slots

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MikeChongCan/super-build/internal/paths"
)

func TestObservation(t *testing.T) {
	now := time.Now()
	var window observation
	running := []record{{Repository: "a", Since: now.Add(-90 * time.Second)}}
	for i := 0; i <= 20; i++ {
		if window.ready(now, true, running) != (i == 20) {
			t.Fatalf("poll %d", i)
		}
		now = now.Add(pollInterval)
	}
	for _, tc := range []struct {
		idle    bool
		running []record
	}{
		{false, running},
		{true, []record{{Repository: "b", Since: now.Add(-90*time.Second + time.Millisecond)}}},
		{true, []record{{Repository: "b"}}},
		{true, []record{{Since: now.Add(-time.Hour)}}},
	} {
		window = observation{since: now.Add(-time.Minute), last: now.Add(-pollInterval)}
		if window.ready(now, tc.idle, tc.running) || window.ready(now.Add(pollInterval), true, running) {
			t.Fatal("interrupted window accepted")
		}
	}
	window = observation{since: now.Add(-time.Minute), last: now.Add(-5 * time.Second)}
	if window.ready(now, true, running) {
		t.Fatal("stalled process counted missing samples")
	}
}

func TestRepository(t *testing.T) {
	root := paths.AbsReal(t.TempDir())
	main, linked, clone := filepath.Join(root, "main"), filepath.Join(root, "linked"), filepath.Join(root, "clone")
	git := filepath.Join(main, ".git")
	write(t, filepath.Join(git, "worktrees", "linked", "commondir"), "../..\n")
	write(t, filepath.Join(linked, ".git"), "gitdir: ../main/.git/worktrees/linked\n")
	write(t, filepath.Join(clone, ".git", "HEAD"), "")
	if repository(main) != git || repository(linked) != git || repository(clone) == git {
		t.Fatal("wrong worktree grouping")
	}
	old := []record{{Project: linked}}
	identifyLegacy(old)
	queue := []record{{Repository: git}, {Repository: repository(clone)}}
	if got := decide(old, queue, Limits{Max: 2, MaxPerProject: 1}, false); got[0] != waitProject || got[1] != startNow {
		t.Fatalf("old worktree did not count: %q", got)
	}
	if got := decide(old, queue, Limits{Max: 1, ExtraBuilds: 1}, true); got[0] != waitCapacity {
		t.Fatal("old holder allowed extra capacity")
	}
	write(t, filepath.Join(linked, ".git"), "gitdir: missing\n")
	if repository(linked) != linked {
		t.Fatal("missing gitdir did not fall back to worktree")
	}
}

// The parent holds a real ticket behind the CI job. Keep it waiting so
// the CI job has time to report the reason and read the new setting.
func TestProjectLimitReload(t *testing.T) {
	m := newMac(t)
	m.vars = append(m.vars, "SUPER_BUILD_MAX_PARALLEL=2")
	config := filepath.Join(m.tmp, ".config", "super-build", "config.toml")
	write(t, config, "[builds]\nmax_per_project = 1\n")
	m.start("a").builds()
	f, err := claim(m.dir, waitingFiles, record{Repository: "other", Project: "other", Since: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b := m.slot("a", "echo started", "CI=1")
	b.waits()
	if !strings.Contains(b.stderr.String(), "project limit") {
		t.Fatalf("stderr: %s", b.stderr.String())
	}
	write(t, config, "[builds]\nmax_per_project = 0\n")
	m.until("CI starts after reload", func() bool { return b.stdout.String() == "started\n" })
	if err := b.cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}

func TestWorktreeCompetition(t *testing.T) {
	t.Run("ordinary", func(t *testing.T) { worktreeCompetition(t, false) })
	t.Run("release", func(t *testing.T) { worktreeCompetition(t, true) })
}

func worktreeCompetition(t *testing.T, release bool) {
	m := newMac(t)
	m.vars = append(m.vars, "SUPER_BUILD_MAX_PARALLEL=2", "SUPER_BUILD_MAX_PER_PROJECT=1")
	for _, name := range []string{"main", "linked"} {
		dir := m.path("common", filepath.Join("worktrees", name))
		write(t, filepath.Join(dir, "commondir"), "../..\n")
		write(t, m.path(name, ".git"), "gitdir: "+dir+"\n")
	}
	m.start("main").builds()
	m.start("busy").builds()
	args := []string{"CI=1"}
	if release {
		args = append(args, "SUPER_BUILD_NO_PROJECT_LIMIT=true")
	}
	linked := m.start("linked", args...)
	linked.waits()
	other := m.start("other")
	other.waits()
	if s := m.status(); len(s.Waiting) != 2 || s.Waiting[0].Project != "linked" || s.Waiting[0].NoProjectLimit != release {
		t.Fatalf("waiting: %+v", s)
	}
	m.let("busy")
	if release {
		linked.builds()
		if s := m.status(); len(s.Waiting) != 1 || s.Waiting[0].Project != "other" || len(s.Running) != 2 || !s.Running[1].NoProjectLimit {
			t.Fatalf("release: %+v", s)
		}
		m.let("linked")
		other.builds()
		return
	}
	other.builds()
	if m.order() != "main busy other" {
		t.Fatalf("order %s", m.order())
	}
	m.let("other")
	linked.builds()
}

func TestExtraWithRunningProcess(t *testing.T) {
	t.Run("ordinary", func(t *testing.T) { extraWithRunningProcess(t, false) })
	t.Run("no extra", func(t *testing.T) { extraWithRunningProcess(t, true) })
}

func extraWithRunningProcess(t *testing.T, noExtra bool) {
	m := newMac(t)
	var args []string
	if noExtra {
		args = append(args, "SUPER_BUILD_NO_EXTRA=true")
	}
	m.start("a", args...).builds()
	if s := m.status(); len(s.Running) != 1 || s.Running[0].NoExtra != noExtra {
		t.Fatalf("running: %+v", s)
	}
	// Age the real holder's record without a 90-second sleep. The holder
	// does not rewrite it after starting the command.
	holders, err := read(m.dir, slotFiles)
	if err != nil || len(holders) != 1 {
		t.Fatalf("holders %v, %v", holders, err)
	}
	r := holders[0]
	f, err := os.OpenFile(filepath.Join(m.dir, "slot-1"), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	r.Since = time.Now().Add(-2 * time.Minute)
	if err := save(f, r); err != nil {
		t.Fatal(err)
	}
	f.Close()
	l := line{Options: Options{Dir: m.dir, Limits: Limits{Max: 1, ExtraBuilds: 1}}, own: record{Repository: "b", Project: "b", Since: time.Now(), pid: os.Getpid()}}
	defer l.leave()
	if slot, err := l.try(context.Background(), true); err != nil || slot != nil {
		t.Fatalf("started on first sample: %v %v", slot, err)
	}
	l.room.since = time.Now().Add(-10 * time.Second)
	slot, err := l.try(context.Background(), true)
	if noExtra {
		if err != nil || slot != nil {
			t.Fatalf("extra beside protected build: %v %v", slot, err)
		}
		l.Max = 2
		slot, err = l.try(context.Background(), true)
	}
	if err != nil || slot == nil {
		t.Fatalf("no slot: %v", err)
	}
	defer slot.Release()
	l.leave()
	if s := m.status(); len(s.Running) != 2 {
		t.Fatalf("status %+v", s)
	}
}
