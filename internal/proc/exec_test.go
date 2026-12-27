package proc

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MikeChongCan/super-build/internal/model"
)

func TestRunPassthroughExitCode(t *testing.T) {
	var buf bytes.Buffer
	sw := NewSyncWriter(&buf)
	res, err := Run(context.Background(), RunOptions{
		Name:   "sh",
		Args:   []string{"-c", "echo out1; echo err1 >&2; exit 65"},
		Stdout: sw,
		Stderr: sw,
	})
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if res.ExitCode != 65 {
		t.Fatalf("ExitCode = %d, want 65", res.ExitCode)
	}
	got := buf.String()
	if !strings.Contains(got, "out1") || !strings.Contains(got, "err1") {
		t.Fatalf("output missing expected lines: %q", got)
	}
}

func TestRunTimeoutKillsProcessGroup(t *testing.T) {
	tmp := t.TempDir()
	pidFile := filepath.Join(tmp, "child.pid")

	// Spawn a shell that spawns a background child ignoring nothing, then sleeps.
	script := `sleep 60 & echo $! > "$1"; sleep 60`
	res, err := Run(context.Background(), RunOptions{
		Name:      "sh",
		Args:      []string{"-c", script, "_", pidFile},
		Timeout:   200 * time.Millisecond,
		KillGrace: 200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if !res.TimedOut {
		t.Fatalf("expected TimedOut=true")
	}
	if res.ExitCode != model.ExitTimeout {
		t.Fatalf("ExitCode = %d, want %d", res.ExitCode, model.ExitTimeout)
	}

	if data, rerr := os.ReadFile(pidFile); rerr == nil {
		if childPID, perr := strconv.Atoi(strings.TrimSpace(string(data))); perr == nil && childPID > 0 {
			time.Sleep(100 * time.Millisecond)
			if PIDAlive(childPID) {
				t.Fatalf("child process %d survived process-group kill", childPID)
			}
		}
	}
}

func TestPIDAlive(t *testing.T) {
	if !PIDAlive(os.Getpid()) {
		t.Fatalf("current pid should be alive")
	}
	cmd := exec.Command("sh", "-c", "exit 0")
	if err := cmd.Run(); err != nil {
		t.Fatalf("run exited helper: %v", err)
	}
	if PIDAlive(cmd.Process.Pid) {
		t.Fatalf("exited pid %d should not be alive", cmd.Process.Pid)
	}
}

func TestRunWaitsForGrandchildIgnoringSIGTERMAndClosingStdout(t *testing.T) {
	// The direct child exits immediately on SIGTERM, while its
	// grandchild ignores SIGTERM and closes stdout/stderr. Run must wait out
	// the grace, escalate to SIGKILL on -pgid, and return only after the whole
	// process group is gone.
	for _, mode := range []string{"timeout", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			tmp := t.TempDir()
			pidFile := filepath.Join(tmp, "grandchild.pid")
			readyFile := filepath.Join(tmp, "ready")

			script := `
sh -c 'trap "" TERM; exec >/dev/null 2>&1; echo $$ > "$1"; touch "$2"; while :; do sleep 1; done' _ "$1" "$2" &
trap 'exit 0' TERM
while :; do sleep 1; done
`
			ctx := context.Background()
			var cancel context.CancelFunc
			if mode == "cancel" {
				ctx, cancel = context.WithCancel(ctx)
				defer cancel()
				go func() {
					deadline := time.Now().Add(5 * time.Second)
					for time.Now().Before(deadline) {
						if _, err := os.Stat(readyFile); err == nil {
							cancel()
							return
						}
						time.Sleep(15 * time.Millisecond)
					}
					cancel()
				}()
			}

			var out bytes.Buffer
			opts := RunOptions{
				Name:      "sh",
				Args:      []string{"-c", script, "_", pidFile, readyFile},
				Stdout:    NewSyncWriter(&out),
				Stderr:    NewSyncWriter(&out),
				KillGrace: 200 * time.Millisecond,
			}
			if mode == "timeout" {
				opts.Timeout = 3 * time.Second // the shells must have started, also on a very busy Mac
			}

			res, err := Run(ctx, opts)
			if mode == "timeout" {
				if err != nil {
					t.Fatalf("Run timeout error: %v", err)
				}
				if !res.TimedOut || res.ExitCode != model.ExitTimeout {
					t.Fatalf("expected timeout (124), got %+v", res)
				}
			} else {
				if !errors.Is(err, context.Canceled) || !res.Canceled {
					t.Fatalf("expected context.Canceled, got res=%+v err=%v", res, err)
				}
			}

			data, rerr := os.ReadFile(pidFile)
			if rerr != nil {
				t.Fatalf("grandchild pid file missing: %v", rerr)
			}
			gcPID, perr := strconv.Atoi(strings.TrimSpace(string(data)))
			if perr != nil || gcPID <= 0 {
				t.Fatalf("invalid grandchild pid %q: %v", string(data), perr)
			}
			// Must ALREADY be dead on return (no sleep needed).
			if PIDAlive(gcPID) {
				t.Fatalf("grandchild pid %d survived Run return in %s mode", gcPID, mode)
			}
		})
	}
}

type failingWriter struct {
	err error
}

func (f failingWriter) Write([]byte) (int, error) {
	return 0, f.err
}

func TestRunSurfacesCopyErrorAndStartFailure(t *testing.T) {
	wantErr := errors.New("disk full")
	res, err := Run(context.Background(), RunOptions{
		Name:   "sh",
		Args:   []string{"-c", "echo hello; exit 0"},
		Stdout: failingWriter{err: wantErr},
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("expected copy error %v, got %v", wantErr, err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("expected child real exit code 0 alongside copy error, got %d", res.ExitCode)
	}

	resStart, errStart := Run(context.Background(), RunOptions{
		Name: "/nonexistent/super-build-missing-bin",
	})
	if !resStart.StartFailed || resStart.ExitCode != model.ExitUsage {
		t.Fatalf("expected StartFailed with ExitUsage (2), got %+v", resStart)
	}
	var se *StartError
	if !errors.As(errStart, &se) {
		t.Fatalf("expected *StartError, got %T %v", errStart, errStart)
	}
}

func TestTerminateChildAndWaitNeverSIGKILLsAndLogs(t *testing.T) {
	if childWaitLogInterval != 30*time.Second {
		t.Fatalf("childWaitLogInterval = %s, want 30s", childWaitLogInterval)
	}

	var (
		signalCount atomic.Int32
		stderrMu    sync.Mutex
		stderrBuf   bytes.Buffer
	)
	stderrSnap := func() string {
		stderrMu.Lock()
		defer stderrMu.Unlock()
		return stderrBuf.String()
	}
	writer := writerFunc(func(p []byte) (int, error) {
		stderrMu.Lock()
		defer stderrMu.Unlock()
		return stderrBuf.Write(p)
	})

	waitCh := make(chan error, 1)
	wantErr := errors.New("child exited cleanly")
	resCh := make(chan error, 1)

	go func() {
		resCh <- terminateChildAndWaitWith(
			4242,
			40*time.Millisecond,
			func(pid int) error {
				if pid != 4242 {
					t.Errorf("unexpected pid %d", pid)
				}
				signalCount.Add(1)
				return nil
			},
			writer,
			waitCh,
		)
	}()

	wantLine := "super-build: waiting for CLI child 4242 to exit\n"
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Count(stderrSnap(), wantLine) >= 2 {
			break
		}
		select {
		case err := <-resCh:
			t.Fatalf("terminateChildAndWaitWith returned before child exited: %v", err)
		default:
			time.Sleep(10 * time.Millisecond)
		}
	}

	// Must remain blocked with no upper bound until waitCh yields.
	select {
	case err := <-resCh:
		t.Fatalf("terminateChildAndWaitWith returned prematurely: %v", err)
	case <-time.After(60 * time.Millisecond):
	}

	if got := signalCount.Load(); got != 1 {
		t.Fatalf("expected exactly 1 SIGTERM signal to child, got %d", got)
	}
	if got := strings.Count(stderrSnap(), wantLine); got < 2 {
		t.Fatalf("expected at least 2 waiting stderr lines, got %d:\n%s", got, stderrSnap())
	}

	waitCh <- wantErr
	select {
	case gotErr := <-resCh:
		if !errors.Is(gotErr, wantErr) {
			t.Fatalf("terminateChildAndWaitWith returned %v, want %v", gotErr, wantErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("terminateChildAndWaitWith did not return after child exited")
	}
}

func TestWaitForProcessGroupGoneWaitsWithoutUpperBoundAndLogs(t *testing.T) {
	if sigkillWaitLogInterval != 10*time.Second {
		t.Fatalf("sigkillWaitLogInterval = %s, want 10s", sigkillWaitLogInterval)
	}

	var (
		gone      atomic.Bool
		killCount atomic.Int32
		stderrMu  sync.Mutex
		stderrBuf bytes.Buffer
	)
	lockedStderr := NewSyncWriter(&stderrBuf)
	// Wrap writes under stderrMu too so the test can safely inspect stderrBuf while waiting.
	stderrSnap := func() string {
		stderrMu.Lock()
		defer stderrMu.Unlock()
		return stderrBuf.String()
	}
	writer := writerFunc(func(p []byte) (int, error) {
		stderrMu.Lock()
		defer stderrMu.Unlock()
		return lockedStderr.Write(p)
	})

	done := make(chan struct{})
	go func() {
		defer close(done)
		waitForProcessGroupGoneWith(
			4242,
			5*time.Millisecond,
			15*time.Millisecond,
			40*time.Millisecond,
			func(pgid int) bool {
				if pgid != 4242 {
					t.Errorf("unexpected pgid %d", pgid)
				}
				return gone.Load()
			},
			func(pgid int) error {
				if pgid != 4242 {
					t.Errorf("unexpected kill pgid %d", pgid)
				}
				killCount.Add(1)
				return nil
			},
			writer,
		)
	}()

	wantLine := "super-build: waiting for process group 4242 to exit\n"
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Count(stderrSnap(), wantLine) >= 2 && killCount.Load() >= 2 {
			break
		}
		select {
		case <-done:
			t.Fatalf("waitForProcessGroupGoneWith returned while process group still existed")
		default:
			time.Sleep(10 * time.Millisecond)
		}
	}

	// Must still be blocked until checkGone flips to true.
	select {
	case <-done:
		t.Fatalf("waitForProcessGroupGoneWith returned prematurely before ESRCH")
	case <-time.After(50 * time.Millisecond):
	}

	if got := strings.Count(stderrSnap(), wantLine); got < 2 {
		t.Fatalf("expected at least 2 waiting stderr lines, got %d:\n%s", got, stderrSnap())
	}
	if killCount.Load() < 2 {
		t.Fatalf("expected SIGKILL re-issue calls >= 2, got %d", killCount.Load())
	}

	gone.Store(true)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("waitForProcessGroupGoneWith did not return after process group exited")
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestTimeoutResumesStoppedGroup(t *testing.T) {
	var out bytes.Buffer
	res, err := Run(context.Background(), RunOptions{
		Name: "sh", Args: []string{"-c", `trap 'echo stopped; exit' TERM; kill -STOP $$`},
		Stdout: &out, Timeout: 500 * time.Millisecond, KillGrace: time.Second,
	})
	if err != nil || !res.TimedOut || out.String() != "stopped\n" {
		t.Fatalf("stopped process did not handle TERM: %+v, %v, stdout %q", res, err, out.String())
	}
}
