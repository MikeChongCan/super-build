package proc

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// `swift test` starts the test process in a process group of its own. A stopped run has to end it, also
// when it ignores SIGTERM, and also what it started. Other processes of the user stay.
func TestStoppedRunEndsProcessesOutsideItsGroup(t *testing.T) {
	other := exec.Command("sleep", "60")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Process.Kill(); _ = other.Wait() }()

	for name, trap := range map[string]string{"normal": "", "ignores SIGTERM": `trap "" TERM; `} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			// With `set -m` a background command gets its own group.
			script := `cd "$1"; set -m
sh -c '` + trap + `sleep 60 & echo $! > child; echo $$ > test.new; mv test.new test; while :; do sleep 0.1; done' >/dev/null 2>&1 &
while :; do sleep 0.1; done`
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			pid := func(file string) int {
				data, _ := os.ReadFile(filepath.Join(dir, file))
				n, _ := strconv.Atoi(strings.TrimSpace(string(data)))
				return n
			}
			groups := make(chan [2]int, 1)
			go func() {
				for deadline := time.Now().Add(10 * time.Second); pid("test") == 0 && time.Now().Before(deadline); {
					time.Sleep(10 * time.Millisecond)
				}
				g, _ := unix.Getpgid(pid("test"))
				groups <- [2]int{pid("test"), g}
				cancel()
			}()
			res, _ := Run(ctx, RunOptions{Name: "sh", Args: []string{"-c", script, "_", dir}, KillGrace: 300 * time.Millisecond})
			if g := <-groups; g[0] == 0 || g[0] != g[1] {
				t.Fatalf("the test process %d is in group %d, so this test shows nothing", g[0], g[1])
			}
			if !res.Canceled {
				t.Errorf("result %+v", res)
			}
			for _, file := range []string{"test", "child"} {
				if PIDAlive(pid(file)) {
					t.Errorf("%s (pid %d) goes on after the run was stopped", file, pid(file))
					_ = unix.Kill(pid(file), unix.SIGKILL)
				}
			}
		})
	}
	if !PIDAlive(other.Process.Pid) {
		t.Error("a process that does not belong to the build was ended")
	}
}
