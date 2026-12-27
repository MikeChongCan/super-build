package proc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/MikeChongCan/super-build/internal/model"
)

const (
	DefaultKillGrace       = 20 * time.Second
	groupPollInterval      = 25 * time.Millisecond
	sigkillReissueWait     = 100 * time.Millisecond
	sigkillWaitLogInterval = 10 * time.Second
	childWaitLogInterval   = 30 * time.Second
)

// EffectiveDefaultKillGrace returns DefaultKillGrace unless overridden via
// SUPER_BUILD_KILL_GRACE_MS (used in fast end-to-end tests).
func EffectiveDefaultKillGrace() time.Duration {
	if raw := os.Getenv("SUPER_BUILD_KILL_GRACE_MS"); raw != "" {
		if ms, err := strconv.Atoi(raw); err == nil && ms > 0 {
			return time.Duration(ms) * time.Millisecond
		}
	}
	return DefaultKillGrace
}

// StartError indicates a subprocess failed before starting (e.g., ENOENT, bad DEVELOPER_DIR).
type StartError struct {
	Name string
	Err  error
}

func (e *StartError) Error() string {
	return fmt.Sprintf("start %s: %v", e.Name, e.Err)
}

func (e *StartError) Unwrap() error {
	return e.Err
}

// SyncWriter serializes concurrent writes to an underlying io.Writer so stdout
// and stderr pipes can safely share one raw log file.
type SyncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func NewSyncWriter(w io.Writer) *SyncWriter {
	return &SyncWriter{w: w}
}

func (s *SyncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// LogTeeWriter serializes writes to primary (the raw log) and secondary (the
// parser pipe). On a primary write error it records the first error, continues
// forwarding every byte to secondary, and returns len(p), nil so os/exec never
// breaks the child's stdout/stderr pipes and preserves the child's real exit code.
type LogTeeWriter struct {
	mu        sync.Mutex
	primary   io.Writer
	secondary io.Writer
	writeErr  error
}

func NewLogTeeWriter(primary, secondary io.Writer) *LogTeeWriter {
	return &LogTeeWriter{primary: primary, secondary: secondary}
}

func (w *LogTeeWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.primary != nil && w.writeErr == nil {
		n, err := w.primary.Write(p)
		if err != nil {
			w.writeErr = err
		} else if n < len(p) {
			w.writeErr = io.ErrShortWrite
		}
	}
	if w.secondary != nil {
		_, _ = w.secondary.Write(p)
	}
	return len(p), nil
}

// Err returns the first raw-log write error, if any.
func (w *LogTeeWriter) Err() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writeErr
}

type RunOptions struct {
	Name           string
	Args           []string
	Dir            string
	Env            []string
	Stdin          io.Reader
	Stdout         io.Writer
	Stderr         io.Writer
	Timeout        time.Duration
	KillGrace      time.Duration
	ForwardSignals <-chan os.Signal
	// SignalChildOnly sends SIGTERM only to the direct child PID (not -pgid)
	// and waits without an upper bound for the child to exit (logging to stderr
	// every 30s), never sending SIGKILL. The CLI child owns teardown of its own
	// build process groups and releases locks before exiting.
	SignalChildOnly bool
}

type RunResult struct {
	ExitCode    int
	Signal      syscall.Signal
	TimedOut    bool
	Canceled    bool
	StartFailed bool
	Duration    time.Duration
}

// Run executes a command in its own process group so signals and timeouts
// terminate the process tree (SIGTERM -> KillGrace -> SIGKILL) and wait
// for full exit before returning.
func Run(ctx context.Context, opts RunOptions) (RunResult, error) {
	start := time.Now()
	grace := opts.KillGrace
	if grace <= 0 {
		grace = EffectiveDefaultKillGrace()
	}

	cmd := exec.Command(opts.Name, opts.Args...)
	cmd.Dir = opts.Dir
	if len(opts.Env) > 0 {
		cmd.Env = opts.Env
	}
	cmd.Stdin = opts.Stdin
	cmd.Stdout = opts.Stdout
	cmd.Stderr = opts.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// A background group stops on a terminal read. Only lend the child a
	// terminal we already control, including across the slot helper's exec.
	if in, ok := opts.Stdin.(*os.File); ok {
		fd := int(in.Fd())
		if group, err := unix.IoctlGetInt(fd, unix.TIOCGPGRP); err == nil && group == unix.Getpgrp() {
			cmd.SysProcAttr.Foreground = true
			cmd.SysProcAttr.Ctty = fd
			defer restoreForeground(fd, group)
		}
	}

	if err := cmd.Start(); err != nil {
		return RunResult{
			ExitCode:    model.ExitUsage,
			StartFailed: true,
			Duration:    time.Since(start),
		}, &StartError{Name: opts.Name, Err: err}
	}

	pid := cmd.Process.Pid
	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	var timerCh <-chan time.Time
	var timer *time.Timer
	if opts.Timeout > 0 {
		timer = time.NewTimer(opts.Timeout)
		defer timer.Stop()
		timerCh = timer.C
	}

	terminate := func() error {
		if opts.SignalChildOnly {
			return TerminateChildAndWait(pid, waitCh)
		}
		return terminateGroupAndWait(pid, grace, waitCh)
	}

	var (
		waitErr  error
		timedOut bool
		canceled bool
	)

	for {
		select {
		case sig := <-opts.ForwardSignals:
			_ = unix.Kill(-pid, sig.(syscall.Signal))
			continue
		case waitErr = <-waitCh:
		case <-timerCh:
			timedOut = true
			waitErr = terminate()
		case <-ctx.Done():
			timedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)
			canceled = !timedOut
			waitErr = terminate()
		}
		break
	}

	res := RunResult{
		Duration: time.Since(start),
		Signal:   signalFromErr(waitErr),
		TimedOut: timedOut,
		Canceled: canceled,
	}

	if timedOut {
		res.ExitCode = model.ExitTimeout
		return res, nil
	}
	if canceled {
		res.ExitCode = exitCodeFromErr(waitErr, 130)
		return res, ctx.Err()
	}
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			res.ExitCode = exitCodeFromErr(waitErr, 0)
			return res, nil
		}
		// Non-ExitError from cmd.Wait (e.g., stdout/stderr copy write failure):
		// preserve child exit code 0 and return the copy error to the caller.
		res.ExitCode = 0
		return res, waitErr
	}
	res.ExitCode = 0
	return res, nil
}

func restoreForeground(fd, group int) {
	// We are now in the background. Without this the kernel can stop us
	// while we are taking the terminal back.
	if !signal.Ignored(syscall.SIGTTOU) {
		signal.Ignore(syscall.SIGTTOU)
		defer signal.Reset(syscall.SIGTTOU)
	}
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPGRP, group); err != nil {
		fmt.Fprintf(os.Stderr, "super-build: restore terminal foreground: %v\n", err)
	}
}

func processGroupGone(pgid int) bool {
	if pgid <= 0 {
		return true
	}
	return errors.Is(unix.Kill(-pgid, 0), unix.ESRCH)
}

func waitForProcessGroupGone(pgid int, outside *strays) {
	waitForProcessGroupGoneWith(
		pgid,
		groupPollInterval,
		sigkillReissueWait,
		sigkillWaitLogInterval,
		func(g int) bool {
			outside.look()
			return processGroupGone(g) && len(outside.known) == 0
		},
		func(g int) error {
			outside.kill()
			return unix.Kill(-g, unix.SIGKILL)
		},
		os.Stderr,
	)
}

func waitForProcessGroupGoneWith(
	pgid int,
	pollInterval, reissueWait, logInterval time.Duration,
	checkGone func(int) bool,
	killGroup func(int) error,
	stderr io.Writer,
) {
	if pgid <= 0 || checkGone(pgid) {
		return
	}
	now := time.Now()
	lastKill := now
	lastLog := now
	for {
		if checkGone(pgid) {
			return
		}
		now = time.Now()
		if reissueWait > 0 && now.Sub(lastKill) >= reissueWait {
			_ = killGroup(pgid)
			lastKill = now
		}
		if logInterval > 0 && now.Sub(lastLog) >= logInterval {
			if stderr != nil {
				fmt.Fprintf(stderr, "super-build: waiting for process group %d to exit\n", pgid)
			}
			lastLog = now
		}
		time.Sleep(pollInterval)
	}
}

// terminateGroupAndWait sends SIGTERM to -pgid, waits until both the direct
// child is reaped and kill(-pgid, 0) == ESRCH, escalates to SIGKILL after
// grace, and waits until the entire group is gone before returning. The
// processes that the group started outside of it (see strays) get the same.
func terminateGroupAndWait(pgid int, grace time.Duration, waitCh <-chan error) error {
	outside := &strays{group: pgid}
	stopNew := func() {
		for _, pid := range outside.look() {
			_ = unix.Kill(pid, unix.SIGTERM)
		}
	}
	stopNew()
	_ = unix.Kill(-pgid, unix.SIGTERM)
	deadline := time.Now().Add(grace)
	var waitErr error
	reaped := false

	reapIfReady := func() {
		if reaped {
			return
		}
		select {
		case waitErr = <-waitCh:
			reaped = true
		default:
		}
	}

	for {
		reapIfReady()
		stopNew()
		if reaped && processGroupGone(pgid) && len(outside.known) == 0 {
			return waitErr
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			break
		}
		step := groupPollInterval
		if rem < step {
			step = rem
		}
		if !reaped {
			t := time.NewTimer(step)
			select {
			case waitErr = <-waitCh:
				t.Stop()
				reaped = true
			case <-t.C:
			}
		} else {
			time.Sleep(step)
		}
	}

	outside.kill()
	_ = unix.Kill(-pgid, unix.SIGKILL)
	if !reaped {
		waitErr = <-waitCh
		reaped = true
	}
	waitForProcessGroupGone(pgid, outside)
	return waitErr
}

// TerminateChildAndWait sends SIGTERM only to pid (not -pgid) and waits without
// an upper bound for the child to exit, logging one stderr line every 30s while
// waiting. It never sends SIGKILL so the CLI child always finishes tearing down
// its build process group and releasing locks before exiting.
func TerminateChildAndWait(pid int, waitCh <-chan error) error {
	return terminateChildAndWaitWith(
		pid,
		childWaitLogInterval,
		func(p int) error { return unix.Kill(p, unix.SIGTERM) },
		os.Stderr,
		waitCh,
	)
}

func terminateChildAndWaitWith(
	pid int,
	logInterval time.Duration,
	signalChild func(int) error,
	stderr io.Writer,
	waitCh <-chan error,
) error {
	if signalChild != nil && pid > 0 {
		_ = signalChild(pid)
	}
	if logInterval <= 0 {
		return <-waitCh
	}
	ticker := time.NewTicker(logInterval)
	defer ticker.Stop()
	for {
		select {
		case err := <-waitCh:
			return err
		case <-ticker.C:
			if stderr != nil {
				fmt.Fprintf(stderr, "super-build: waiting for CLI child %d to exit\n", pid)
			}
		}
	}
}

// TerminatePID sends SIGTERM to pid, waits up to grace, and escalates to SIGKILL.
func TerminatePID(pid int, grace time.Duration) error {
	if pid <= 0 {
		return nil
	}
	if grace <= 0 {
		grace = 5 * time.Second
	}
	if err := unix.Kill(pid, unix.SIGTERM); err != nil && !errors.Is(err, unix.ESRCH) {
		return err
	}
	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		if !PIDAlive(pid) {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := unix.Kill(pid, unix.SIGKILL); err != nil && !errors.Is(err, unix.ESRCH) {
		return err
	}
	killDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(killDeadline) {
		if !PIDAlive(pid) {
			return nil
		}
		time.Sleep(groupPollInterval)
	}
	return nil
}

func exitCodeFromErr(err error, fallback int) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok {
			if ws.Signaled() {
				return 128 + int(ws.Signal())
			}
			return ws.ExitStatus()
		}
		return exitErr.ExitCode()
	}
	return fallback
}

func signalFromErr(err error) syscall.Signal {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return ws.Signal()
		}
	}
	return 0
}

// PIDAlive returns true if a process with the given PID exists (including EPERM).
func PIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := unix.Kill(pid, 0)
	return err == nil || errors.Is(err, unix.EPERM)
}

// WithSignalContext returns a context cancelled on SIGINT or SIGTERM so
// callers can cleanly shut down child process groups before releasing locks.
func WithSignalContext(parent context.Context) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
}
