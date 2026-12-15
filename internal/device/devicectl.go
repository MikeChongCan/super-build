package device

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/proc"
	"github.com/MikeChongCan/super-build/internal/xcode"
)

const (
	DefaultLaunchTimeout      = 30 * time.Second
	devicectlJSONPollInterval = 25 * time.Millisecond
)

// newLaunchTimer returns the launch-deadline channel and a stop function.
// Tests replace it so the deadline can fire at the same moment a confirmation
// line is stored.
var newLaunchTimer = func(d time.Duration) (<-chan time.Time, func() bool) {
	timer := time.NewTimer(d)
	return timer.C, timer.Stop
}

// afterLaunchLineStored, when non-nil, runs after a console launch line is
// stored and the writer lock is released, before that confirmation is sent on
// confirmCh. Tests fire the launch timer from here.
var afterLaunchLineStored func()

// launchTimerObserved, when non-nil, is closed when the launch-timeout path
// begins so a test blocked in afterLaunchLineStored can proceed.
var launchTimerObserved chan struct{}

var devicectlOutputPIDRe = regexp.MustCompile(`(?i)(?:process\s*identifier|processidentifier|\bpid\b)(?:\s+is|\s*[:=])?\s*(\d+)`)

// LaunchExitError propagates a non-zero exit code from a device launcher
// (e.g., devicectl) through xcode.Execute so the CLI preserves the exit code.
type LaunchExitError struct {
	Code int
	Err  error
}

func (e *LaunchExitError) Error() string {
	return e.Err.Error()
}

func (e *LaunchExitError) Unwrap() error {
	return e.Err
}

func (e *LaunchExitError) ExitCode() int {
	return e.Code
}

// ParseDevicectlDevices parses `xcrun devicectl list devices --json-output <file>` JSON.
func ParseDevicectlDevices(data []byte) ([]model.PhysicalDeviceInfo, error) {
	var raw struct {
		Result struct {
			Devices []struct {
				Identifier       string `json:"identifier"`
				DeviceProperties struct {
					Name      string `json:"name"`
					OSVersion string `json:"osVersionNumber"`
				} `json:"deviceProperties"`
				HardwareProperties struct {
					MarketingName string `json:"marketingName"`
					ProductType   string `json:"productType"`
				} `json:"hardwareProperties"`
				ConnectionProperties struct {
					TunnelState  string `json:"tunnelState"`
					PairingState string `json:"pairingState"`
				} `json:"connectionProperties"`
			} `json:"devices"`
		} `json:"result"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse devicectl json: %w", err)
	}
	devices := make([]model.PhysicalDeviceInfo, 0, len(raw.Result.Devices))
	for _, d := range raw.Result.Devices {
		modelName := d.HardwareProperties.MarketingName
		if modelName == "" {
			modelName = d.HardwareProperties.ProductType
		}
		state := d.ConnectionProperties.TunnelState
		if state == "" {
			state = d.ConnectionProperties.PairingState
		}
		devices = append(devices, model.PhysicalDeviceInfo{
			Identifier: d.Identifier,
			Name:       d.DeviceProperties.Name,
			Model:      modelName,
			OSVersion:  d.DeviceProperties.OSVersion,
			State:      state,
		})
	}
	return devices, nil
}

// ParseDevicectlLaunchResult validates a `devicectl device process launch --json-output`
// payload for bundleID and returns (pid, true) only when the structured JSON confirms
// that bundleID was launched.
func ParseDevicectlLaunchResult(data []byte, bundleID string) (int, bool) {
	if bundleID == "" || len(bytes.TrimSpace(data)) == 0 {
		return 0, false
	}
	var raw struct {
		Info struct {
			Arguments   []string `json:"arguments"`
			CommandType string   `json:"commandType"`
			Outcome     string   `json:"outcome"`
		} `json:"info"`
		Result struct {
			BundleIdentifier  string `json:"bundleIdentifier"`
			ProcessIdentifier int    `json:"processIdentifier"`
			Process           struct {
				BundleIdentifier  string `json:"bundleIdentifier"`
				ProcessIdentifier int    `json:"processIdentifier"`
			} `json:"process"`
			Application struct {
				BundleIdentifier string `json:"bundleIdentifier"`
			} `json:"application"`
		} `json:"result"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return 0, false
	}
	if raw.Info.Outcome != "" && !strings.EqualFold(raw.Info.Outcome, "success") {
		return 0, false
	}
	if raw.Info.CommandType != "" && raw.Info.CommandType != "devicectl.device.process.launch" {
		return 0, false
	}
	pid := raw.Result.Process.ProcessIdentifier
	if pid <= 0 {
		pid = raw.Result.ProcessIdentifier
	}
	if pid <= 0 {
		return 0, false
	}

	explicitMatched := false
	for _, candidate := range []string{
		raw.Result.Process.BundleIdentifier,
		raw.Result.BundleIdentifier,
		raw.Result.Application.BundleIdentifier,
	} {
		if candidate == "" {
			continue
		}
		if candidate != bundleID {
			return 0, false
		}
		explicitMatched = true
	}
	if explicitMatched {
		return pid, true
	}

	// Real Apple devicectl launch JSON may omit result.process.bundleIdentifier and
	// identify the launched bundle via info.commandType + info.outcome + info.arguments.
	if raw.Info.CommandType == "devicectl.device.process.launch" &&
		strings.EqualFold(raw.Info.Outcome, "success") &&
		devicectlArgsContainBundleID(raw.Info.Arguments, bundleID) {
		return pid, true
	}
	return 0, false
}

func devicectlArgsContainBundleID(args []string, bundleID string) bool {
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			break
		}
		switch args[i] {
		case "-d", "--device", "-u", "--user", "-e", "--environment-variables", "--json-output":
			i++
			continue
		}
		if args[i] == bundleID {
			return true
		}
	}
	return false
}

func isBundleIDChar(b byte) bool {
	return (b >= 'a' && b <= 'z') ||
		(b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') ||
		b == '-' || b == '_' || b == '.'
}

func containsBundleIDToken(s, bundleID string) bool {
	if bundleID == "" {
		return false
	}
	offset := 0
	for {
		idx := strings.Index(s[offset:], bundleID)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(bundleID)
		beforeOK := start == 0 || !isBundleIDChar(s[start-1])
		afterOK := end == len(s) || !isBundleIDChar(s[end]) ||
			(s[end] == '.' && (end+1 == len(s) || !isBundleIDChar(s[end+1])))
		if beforeOK && afterOK {
			return true
		}
		offset = start + 1
	}
}

func extractPIDFromLine(line string) int {
	m := devicectlOutputPIDRe.FindStringSubmatch(line)
	if len(m) < 2 {
		return 0
	}
	pid, err := strconv.Atoi(m[1])
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

// ParseDevicectlLaunchLine reports whether a console line from `devicectl device process launch`
// is devicectl's launch confirmation message for bundleID ("Launched application with" AND bundleID).
// If the confirmation line also includes a process identifier, it returns that PID.
func ParseDevicectlLaunchLine(line, bundleID string) (int, bool) {
	if bundleID == "" {
		return 0, false
	}
	if !strings.Contains(line, "Launched application with") {
		return 0, false
	}
	if !containsBundleIDToken(line, bundleID) {
		return 0, false
	}
	return extractPIDFromLine(line), true
}

// ListPhysicalDevices queries paired iOS devices via `xcrun devicectl list devices`
// using the selected DEVELOPER_DIR.
func ListPhysicalDevices(ctx context.Context, developerDir string) ([]model.PhysicalDeviceInfo, error) {
	tmp, err := os.CreateTemp("", "devicectl-list-*.json")
	if err != nil {
		return nil, err
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	defer os.Remove(tmpPath)

	cmd := exec.CommandContext(ctx, "xcrun", "devicectl", "list", "devices", "--json-output", tmpPath)
	cmd.Env = xcode.EnvWithDeveloperDir(nil, developerDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("devicectl list devices: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	data, err := os.ReadFile(tmpPath)
	if err != nil {
		return nil, err
	}
	return ParseDevicectlDevices(data)
}

// LaunchIOSDevice installs and launches an iOS app on a physical device via `xcrun devicectl`.
func LaunchIOSDevice(ctx context.Context, req xcode.LaunchRequest) (*model.RunInfo, error) {
	baseEnv := xcode.EnvWithDeveloperDir(nil, req.DeveloperDir)

	deviceID := req.Device
	if deviceID == "" {
		devices, err := ListPhysicalDevices(ctx, req.DeveloperDir)
		if err != nil {
			return nil, err
		}
		if len(devices) == 0 {
			return nil, model.Errorf(model.CodeSimulatorNotFound, "no iPhone or iPad is connected").
				Steps("Connect the device with a cable, unlock it and trust this Mac", "super-build targets list")
		}
		if len(devices) > 1 {
			e := model.Errorf(model.CodeAmbiguous, "%d devices are connected", len(devices))
			for _, d := range devices {
				e.Candidates = append(e.Candidates, model.Candidate{Device: d.Identifier})
			}
			return nil, e
		}
		deviceID = devices[0].Identifier
	}

	installCmd := exec.CommandContext(ctx, "xcrun", "devicectl", "device", "install", "app",
		"--device", deviceID, req.AppPath)
	installCmd.Env = baseEnv
	if out, err := installCmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("devicectl install app: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	bundleID := ReadBundleID(req.AppPath)
	if bundleID == "" {
		return nil, fmt.Errorf("could not read CFBundleIdentifier from %s", req.AppPath)
	}

	launchJSON, err := os.CreateTemp("", "devicectl-launch-*.json")
	if err != nil {
		return nil, err
	}
	launchJSONPath := launchJSON.Name()
	_ = launchJSON.Close()
	defer os.Remove(launchJSONPath)

	launchArgs := []string{"devicectl", "device", "process", "launch",
		"--device", deviceID}
	if req.LogDurationSec > 0 {
		launchArgs = append(launchArgs, "--console")
	}
	launchArgs = append(launchArgs, "--json-output", launchJSONPath, bundleID)
	if len(req.Args) > 0 {
		launchArgs = append(launchArgs, "--")
		launchArgs = append(launchArgs, req.Args...)
	}

	launchEnv := xcode.EnvWithDeveloperDir(os.Environ(), req.DeveloperDir)
	if len(req.Env) > 0 {
		keys := make([]string, 0, len(req.Env))
		for k := range req.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			launchEnv = append(launchEnv, "DEVICECTL_CHILD_"+k+"="+req.Env[k])
		}
	}

	launchTimeout := req.LaunchTimeout
	if launchTimeout <= 0 {
		launchTimeout = DefaultLaunchTimeout
	}

	var (
		tail         []string
		confirmedPID int
	)
	if req.LogDurationSec > 0 {
		dur := time.Duration(req.LogDurationSec) * time.Second
		var lerr error
		tail, confirmedPID, lerr = launchDevicectlWithConsole(
			ctx, bundleID, launchArgs, launchEnv, launchJSONPath, launchTimeout, dur, req.LogFilePath,
		)
		if lerr != nil {
			return nil, lerr
		}
	} else {
		var out bytes.Buffer
		w := proc.NewSyncWriter(&out)
		runRes, runErr := proc.Run(ctx, proc.RunOptions{
			Name:      "xcrun",
			Args:      launchArgs,
			Env:       launchEnv,
			Stdout:    w,
			Stderr:    w,
			Timeout:   launchTimeout,
			KillGrace: 2 * time.Second,
		})
		if runRes.StartFailed {
			return nil, &LaunchExitError{Code: model.ExitUsage, Err: runErr}
		}
		if runRes.TimedOut {
			return nil, &LaunchExitError{
				Code: model.ExitTimeout,
				Err:  fmt.Errorf("devicectl process launch timed out after %s waiting for launch confirmation of %s", launchTimeout, bundleID),
			}
		}
		if runErr != nil {
			return nil, runErr
		}
		if runRes.ExitCode != 0 {
			detail := strings.TrimSpace(out.String())
			if detail != "" {
				return nil, &LaunchExitError{
					Code: runRes.ExitCode,
					Err:  fmt.Errorf("devicectl process launch exited %d: %s", runRes.ExitCode, detail),
				}
			}
			return nil, &LaunchExitError{
				Code: runRes.ExitCode,
				Err:  fmt.Errorf("devicectl process launch exited %d", runRes.ExitCode),
			}
		}
		for _, line := range strings.Split(out.String(), "\n") {
			if p, ok := ParseDevicectlLaunchLine(line, bundleID); ok {
				confirmedPID = p
				break
			}
		}
	}

	var pid int
	if data, rerr := os.ReadFile(launchJSONPath); rerr == nil {
		if parsedPID, ok := ParseDevicectlLaunchResult(data, bundleID); ok {
			pid = parsedPID
		}
	}
	if pid <= 0 {
		pid = confirmedPID
	}

	return &model.RunInfo{
		PID:      pid,
		BundleID: bundleID,
		LogTail:  tail,
	}, nil
}

type launchConfirmation struct {
	pid int
}

type launchDetectWriter struct {
	mu             sync.Mutex
	bundleID       string
	file           *os.File
	mem            bytes.Buffer
	partial        string
	found          bool
	confirmCh      chan launchConfirmation
	confirmPID     int
	confirmMatched bool
}

func (w *launchDetectWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	if w.file != nil {
		_, _ = w.file.Write(p)
	}
	_, _ = w.mem.Write(p)
	var parsedPID int
	parsed := false
	if !w.found {
		w.partial += string(p)
		for {
			idx := strings.IndexAny(w.partial, "\r\n")
			if idx < 0 {
				break
			}
			line := w.partial[:idx]
			w.partial = w.partial[idx+1:]
			if pid, ok := ParseDevicectlLaunchLine(line, w.bundleID); ok {
				// Store before publishing so the timer and process-exit paths
				// can observe the confirmation even if they win the select.
				w.found = true
				w.confirmMatched = true
				w.confirmPID = pid
				w.partial = ""
				parsed = true
				parsedPID = pid
				break
			}
		}
	}
	hook := afterLaunchLineStored
	w.mu.Unlock()

	if parsed {
		if hook != nil {
			hook()
		}
		w.mu.Lock()
		select {
		case w.confirmCh <- launchConfirmation{pid: parsedPID}:
		default:
		}
		w.mu.Unlock()
	}
	return len(p), nil
}

func (w *launchDetectWriter) storedConfirmation() (int, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.confirmMatched {
		return 0, false
	}
	return w.confirmPID, true
}

func (w *launchDetectWriter) checkPartial() (int, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.confirmMatched {
		return w.confirmPID, true
	}
	if w.found || w.partial == "" {
		return 0, false
	}
	if pid, ok := ParseDevicectlLaunchLine(w.partial, w.bundleID); ok {
		w.found = true
		w.confirmMatched = true
		w.confirmPID = pid
		w.partial = ""
		return pid, true
	}
	return 0, false
}

func (w *launchDetectWriter) tailLines(limit int) []string {
	w.mu.Lock()
	data := append([]byte(nil), w.mem.Bytes()...)
	w.mu.Unlock()
	var lines []string
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 32*1024), 1024*1024)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	if len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}
	return lines
}

// launchDevicectlWithConsole runs `xcrun devicectl ... --console` and starts
// the console capture window only after launch-specific confirmation for
// bundleID (a console line containing "Launched application with" and bundleID,
// or the structured JSON launch result for bundleID). If confirmation does not
// arrive within launchTimeout, devicectl is terminated and exit 124 is returned.
func launchDevicectlWithConsole(
	ctx context.Context,
	bundleID string,
	launchArgs []string,
	launchEnv []string,
	launchJSONPath string,
	launchTimeout time.Duration,
	captureDur time.Duration,
	logFilePath string,
) ([]string, int, error) {
	if captureDur > 120*time.Second {
		captureDur = 120 * time.Second
	}

	var logFile *os.File
	if logFilePath != "" {
		if f, err := os.OpenFile(logFilePath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
			logFile = f
			defer logFile.Close()
		}
	}

	w := &launchDetectWriter{
		bundleID:  bundleID,
		file:      logFile,
		confirmCh: make(chan launchConfirmation, 1),
	}

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	type runOutcome struct {
		res proc.RunResult
		err error
	}
	runDone := make(chan runOutcome, 1)
	go func() {
		r, e := proc.Run(runCtx, proc.RunOptions{
			Name:      "xcrun",
			Args:      launchArgs,
			Env:       launchEnv,
			Stdout:    w,
			Stderr:    w,
			KillGrace: 2 * time.Second,
		})
		runDone <- runOutcome{res: r, err: e}
	}()

	checkJSONLaunch := func() (int, bool) {
		data, err := os.ReadFile(launchJSONPath)
		if err != nil {
			return 0, false
		}
		return ParseDevicectlLaunchResult(data, bundleID)
	}

	var (
		outcome        runOutcome
		exited         bool
		confirmed      bool
		confirmedPID   int
		launchTimedOut bool
		captureEnded   bool
	)

	// Phase 1: wait for launch-specific confirmation for bundleID.
	launchTimerC, stopLaunchTimer := newLaunchTimer(launchTimeout)
	defer stopLaunchTimer()
	jsonTicker := time.NewTicker(devicectlJSONPollInterval)
	for !exited && !confirmed && !launchTimedOut {
		select {
		case outcome = <-runDone:
			exited = true
		case conf := <-w.confirmCh:
			confirmed = true
			confirmedPID = conf.pid
		case <-jsonTicker.C:
			if pid, ok := checkJSONLaunch(); ok {
				confirmed = true
				confirmedPID = pid
			}
		case <-launchTimerC:
			if obs := launchTimerObserved; obs != nil {
				select {
				case <-obs:
				default:
					close(obs)
				}
			}
			// A line may already be parsed but not yet received on confirmCh.
			if pid, ok := w.storedConfirmation(); ok {
				confirmed = true
				confirmedPID = pid
				break
			}
			if pid, ok := checkJSONLaunch(); ok {
				confirmed = true
				confirmedPID = pid
				break
			}
			if pid, ok := w.checkPartial(); ok {
				confirmed = true
				confirmedPID = pid
				break
			}
			launchTimedOut = true
			cancelRun()
			outcome = <-runDone
			exited = true
		case <-ctx.Done():
			outcome = <-runDone
			exited = true
		}
	}
	jsonTicker.Stop()

	// Phase 2: start the console capture window only after launch confirmation.
	if !exited && confirmed {
		captureTimer := time.NewTimer(captureDur)
		select {
		case outcome = <-runDone:
			exited = true
		case <-captureTimer.C:
			captureEnded = true
			cancelRun()
			outcome = <-runDone
			exited = true
		case <-ctx.Done():
			outcome = <-runDone
			exited = true
		}
		captureTimer.Stop()
	}

	if !confirmed && exited && !launchTimedOut {
		if pid, ok := w.storedConfirmation(); ok {
			confirmed = true
			confirmedPID = pid
		} else if pid, ok := checkJSONLaunch(); ok {
			confirmed = true
			confirmedPID = pid
		} else if pid, ok := w.checkPartial(); ok {
			confirmed = true
			confirmedPID = pid
		}
	}

	tail := w.tailLines(100)
	if outcome.res.StartFailed {
		return nil, 0, &LaunchExitError{Code: model.ExitUsage, Err: outcome.err}
	}
	if ctx.Err() != nil {
		return nil, 0, ctx.Err()
	}
	if launchTimedOut {
		return nil, 0, &LaunchExitError{
			Code: model.ExitTimeout,
			Err:  fmt.Errorf("devicectl process launch timed out after %s waiting for launch confirmation of %s", launchTimeout, bundleID),
		}
	}
	if !captureEnded && outcome.res.ExitCode != 0 {
		detail := strings.TrimSpace(strings.Join(tail, "\n"))
		if detail != "" {
			return nil, 0, &LaunchExitError{
				Code: outcome.res.ExitCode,
				Err:  fmt.Errorf("devicectl process launch exited %d: %s", outcome.res.ExitCode, detail),
			}
		}
		return nil, 0, &LaunchExitError{
			Code: outcome.res.ExitCode,
			Err:  fmt.Errorf("devicectl process launch exited %d", outcome.res.ExitCode),
		}
	}
	return tail, confirmedPID, nil
}
