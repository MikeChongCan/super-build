package device

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
	"howett.net/plist"

	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/proc"
	"github.com/MikeChongCan/super-build/internal/xcode"
)

// Launch dispatches app launch and log capture for macos, ios-simulator, or ios-device.
func Launch(ctx context.Context, req xcode.LaunchRequest) (*model.RunInfo, error) {
	switch req.Platform {
	case config.PlatformIOSSimulator:
		return LaunchIOSSimulator(ctx, req)
	case config.PlatformIOSDevice:
		return LaunchIOSDevice(ctx, req)
	default:
		return LaunchMacOS(ctx, req)
	}
}

// ReadBundleID extracts CFBundleIdentifier from a macOS or iOS .app bundle.
func ReadBundleID(appPath string) string {
	candidates := []string{
		filepath.Join(appPath, "Contents", "Info.plist"),
		filepath.Join(appPath, "Info.plist"),
	}
	for _, p := range candidates {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var doc struct {
			BundleID string `plist:"CFBundleIdentifier"`
		}
		if _, err := plist.Unmarshal(data, &doc); err == nil && doc.BundleID != "" {
			return doc.BundleID
		}
	}
	return ""
}

// BuildOpenCommand returns the `open` command that starts the app. LaunchServices starts the app
// then, so the app has its own privacy permissions and not those of the agent's terminal.
func BuildOpenCommand(req xcode.LaunchRequest) []string {
	args := []string{"open", "-n"}
	keys := make([]string, 0, len(req.Env))
	for k := range req.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		args = append(args, "--env", k+"="+req.Env[k])
	}
	args = append(args, req.AppPath)
	if len(req.Args) > 0 {
		args = append(args, "--args")
		args = append(args, req.Args...)
	}
	return args
}

// LaunchMacOS launches the built .app via `open -n --env ...`, finds its PID
// with `pgrep -n -f <app>/Contents/MacOS/`, and streams unified logs for
// req.LogDurationSec seconds into req.LogFilePath.
func LaunchMacOS(ctx context.Context, req xcode.LaunchRequest) (*model.RunInfo, error) {
	openArgv := BuildOpenCommand(req)
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, openArgv[0], openArgv[1:]...)
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("launch macOS app via open: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}

	bundleID := ReadBundleID(req.AppPath)
	pattern := filepath.Join(req.AppPath, "Contents", "MacOS") + "/"
	pid := waitForPIDByPattern(ctx, pattern, 3*time.Second)

	info := &model.RunInfo{
		PID:      pid,
		BundleID: bundleID,
	}

	if pid > 0 && req.LogDurationSec > 0 {
		logArgs := []string{"stream", "--process", strconv.Itoa(pid), "--style", "compact"}
		if req.LogPredicate != "" {
			logArgs = append(logArgs, "--predicate", req.LogPredicate)
		}
		tail, _, _ := captureLogStream(ctx, "/usr/bin/log", logArgs, nil, time.Duration(req.LogDurationSec)*time.Second, req.LogFilePath)
		info.LogTail = tail
	}

	if req.StopAfter && pid > 0 {
		_ = proc.TerminatePID(pid, 5*time.Second)
		info.Stopped = true
	}

	return info, nil
}

func waitForPIDByPattern(ctx context.Context, pattern string, timeout time.Duration) int {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return 0
		}
		out, err := exec.CommandContext(ctx, "pgrep", "-n", "-f", pattern).Output()
		if err == nil {
			if pid, perr := strconv.Atoi(strings.TrimSpace(string(out))); perr == nil && pid > 0 {
				return pid
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return 0
}

// maxLogTail is the number of app log lines in the result. The raw log has all of them.
const maxLogTail = 40

func captureLogStream(ctx context.Context, bin string, args []string, env []string, dur time.Duration, logFilePath string) ([]string, proc.RunResult, error) {
	if dur <= 0 {
		return nil, proc.RunResult{}, nil
	}
	if dur > 120*time.Second {
		dur = 120 * time.Second
	}

	var logFile *os.File
	if logFilePath != "" {
		if f, err := os.OpenFile(logFilePath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
			logFile = f
			defer logFile.Close()
		}
	}

	var buf bytes.Buffer
	w := proc.NewSyncWriter(&buf)
	outWriter := w
	if logFile != nil {
		outWriter = proc.NewSyncWriter(&appendWriter{file: logFile, mem: &buf})
	}

	// Pass parent ctx directly and use RunOptions.Timeout for the capture
	// deadline so TimedOut vs parent Canceled never race.
	runRes, runErr := proc.Run(ctx, proc.RunOptions{
		Name:      bin,
		Args:      args,
		Env:       env,
		Stdout:    outWriter,
		Stderr:    outWriter,
		Timeout:   dur,
		KillGrace: 2 * time.Second,
	})

	var lines []string
	scanner := bufio.NewScanner(&buf)
	scanner.Buffer(make([]byte, 32*1024), 1024*1024)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	if len(lines) > maxLogTail {
		lines = lines[len(lines)-maxLogTail:]
	}
	return lines, runRes, runErr
}

type appendWriter struct {
	file *os.File
	mem  *bytes.Buffer
}

func (a *appendWriter) Write(p []byte) (int, error) {
	if a.file != nil {
		_, _ = a.file.Write(p)
	}
	return a.mem.Write(p)
}

type stopHooks struct {
	lookupBundle func(ctx context.Context, bundleID string) ([]int, error)
	quitBundle   func(ctx context.Context, bundleID string)
	signalPID    func(pid int, sig unix.Signal) error
	pidAlive     func(pid int) bool
	quitWait     time.Duration
	termGrace    time.Duration
	killWait     time.Duration
}

func defaultStopHooks() stopHooks {
	return stopHooks{
		lookupBundle: queryBundlePIDs,
		quitBundle: func(ctx context.Context, bundleID string) {
			escaped := escapeAppleScriptString(bundleID)
			_ = exec.CommandContext(ctx, "osascript", "-e", fmt.Sprintf(`tell application id "%s" to quit`, escaped)).Run()
		},
		signalPID: unix.Kill,
		pidAlive:  proc.PIDAlive,
		quitWait:  300 * time.Millisecond,
		termGrace: 5 * time.Second,
		killWait:  2 * time.Second,
	}
}

// StopApp terminates a launched app by PID and/or exact bundle identifier.
// Never uses `pgrep -f` on bundle IDs, never signals this process or any
// of its ancestor processes, and when bundleID is set, signals only PIDs that
// match bundleID in a fresh lookup right before each signal.
func StopApp(ctx context.Context, pid int, bundleID string) (*model.StopReport, error) {
	return stopAppWith(ctx, pid, bundleID, defaultStopHooks())
}

func stopAppWith(ctx context.Context, pid int, bundleID string, hooks stopHooks) (*model.StopReport, error) {
	if pid <= 0 && bundleID == "" {
		return nil, model.Errorf(model.CodeUsage, "app stop needs --pid or --bundle-id")
	}

	protected := ownAndAncestorPIDs(os.Getpid())
	rep := &model.StopReport{BundleID: bundleID}
	seen := make(map[int]struct{})

	if bundleID != "" {
		initialRaw, err := hooks.lookupBundle(ctx, bundleID)
		if err != nil {
			return nil, err
		}
		initialPIDs := filterUnprotectedPIDs(initialRaw, protected)

		hooks.quitBundle(ctx, bundleID)

		if len(initialPIDs) > 0 {
			deadline := time.Now().Add(hooks.quitWait)
			for time.Now().Before(deadline) {
				anyAlive := false
				for _, p := range initialPIDs {
					if hooks.pidAlive(p) {
						anyAlive = true
						break
					}
				}
				if !anyAlive {
					break
				}
				time.Sleep(25 * time.Millisecond)
			}
		} else if hooks.quitWait > 0 {
			time.Sleep(hooks.quitWait)
		}

		remainingRaw, err := hooks.lookupBundle(ctx, bundleID)
		if err != nil {
			return nil, err
		}
		remainingPIDs := filterUnprotectedPIDs(remainingRaw, protected)
		remainingSet := make(map[int]struct{}, len(remainingPIDs))
		for _, p := range remainingPIDs {
			remainingSet[p] = struct{}{}
		}

		// Record processes that exited cleanly via the AppleEvent quit. Never
		// signal a PID absent from the current lookup (it may have been recycled).
		for _, p := range initialPIDs {
			if _, stillListed := remainingSet[p]; stillListed {
				continue
			}
			if hooks.pidAlive(p) {
				continue
			}
			if _, dup := seen[p]; !dup {
				seen[p] = struct{}{}
				rep.PIDs = append(rep.PIDs, p)
				rep.Stopped++
			}
		}

		// When bundleID is provided, signal ONLY PIDs verified against a fresh
		// bundle lookup right before each signal (including if --pid was also given).
		for _, p := range remainingPIDs {
			if _, dup := seen[p]; dup {
				continue
			}
			stopped, err := terminateBundleVerifiedPID(ctx, p, bundleID, protected, hooks)
			if err != nil {
				return nil, err
			}
			if stopped {
				seen[p] = struct{}{}
				rep.PIDs = append(rep.PIDs, p)
				rep.Stopped++
			}
		}
		return rep, nil
	}

	if pid > 0 {
		if _, isProtected := protected[pid]; !isProtected {
			rep.PIDs = append(rep.PIDs, pid)
			if hooks.pidAlive(pid) {
				if err := terminateUncheckedPID(pid, hooks); err == nil {
					rep.Stopped++
				}
			}
		}
	}
	return rep, nil
}

func isPIDInCurrentBundle(ctx context.Context, pid int, bundleID string, protected map[int]struct{}, hooks stopHooks) (bool, error) {
	raw, err := hooks.lookupBundle(ctx, bundleID)
	if err != nil {
		return false, err
	}
	for _, p := range filterUnprotectedPIDs(raw, protected) {
		if p == pid {
			return true, nil
		}
	}
	return false, nil
}

func terminateBundleVerifiedPID(ctx context.Context, pid int, bundleID string, protected map[int]struct{}, hooks stopHooks) (bool, error) {
	matched, err := isPIDInCurrentBundle(ctx, pid, bundleID, protected, hooks)
	if err != nil {
		return false, err
	}
	if !matched {
		return false, nil
	}

	if err := hooks.signalPID(pid, unix.SIGTERM); err != nil {
		if errors.Is(err, unix.ESRCH) {
			return true, nil
		}
		return false, err
	}

	deadline := time.Now().Add(hooks.termGrace)
	for time.Now().Before(deadline) {
		if !hooks.pidAlive(pid) {
			return true, nil
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !hooks.pidAlive(pid) {
		return true, nil
	}

	// Re-verify right before SIGKILL so a recycled PID is never killed.
	matched, err = isPIDInCurrentBundle(ctx, pid, bundleID, protected, hooks)
	if err != nil {
		return false, err
	}
	if !matched {
		return false, nil
	}

	if err := hooks.signalPID(pid, unix.SIGKILL); err != nil {
		if errors.Is(err, unix.ESRCH) {
			return true, nil
		}
		return false, err
	}

	killDeadline := time.Now().Add(hooks.killWait)
	for time.Now().Before(killDeadline) {
		if !hooks.pidAlive(pid) {
			return true, nil
		}
		time.Sleep(25 * time.Millisecond)
	}
	return !hooks.pidAlive(pid), nil
}

func terminateUncheckedPID(pid int, hooks stopHooks) error {
	if err := hooks.signalPID(pid, unix.SIGTERM); err != nil && !errors.Is(err, unix.ESRCH) {
		return err
	}
	deadline := time.Now().Add(hooks.termGrace)
	for time.Now().Before(deadline) {
		if !hooks.pidAlive(pid) {
			return nil
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !hooks.pidAlive(pid) {
		return nil
	}
	if err := hooks.signalPID(pid, unix.SIGKILL); err != nil && !errors.Is(err, unix.ESRCH) {
		return err
	}
	killDeadline := time.Now().Add(hooks.killWait)
	for time.Now().Before(killDeadline) {
		if !hooks.pidAlive(pid) {
			return nil
		}
		time.Sleep(25 * time.Millisecond)
	}
	return nil
}

func escapeAppleScriptString(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", "")
	return s
}

func queryBundlePIDs(ctx context.Context, bundleID string) ([]int, error) {
	escaped := escapeAppleScriptString(bundleID)
	script := fmt.Sprintf(`tell application "System Events" to get unix id of every process whose bundle identifier is "%s"`, escaped)
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "osascript", "-e", script)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail != "" {
			return nil, fmt.Errorf("app stop: System Events lookup for %q failed: %w (%s)", bundleID, err, detail)
		}
		return nil, fmt.Errorf("app stop: System Events lookup for %q failed: %w", bundleID, err)
	}
	return parseAppleScriptPIDList(stdout.String()), nil
}

func parseAppleScriptPIDList(out string) []int {
	fields := strings.FieldsFunc(out, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	var pids []int
	for _, f := range fields {
		if p, err := strconv.Atoi(f); err == nil && p > 0 {
			pids = append(pids, p)
		}
	}
	return pids
}

func ownAndAncestorPIDs(pid int) map[int]struct{} {
	out := make(map[int]struct{})
	cur := pid
	for cur > 0 {
		if _, seen := out[cur]; seen {
			break
		}
		out[cur] = struct{}{}
		if cur == 1 {
			break
		}
		kp, err := unix.SysctlKinfoProc("kern.proc.pid", cur)
		if err != nil {
			if cur == os.Getpid() {
				ppid := os.Getppid()
				if ppid > 0 {
					out[ppid] = struct{}{}
				}
			}
			break
		}
		ppid := int(kp.Eproc.Ppid)
		if ppid <= 0 || ppid == cur {
			break
		}
		cur = ppid
	}
	return out
}

func filterUnprotectedPIDs(pids []int, protected map[int]struct{}) []int {
	var out []int
	for _, p := range pids {
		if p <= 0 {
			continue
		}
		if _, skip := protected[p]; skip {
			continue
		}
		out = append(out, p)
	}
	return out
}
