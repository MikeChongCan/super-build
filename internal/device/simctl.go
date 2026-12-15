package device

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/xcode"
)

// BootSimulatorCommand returns the boot command, preferring `simslim` when on PATH.
func BootSimulatorCommand(udid string, lookPath func(string) (string, error)) (string, []string) {
	if lookPath != nil {
		if bin, err := lookPath("simslim"); err == nil && bin != "" {
			return bin, []string{"boot", udid}
		}
	}
	return "xcrun", []string{"simctl", "boot", udid}
}

// cleanupLimit is the time for a cleanup that runs after the command was cancelled.
var cleanupLimit = 10 * time.Second

// LaunchIOSSimulator boots (preferring simslim), installs, launches, and streams logs.
func LaunchIOSSimulator(ctx context.Context, req xcode.LaunchRequest) (*model.RunInfo, error) {
	baseEnv := xcode.EnvWithDeveloperDir(nil, req.DeveloperDir)

	sims, err := xcode.ListSimulators(ctx, req.DeveloperDir)
	if err != nil {
		return nil, err
	}
	target, err := xcode.SelectSimulator(sims, req.Device)
	if err != nil {
		return nil, err
	}

	if target.State != "Booted" {
		bin, args := BootSimulatorCommand(target.UDID, exec.LookPath)
		bootCmd := exec.CommandContext(ctx, bin, args...)
		bootCmd.Env = baseEnv
		if out, berr := bootCmd.CombinedOutput(); berr != nil {
			if !strings.Contains(string(out), "Unable to boot device in current state: Booted") {
				return nil, fmt.Errorf("boot simulator %s (%s): %w (%s)", target.Name, target.UDID, berr, strings.TrimSpace(string(out)))
			}
		}
		// Fallback `xcrun simctl boot` returns before the simulator finishes booting;
		// wait for bootstatus -b before installing the app.
		if bin == "xcrun" {
			statusCmd := exec.CommandContext(ctx, "xcrun", "simctl", "bootstatus", target.UDID, "-b")
			statusCmd.Env = baseEnv
			if out, serr := statusCmd.CombinedOutput(); serr != nil {
				return nil, fmt.Errorf("simctl bootstatus %s: %w (%s)", target.UDID, serr, strings.TrimSpace(string(out)))
			}
		}
	}

	installCmd := exec.CommandContext(ctx, "xcrun", "simctl", "install", target.UDID, req.AppPath)
	installCmd.Env = baseEnv
	if out, err := installCmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("simctl install: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	bundleID := ReadBundleID(req.AppPath)
	if bundleID == "" {
		return nil, fmt.Errorf("could not read CFBundleIdentifier from %s", req.AppPath)
	}

	launchArgs := append([]string{"simctl", "launch", target.UDID, bundleID}, req.Args...)
	launchCmd := exec.CommandContext(ctx, "xcrun", launchArgs...)
	launchEnv := xcode.EnvWithDeveloperDir(os.Environ(), req.DeveloperDir)
	if len(req.Env) > 0 {
		keys := make([]string, 0, len(req.Env))
		for k := range req.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			launchEnv = append(launchEnv, "SIMCTL_CHILD_"+k+"="+req.Env[k])
		}
	}
	launchCmd.Env = launchEnv
	out, err := launchCmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("simctl launch: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	// Output format: "<bundleID>: <pid>"
	pid := parseSimctlLaunchPID(string(out))
	info := &model.RunInfo{
		PID:      pid,
		BundleID: bundleID,
	}

	if pid > 0 && req.LogDurationSec > 0 {
		logArgs := []string{"simctl", "spawn", target.UDID, "log", "stream", "--process", strconv.Itoa(pid), "--style", "compact"}
		if req.LogPredicate != "" {
			logArgs = append(logArgs, "--predicate", req.LogPredicate)
		}
		info.LogTail, _, _ = captureLogStream(ctx, "xcrun", logArgs, baseEnv, time.Duration(req.LogDurationSec)*time.Second, req.LogFilePath)
	}

	if req.StopAfter {
		// The app must also stop when the time limit ended the log, but a simulator that does not
		// answer must not hold the command.
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupLimit)
		defer cancel()
		termCmd := exec.CommandContext(stopCtx, "xcrun", "simctl", "terminate", target.UDID, bundleID)
		termCmd.Env = baseEnv
		_ = termCmd.Run()
		info.Stopped = stopCtx.Err() == nil
	}

	return info, nil
}

func parseSimctlLaunchPID(out string) int {
	for _, line := range strings.Split(out, "\n") {
		if idx := strings.LastIndex(line, ":"); idx >= 0 {
			if pid, err := strconv.Atoi(strings.TrimSpace(line[idx+1:])); err == nil && pid > 0 {
				return pid
			}
		}
	}
	return 0
}
