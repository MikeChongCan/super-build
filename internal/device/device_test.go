package device

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/proc"
	"github.com/MikeChongCan/super-build/internal/xcode"
)

func TestBuildOpenCommand(t *testing.T) {
	got := BuildOpenCommand(xcode.LaunchRequest{
		AppPath: "/dd/Build/Products/Debug/Example.app",
		Env:     map[string]string{"B": "2", "A": "1"},
		Args:    []string{"--open", "file.txt"},
	})
	want := []string{"open", "-n", "--env", "A=1", "--env", "B=2", "/dd/Build/Products/Debug/Example.app", "--args", "--open", "file.txt"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("BuildOpenCommand =\n%v\nwant:\n%v", got, want)
	}
}

func TestStopAppNeedsATarget(t *testing.T) {
	_, err := StopApp(context.Background(), 0, "")
	var e *model.Error
	if !errors.As(err, &e) || e.Code != model.CodeUsage {
		t.Fatalf("StopApp without a target: %v", err)
	}
}

func TestBootSimulatorPrefersSimslim(t *testing.T) {
	bin, args := BootSimulatorCommand("UDID-1", func(name string) (string, error) {
		if name == "simslim" {
			return "/opt/homebrew/bin/simslim", nil
		}
		return "", errors.New("not found")
	})
	if bin != "/opt/homebrew/bin/simslim" || !reflect.DeepEqual(args, []string{"boot", "UDID-1"}) {
		t.Fatalf("expected simslim boot, got %s %v", bin, args)
	}

	bin2, args2 := BootSimulatorCommand("UDID-1", func(string) (string, error) {
		return "", errors.New("missing")
	})
	if bin2 != "xcrun" || !reflect.DeepEqual(args2, []string{"simctl", "boot", "UDID-1"}) {
		t.Fatalf("expected xcrun simctl boot fallback, got %s %v", bin2, args2)
	}
}

func TestParseDevicectlDevices(t *testing.T) {
	sample := []byte(`{
  "result": {
    "devices": [
      {
        "identifier": "DEV-999",
        "deviceProperties": {"name": "Test iPhone", "osVersionNumber": "27.1"},
        "hardwareProperties": {"marketingName": "iPhone 17 Pro"},
        "connectionProperties": {"tunnelState": "connected"}
      }
    ]
  }
}`)
	devs, err := ParseDevicectlDevices(sample)
	if err != nil {
		t.Fatalf("ParseDevicectlDevices: %v", err)
	}
	if len(devs) != 1 || devs[0].Identifier != "DEV-999" || devs[0].Name != "Test iPhone" || devs[0].Model != "iPhone 17 Pro" || devs[0].OSVersion != "27.1" || devs[0].State != "connected" {
		t.Fatalf("unexpected devices: %+v", devs)
	}
}

func TestReadBundleID(t *testing.T) {
	app := filepath.Join(t.TempDir(), "Example.app")
	plistDir := filepath.Join(app, "Contents")
	_ = os.MkdirAll(plistDir, 0o755)
	_ = os.WriteFile(filepath.Join(plistDir, "Info.plist"), []byte(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict><key>CFBundleIdentifier</key><string>com.example.mac-debug</string></dict></plist>`), 0o644)
	if got := ReadBundleID(app); got != "com.example.mac-debug" {
		t.Fatalf("ReadBundleID = %q, want com.example.mac-debug", got)
	}
}

func writeFakeIOSApp(t *testing.T, bundleID string) string {
	t.Helper()
	app := filepath.Join(t.TempDir(), "Mobile.app")
	if err := os.MkdirAll(app, 0o755); err != nil {
		t.Fatal(err)
	}
	plistBody := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict><key>CFBundleIdentifier</key><string>%s</string></dict></plist>`, bundleID)
	if err := os.WriteFile(filepath.Join(app, "Info.plist"), []byte(plistBody), 0o644); err != nil {
		t.Fatal(err)
	}
	return app
}

func TestLaunchIOSDevicePropagatesFailureEnvArgsPIDAndDropsInstallJSON(t *testing.T) {
	appPath := writeFakeIOSApp(t, "com.example.mobile")
	const wantDevDir = "/Applications/Xcode-27.2.app/Contents/Developer"

	t.Run("console_deadline_success", func(t *testing.T) {
		tmp := t.TempDir()
		traceFile := filepath.Join(tmp, "xcrun.trace")
		fakeBin := filepath.Join(tmp, "bin")
		_ = os.MkdirAll(fakeBin, 0o755)
		xcrunScript := fmt.Sprintf(`#!/bin/sh
printf 'CMD:%%s|DEV:%%s|CHILD_FOO:%%s\n' "$*" "${DEVELOPER_DIR:-}" "${DEVICECTL_CHILD_FOO:-}" >> %q
case "$*" in
  *"device install app"*)
    exit 0
    ;;
  *"device process launch"*)
    prev=""
    json_out=""
    for a in "$@"; do
      if [ "$prev" = "--json-output" ]; then
        json_out="$a"
      fi
      prev="$a"
    done
    if [ -n "$json_out" ]; then
      printf '{"info":{"commandType":"devicectl.device.process.launch","outcome":"success","arguments":["devicectl","device","process","launch","--device","DEV-123","com.example.mobile"]},"result":{"process":{"processIdentifier":4242,"bundleIdentifier":"com.example.mobile"}}}\n' > "$json_out"
    fi
    echo "app-console-line-1"
    sleep 30
    exit 0
    ;;
esac
exit 0
`, traceFile)
		_ = os.WriteFile(filepath.Join(fakeBin, "xcrun"), []byte(xcrunScript), 0o755)
		t.Setenv("PATH", fakeBin+":/usr/bin:/bin")

		info, err := LaunchIOSDevice(context.Background(), xcode.LaunchRequest{
			Platform:       config.PlatformIOSDevice,
			AppPath:        appPath,
			Device:         "DEV-123",
			DeveloperDir:   wantDevDir,
			Args:           []string{"--mode", "demo"},
			Env:            map[string]string{"FOO": "bar"},
			LogDurationSec: 1,
		})
		if err != nil {
			t.Fatalf("LaunchIOSDevice console deadline should succeed, got err: %v", err)
		}
		if info.PID != 4242 {
			t.Fatalf("RunInfo.PID = %d, want 4242", info.PID)
		}
		if info.BundleID != "com.example.mobile" {
			t.Fatalf("BundleID = %q, want com.example.mobile", info.BundleID)
		}
		if !strings.Contains(strings.Join(info.LogTail, "\n"), "app-console-line-1") {
			t.Fatalf("expected console log line in tail, got %v", info.LogTail)
		}

		traceBytes, err := os.ReadFile(traceFile)
		if err != nil {
			t.Fatal(err)
		}
		trace := string(traceBytes)
		lines := strings.Split(strings.TrimSpace(trace), "\n")
		if len(lines) != 2 {
			t.Fatalf("expected 2 xcrun calls (install + launch), got:\n%s", trace)
		}
		if strings.Contains(lines[0], "--json-output") {
			t.Fatalf("install app must not pass --json-output: %s", lines[0])
		}
		if !strings.Contains(lines[0], "DEV:"+wantDevDir) || !strings.Contains(lines[1], "DEV:"+wantDevDir) {
			t.Fatalf("DEVELOPER_DIR missing from xcrun calls:\n%s", trace)
		}
		if !strings.Contains(lines[1], "CHILD_FOO:bar") {
			t.Fatalf("DEVICECTL_CHILD_FOO missing from launch env: %s", lines[1])
		}
		if !strings.Contains(lines[1], "com.example.mobile -- --mode demo") {
			t.Fatalf("expected '--' before app args in launch command: %s", lines[1])
		}
	})

	t.Run("early_nonzero_exit_propagates", func(t *testing.T) {
		tmp := t.TempDir()
		fakeBin := filepath.Join(tmp, "bin")
		_ = os.MkdirAll(fakeBin, 0o755)
		xcrunScript := `#!/bin/sh
case "$*" in
  *"device install app"*) exit 0 ;;
  *"device process launch"*)
    echo "ERROR: device locked" >&2
    exit 42
    ;;
esac
exit 0
`
		_ = os.WriteFile(filepath.Join(fakeBin, "xcrun"), []byte(xcrunScript), 0o755)
		t.Setenv("PATH", fakeBin+":/usr/bin:/bin")

		_, err := LaunchIOSDevice(context.Background(), xcode.LaunchRequest{
			Platform:       config.PlatformIOSDevice,
			AppPath:        appPath,
			Device:         "DEV-123",
			DeveloperDir:   wantDevDir,
			LogDurationSec: 5,
		})
		if err == nil {
			t.Fatalf("expected non-zero launch exit to fail")
		}
		var exitCoder interface{ ExitCode() int }
		if !errors.As(err, &exitCoder) || exitCoder.ExitCode() != 42 {
			t.Fatalf("expected ExitCode()=42, got err=%v", err)
		}
		if !strings.Contains(err.Error(), "device locked") {
			t.Fatalf("expected failure output in error, got %q", err.Error())
		}
	})

	t.Run("log_seconds_zero_omits_console", func(t *testing.T) {
		tmp := t.TempDir()
		traceFile := filepath.Join(tmp, "xcrun.trace")
		fakeBin := filepath.Join(tmp, "bin")
		_ = os.MkdirAll(fakeBin, 0o755)
		xcrunScript := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  *"device process launch"*)
    prev=""
    for a in "$@"; do
      if [ "$prev" = "--json-output" ]; then
        printf '{"info":{"commandType":"devicectl.device.process.launch","outcome":"success","arguments":["devicectl","device","process","launch","--device","DEV-123","com.example.mobile"]},"result":{"process":{"processIdentifier":7777}}}\n' > "$a"
      fi
      prev="$a"
    done
    exit 0
    ;;
esac
exit 0
`, traceFile)
		_ = os.WriteFile(filepath.Join(fakeBin, "xcrun"), []byte(xcrunScript), 0o755)
		t.Setenv("PATH", fakeBin+":/usr/bin:/bin")

		info, err := LaunchIOSDevice(context.Background(), xcode.LaunchRequest{
			Platform:       config.PlatformIOSDevice,
			AppPath:        appPath,
			Device:         "DEV-123",
			DeveloperDir:   wantDevDir,
			LogDurationSec: 0,
		})
		if err != nil {
			t.Fatalf("LaunchIOSDevice(LogDurationSec=0): %v", err)
		}
		if info.PID != 7777 || len(info.LogTail) != 0 {
			t.Fatalf("unexpected info for LogDurationSec=0: %+v", info)
		}
		trace, _ := os.ReadFile(traceFile)
		if strings.Contains(string(trace), "--console") {
			t.Fatalf("LogDurationSec=0 must not pass --console:\n%s", trace)
		}
	})
}

func TestStopAppExactBundleIDNoPgrepAndNeverSignalsAncestors(t *testing.T) {
	for _, gracefulQuit := range []bool{false, true} {
		name := "terminate_remaining"
		if gracefulQuit {
			name = "graceful_quit"
		}
		t.Run(name, func(t *testing.T) {
			tmp := t.TempDir()
			fakeBin := filepath.Join(tmp, "bin")
			_ = os.MkdirAll(fakeBin, 0o755)
			pgrepCalled := filepath.Join(tmp, "pgrep.called")
			_ = os.WriteFile(filepath.Join(fakeBin, "pgrep"), []byte(fmt.Sprintf("#!/bin/sh\ntouch %q\nexit 99\n", pgrepCalled)), 0o755)

			sleeper := exec.Command("sleep", "30")
			if err := sleeper.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = sleeper.Process.Kill()
				_, _ = sleeper.Process.Wait()
			})
			targetPID := sleeper.Process.Pid
			ownPID := os.Getpid()
			parentPID := os.Getppid()

			quitAction := "exit 0"
			if gracefulQuit {
				quitAction = fmt.Sprintf("kill -TERM %d 2>/dev/null || true; exit 0", targetPID)
			}
			// Reap sleeper asynchronously if gracefulQuit kills it so PIDAlive drops quickly.
			go func() {
				_ = sleeper.Wait()
			}()

			osaScript := fmt.Sprintf(`#!/bin/sh
case "$*" in
  *"to quit"*)
    %s
    ;;
  *"System Events"*)
    if kill -0 %d 2>/dev/null; then
      printf '%d, %d, %d\n'
    else
      printf '%d, %d\n'
    fi
    exit 0
    ;;
esac
exit 0
`, quitAction, targetPID, targetPID, ownPID, parentPID, ownPID, parentPID)
			_ = os.WriteFile(filepath.Join(fakeBin, "osascript"), []byte(osaScript), 0o755)
			t.Setenv("PATH", fakeBin+":/usr/bin:/bin")

			rep, err := StopApp(context.Background(), parentPID, "com.example.mac-debug")
			if err != nil {
				t.Fatalf("StopApp: %v", err)
			}
			if _, statErr := os.Stat(pgrepCalled); statErr == nil {
				t.Fatalf("StopApp must never invoke pgrep")
			}
			for _, p := range rep.PIDs {
				if p == ownPID || p == parentPID {
					t.Fatalf("StopApp must skip self (%d) and ancestor (%d), got PIDs=%v", ownPID, parentPID, rep.PIDs)
				}
			}
			if rep.Stopped != 1 {
				t.Fatalf("Stopped = %d, want 1 (report=%+v)", rep.Stopped, rep)
			}
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) && proc.PIDAlive(targetPID) {
				time.Sleep(20 * time.Millisecond)
			}
			if proc.PIDAlive(targetPID) {
				t.Fatalf("target pid %d still alive after StopApp", targetPID)
			}
		})
	}
}

func TestLaunchIOSSimulatorFallbackBootstatusEnvAndDeveloperDir(t *testing.T) {
	tmp := t.TempDir()
	traceFile := filepath.Join(tmp, "xcrun.trace")
	fakeBin := filepath.Join(tmp, "bin")
	_ = os.MkdirAll(fakeBin, 0o755)
	appPath := writeFakeIOSApp(t, "com.example.mobile")
	const wantDevDir = "/Applications/Xcode-27.2.app/Contents/Developer"

	xcrunScript := fmt.Sprintf(`#!/bin/sh
printf 'ARGS:%%s|DEV:%%s|SENTINEL:%%s|CHILD:%%s\n' "$*" "${DEVELOPER_DIR:-}" "${TEST_INHERITED_SENTINEL:-}" "${SIMCTL_CHILD_MY_VAR:-}" >> %q
case "$*" in
  "simctl list devices available -j")
    cat <<'JSON'
{
  "devices": {
    "com.apple.CoreSimulator.SimRuntime.iOS-26-0": [
      {"udid": "SIM-UDID-1", "name": "iPhone 17 Pro", "state": "Shutdown", "isAvailable": true}
    ]
  }
}
JSON
    exit 0
    ;;
  "simctl launch "*)
    echo "com.example.mobile: 9123"
    exit 0
    ;;
esac
exit 0
`, traceFile)
	_ = os.WriteFile(filepath.Join(fakeBin, "xcrun"), []byte(xcrunScript), 0o755)
	// Clean PATH without simslim so the xcrun simctl boot fallback is exercised.
	t.Setenv("PATH", fakeBin+":/usr/bin:/bin")
	t.Setenv("TEST_INHERITED_SENTINEL", "present")

	info, err := LaunchIOSSimulator(context.Background(), xcode.LaunchRequest{
		Platform:       config.PlatformIOSSimulator,
		AppPath:        appPath,
		DeveloperDir:   wantDevDir,
		Env:            map[string]string{"MY_VAR": "hello"},
		LogDurationSec: 0,
	})
	if err != nil {
		t.Fatalf("LaunchIOSSimulator: %v", err)
	}
	if info.PID != 9123 || info.BundleID != "com.example.mobile" {
		t.Fatalf("unexpected RunInfo: %+v", info)
	}

	raw, err := os.ReadFile(traceFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	wantPrefixes := []string{
		"ARGS:simctl list devices available -j|",
		"ARGS:simctl boot SIM-UDID-1|",
		"ARGS:simctl bootstatus SIM-UDID-1 -b|",
		"ARGS:simctl install SIM-UDID-1 " + appPath + "|",
		"ARGS:simctl launch SIM-UDID-1 com.example.mobile|",
	}
	if len(lines) != len(wantPrefixes) {
		t.Fatalf("got %d xcrun calls, want %d:\n%s", len(lines), len(wantPrefixes), string(raw))
	}
	for i, pref := range wantPrefixes {
		if !strings.HasPrefix(lines[i], pref) {
			t.Fatalf("step %d = %q, want prefix %q", i, lines[i], pref)
		}
		if !strings.Contains(lines[i], "|DEV:"+wantDevDir+"|") {
			t.Fatalf("step %d missing DEVELOPER_DIR=%s: %s", i, wantDevDir, lines[i])
		}
	}
	launchLine := lines[4]
	if !strings.Contains(launchLine, "|SENTINEL:present|") {
		t.Fatalf("simctl launch did not inherit os.Environ(): %s", launchLine)
	}
	if !strings.Contains(launchLine, "|CHILD:hello") {
		t.Fatalf("simctl launch missing SIMCTL_CHILD_MY_VAR=hello: %s", launchLine)
	}
	_ = strconv.Itoa(info.PID)
}

func TestLaunchIOSDeviceStallBeforeLaunchAndPostConfirmationWindow(t *testing.T) {
	appPath := writeFakeIOSApp(t, "com.example.mobile")
	const wantDevDir = "/Applications/Xcode-27.2.app/Contents/Developer"

	t.Run("console_mode_stall_fails_with_124", func(t *testing.T) {
		tmp := t.TempDir()
		fakeBin := filepath.Join(tmp, "bin")
		_ = os.MkdirAll(fakeBin, 0o755)
		xcrunScript := `#!/bin/sh
case "$*" in
  *"device install app"*) exit 0 ;;
  *"device process launch"*)
    echo "waiting for device tunnel..."
    sleep 30
    exit 0
    ;;
esac
exit 0
`
		_ = os.WriteFile(filepath.Join(fakeBin, "xcrun"), []byte(xcrunScript), 0o755)
		t.Setenv("PATH", fakeBin+":/usr/bin:/bin")

		start := time.Now()
		_, err := LaunchIOSDevice(context.Background(), xcode.LaunchRequest{
			Platform:       config.PlatformIOSDevice,
			AppPath:        appPath,
			Device:         "DEV-123",
			DeveloperDir:   wantDevDir,
			LogDurationSec: 5,
			LaunchTimeout:  250 * time.Millisecond,
		})
		elapsed := time.Since(start)
		if err == nil {
			t.Fatalf("expected stalled launch to fail with exit 124")
		}
		var exitCoder interface{ ExitCode() int }
		if !errors.As(err, &exitCoder) || exitCoder.ExitCode() != model.ExitTimeout {
			t.Fatalf("expected ExitCode()=%d, got err=%v", model.ExitTimeout, err)
		}
		if !strings.Contains(err.Error(), "launch confirmation") {
			t.Fatalf("expected clear launch confirmation timeout message, got %q", err.Error())
		}
		if elapsed > 3*time.Second {
			t.Fatalf("stalled launch took %s, expected prompt launch-timeout failure", elapsed)
		}
	})

	t.Run("no_console_mode_stall_fails_with_124", func(t *testing.T) {
		tmp := t.TempDir()
		fakeBin := filepath.Join(tmp, "bin")
		_ = os.MkdirAll(fakeBin, 0o755)
		xcrunScript := `#!/bin/sh
case "$*" in
  *"device install app"*) exit 0 ;;
  *"device process launch"*)
    sleep 30
    exit 0
    ;;
esac
exit 0
`
		_ = os.WriteFile(filepath.Join(fakeBin, "xcrun"), []byte(xcrunScript), 0o755)
		t.Setenv("PATH", fakeBin+":/usr/bin:/bin")

		_, err := LaunchIOSDevice(context.Background(), xcode.LaunchRequest{
			Platform:       config.PlatformIOSDevice,
			AppPath:        appPath,
			Device:         "DEV-123",
			DeveloperDir:   wantDevDir,
			LogDurationSec: 0,
			LaunchTimeout:  250 * time.Millisecond,
		})
		if err == nil {
			t.Fatalf("expected stalled non-console launch to fail with exit 124")
		}
		var exitCoder interface{ ExitCode() int }
		if !errors.As(err, &exitCoder) || exitCoder.ExitCode() != model.ExitTimeout {
			t.Fatalf("expected ExitCode()=%d, got err=%v", model.ExitTimeout, err)
		}
	})

	t.Run("helper_pid_line_then_stall_fails_with_124", func(t *testing.T) {
		tmp := t.TempDir()
		fakeBin := filepath.Join(tmp, "bin")
		_ = os.MkdirAll(fakeBin, 0o755)
		xcrunScript := `#!/bin/sh
case "$*" in
  *"device install app"*) exit 0 ;;
  *"device process launch"*)
    echo "Helper daemon ready (pid: 8888)"
    echo "Tunnel relay processIdentifier: 9999"
    echo "Preparing com.example.mobile helper pid=7777"
    echo "Launched application with com.other.app bundle identifier. The process identifier is 6666."
    echo "Launched application with com.example.mobile.helper bundle identifier. The process identifier is 5555."
    sleep 30
    exit 0
    ;;
esac
exit 0
`
		_ = os.WriteFile(filepath.Join(fakeBin, "xcrun"), []byte(xcrunScript), 0o755)
		t.Setenv("PATH", fakeBin+":/usr/bin:/bin")

		start := time.Now()
		_, err := LaunchIOSDevice(context.Background(), xcode.LaunchRequest{
			Platform:       config.PlatformIOSDevice,
			AppPath:        appPath,
			Device:         "DEV-123",
			DeveloperDir:   wantDevDir,
			LogDurationSec: 5,
			LaunchTimeout:  250 * time.Millisecond,
		})
		elapsed := time.Since(start)
		if err == nil {
			t.Fatalf("expected fake devicectl printing helper PID line then stalling to fail with exit 124")
		}
		var exitCoder interface{ ExitCode() int }
		if !errors.As(err, &exitCoder) || exitCoder.ExitCode() != model.ExitTimeout {
			t.Fatalf("expected ExitCode()=%d, got err=%v", model.ExitTimeout, err)
		}
		if !strings.Contains(err.Error(), "launch confirmation") || !strings.Contains(err.Error(), "com.example.mobile") {
			t.Fatalf("expected clear launch confirmation timeout message mentioning bundle id, got %q", err.Error())
		}
		if elapsed > 3*time.Second {
			t.Fatalf("helper PID stall took %s, expected prompt launch-timeout failure", elapsed)
		}
	})

	t.Run("capture_window_starts_only_after_launch_confirmation", func(t *testing.T) {
		tmp := t.TempDir()
		fakeBin := filepath.Join(tmp, "bin")
		_ = os.MkdirAll(fakeBin, 0o755)
		// Prints a helper PID line first (must be ignored), delays 0.45s before
		// emitting devicectl's launch confirmation line, then waits 0.7s before
		// printing a console line (total 1.15s > 1s LogDurationSec).
		// The line is only captured if the 1s capture window starts AFTER confirmation.
		xcrunScript := `#!/bin/sh
case "$*" in
  *"device install app"*) exit 0 ;;
  *"device process launch"*)
    echo "Helper relay process started with pid 9999"
    sleep 0.45
    echo "Launched application with com.example.mobile bundle identifier. The process identifier is 5151."
    sleep 0.7
    echo "post-launch-console-line"
    sleep 30
    exit 0
    ;;
esac
exit 0
`
		_ = os.WriteFile(filepath.Join(fakeBin, "xcrun"), []byte(xcrunScript), 0o755)
		t.Setenv("PATH", fakeBin+":/usr/bin:/bin")

		info, err := LaunchIOSDevice(context.Background(), xcode.LaunchRequest{
			Platform:       config.PlatformIOSDevice,
			AppPath:        appPath,
			Device:         "DEV-123",
			DeveloperDir:   wantDevDir,
			LogDurationSec: 1,
			LaunchTimeout:  3 * time.Second,
		})
		if err != nil {
			t.Fatalf("LaunchIOSDevice delayed launch failed: %v", err)
		}
		if info.PID != 5151 {
			t.Fatalf("RunInfo.PID = %d, want 5151", info.PID)
		}
		if !strings.Contains(strings.Join(info.LogTail, "\n"), "post-launch-console-line") {
			t.Fatalf("capture window ended before post-launch line arrived; LogTail=%v", info.LogTail)
		}
	})

	t.Run("console_confirmation_without_inline_pid_succeeds", func(t *testing.T) {
		tmp := t.TempDir()
		fakeBin := filepath.Join(tmp, "bin")
		_ = os.MkdirAll(fakeBin, 0o755)
		// Real Apple devicectl prints "Launched application with <bundleID> bundle identifier."
		// without a PID on that line and writes the PID into --json-output.
		xcrunScript := `#!/bin/sh
case "$*" in
  *"device install app"*) exit 0 ;;
  *"device process launch"*)
    prev=""
    json_out=""
    for a in "$@"; do
      if [ "$prev" = "--json-output" ]; then
        json_out="$a"
      fi
      prev="$a"
    done
    echo "Launched application with com.example.mobile bundle identifier."
    if [ -n "$json_out" ]; then
      printf '{"info":{"commandType":"devicectl.device.process.launch","outcome":"success","arguments":["devicectl","device","process","launch","--device","DEV-123","com.example.mobile"]},"result":{"process":{"processIdentifier":6161}}}\n' > "$json_out"
    fi
    echo "app-ready-log"
    sleep 30
    exit 0
    ;;
esac
exit 0
`
		_ = os.WriteFile(filepath.Join(fakeBin, "xcrun"), []byte(xcrunScript), 0o755)
		t.Setenv("PATH", fakeBin+":/usr/bin:/bin")

		info, err := LaunchIOSDevice(context.Background(), xcode.LaunchRequest{
			Platform:       config.PlatformIOSDevice,
			AppPath:        appPath,
			Device:         "DEV-123",
			DeveloperDir:   wantDevDir,
			LogDurationSec: 1,
			LaunchTimeout:  2 * time.Second,
		})
		if err != nil {
			t.Fatalf("LaunchIOSDevice without inline PID failed: %v", err)
		}
		if info.PID != 6161 {
			t.Fatalf("RunInfo.PID = %d, want 6161", info.PID)
		}
		if !strings.Contains(strings.Join(info.LogTail, "\n"), "app-ready-log") {
			t.Fatalf("expected app-ready-log in tail, got %v", info.LogTail)
		}
	})
}

func TestParseDevicectlLaunchConfirmationSpecificity(t *testing.T) {
	const bundle = "com.example.mobile"

	lineCases := []struct {
		name    string
		line    string
		wantOK  bool
		wantPID int
	}{
		{
			name:    "devicectl_line_without_pid",
			line:    "Launched application with com.example.mobile bundle identifier.",
			wantOK:  true,
			wantPID: 0,
		},
		{
			name:    "devicectl_line_with_pid",
			line:    "Launched application with com.example.mobile bundle identifier. The process identifier is 5151.",
			wantOK:  true,
			wantPID: 5151,
		},
		{
			name:   "helper_pid_line_rejected",
			line:   "Helper process started with pid 9999",
			wantOK: false,
		},
		{
			name:   "bundle_without_launched_phrase_rejected",
			line:   "Starting com.example.mobile helper daemon pid=9999",
			wantOK: false,
		},
		{
			name:   "launched_phrase_with_other_bundle_rejected",
			line:   "Launched application with com.other.app bundle identifier. process identifier: 9999",
			wantOK: false,
		},
		{
			name:   "launched_phrase_with_prefix_bundle_rejected",
			line:   "Launched application with com.example.mobile.helper bundle identifier. process identifier: 9999",
			wantOK: false,
		},
	}
	for _, tc := range lineCases {
		t.Run("line/"+tc.name, func(t *testing.T) {
			pid, ok := ParseDevicectlLaunchLine(tc.line, bundle)
			if ok != tc.wantOK || pid != tc.wantPID {
				t.Fatalf("ParseDevicectlLaunchLine(%q) = (%d, %v), want (%d, %v)", tc.line, pid, ok, tc.wantPID, tc.wantOK)
			}
		})
	}

	jsonCases := []struct {
		name    string
		payload string
		wantOK  bool
		wantPID int
	}{
		{
			name:    "explicit_bundle_match",
			payload: `{"result":{"process":{"processIdentifier":4242,"bundleIdentifier":"com.example.mobile"}}}`,
			wantOK:  true,
			wantPID: 4242,
		},
		{
			name:    "real_devicectl_info_args_match",
			payload: `{"info":{"commandType":"devicectl.device.process.launch","outcome":"success","arguments":["devicectl","device","process","launch","--device","DEV-1","com.example.mobile"]},"result":{"process":{"processIdentifier":4343}}}`,
			wantOK:  true,
			wantPID: 4343,
		},
		{
			name:    "bare_pid_without_bundle_rejected",
			payload: `{"result":{"process":{"processIdentifier":4242}}}`,
			wantOK:  false,
		},
		{
			name:    "mismatched_bundle_rejected",
			payload: `{"info":{"commandType":"devicectl.device.process.launch","outcome":"success","arguments":["devicectl","device","process","launch","com.example.mobile"]},"result":{"process":{"processIdentifier":4242,"bundleIdentifier":"com.other.helper"}}}`,
			wantOK:  false,
		},
		{
			name:    "failure_outcome_rejected",
			payload: `{"info":{"commandType":"devicectl.device.process.launch","outcome":"failure","arguments":["devicectl","device","process","launch","com.example.mobile"]},"result":{"process":{"processIdentifier":4242,"bundleIdentifier":"com.example.mobile"}}}`,
			wantOK:  false,
		},
		{
			name:    "wrong_command_type_rejected",
			payload: `{"info":{"commandType":"devicectl.device.info.processes","outcome":"success","arguments":["devicectl","device","info","processes","com.example.mobile"]},"result":{"process":{"processIdentifier":4242}}}`,
			wantOK:  false,
		},
		{
			name:    "bundle_only_after_double_dash_rejected",
			payload: `{"info":{"commandType":"devicectl.device.process.launch","outcome":"success","arguments":["devicectl","device","process","launch","com.other.app","--","com.example.mobile"]},"result":{"process":{"processIdentifier":4242}}}`,
			wantOK:  false,
		},
	}
	for _, tc := range jsonCases {
		t.Run("json/"+tc.name, func(t *testing.T) {
			pid, ok := ParseDevicectlLaunchResult([]byte(tc.payload), bundle)
			if ok != tc.wantOK || pid != tc.wantPID {
				t.Fatalf("ParseDevicectlLaunchResult(%s) = (%d, %v), want (%d, %v)", tc.payload, pid, ok, tc.wantPID, tc.wantOK)
			}
		})
	}
}

func TestStopAppCurrentLookupRequeryAndErrorPropagation(t *testing.T) {
	t.Run("osascript_lookup_failure_is_error_not_empty", func(t *testing.T) {
		tmp := t.TempDir()
		fakeBin := filepath.Join(tmp, "bin")
		_ = os.MkdirAll(fakeBin, 0o755)
		osaScript := `#!/bin/sh
echo "execution error: Not authorized to send Apple events to System Events." >&2
exit 1
`
		_ = os.WriteFile(filepath.Join(fakeBin, "osascript"), []byte(osaScript), 0o755)
		t.Setenv("PATH", fakeBin+":/usr/bin:/bin")

		rep, err := StopApp(context.Background(), 0, "com.example.mac-debug")
		if err == nil {
			t.Fatalf("expected System Events lookup failure to return error, got nil (report=%+v)", rep)
		}
		if !strings.Contains(err.Error(), "Not authorized") {
			t.Fatalf("expected osascript stderr in error, got %q", err.Error())
		}
	})

	t.Run("lookup_error_right_before_signal_fails_without_signaling", func(t *testing.T) {
		lookupErr := errors.New("system events unavailable")
		calls := 0
		var signaled []int
		hooks := stopHooks{
			lookupBundle: func(_ context.Context, _ string) ([]int, error) {
				calls++
				if calls <= 2 {
					return []int{90001}, nil
				}
				return nil, lookupErr
			},
			quitBundle: func(_ context.Context, _ string) {},
			signalPID: func(pid int, _ unix.Signal) error {
				signaled = append(signaled, pid)
				return nil
			},
			pidAlive:  func(int) bool { return true },
			quitWait:  10 * time.Millisecond,
			termGrace: 30 * time.Millisecond,
			killWait:  30 * time.Millisecond,
		}

		_, err := stopAppWith(context.Background(), 0, "com.example.mac-debug", hooks)
		if !errors.Is(err, lookupErr) {
			t.Fatalf("expected lookup error %v, got %v", lookupErr, err)
		}
		if len(signaled) != 0 {
			t.Fatalf("must not signal any PID after lookup failure, signaled=%v", signaled)
		}
	})

	t.Run("never_signals_stale_or_unmatched_pids", func(t *testing.T) {
		// 90010: in initial lookup, missing from post-quit lookup while still alive (recycled PID)
		// 90011: in post-quit lookup, missing from pre-SIGTERM re-query
		// 90012: passed explicitly as --pid, never in bundle lookup
		calls := 0
		var signaled []int
		hooks := stopHooks{
			lookupBundle: func(_ context.Context, _ string) ([]int, error) {
				calls++
				switch calls {
				case 1:
					return []int{90010, 90011}, nil
				case 2:
					return []int{90011}, nil
				default:
					return nil, nil
				}
			},
			quitBundle: func(_ context.Context, _ string) {},
			signalPID: func(pid int, _ unix.Signal) error {
				signaled = append(signaled, pid)
				return nil
			},
			pidAlive:  func(int) bool { return true },
			quitWait:  10 * time.Millisecond,
			termGrace: 30 * time.Millisecond,
			killWait:  30 * time.Millisecond,
		}

		rep, err := stopAppWith(context.Background(), 90012, "com.example.mac-debug", hooks)
		if err != nil {
			t.Fatalf("stopAppWith unexpected error: %v", err)
		}
		if len(signaled) != 0 {
			t.Fatalf("signaled PIDs not present in current lookup: %v", signaled)
		}
		if rep.Stopped != 0 {
			t.Fatalf("Stopped = %d, want 0 (report=%+v)", rep.Stopped, rep)
		}
	})

	t.Run("requeries_before_sigkill_and_skips_when_absent", func(t *testing.T) {
		type sigEvent struct {
			pid int
			sig unix.Signal
		}
		calls := 0
		var events []sigEvent
		hooks := stopHooks{
			lookupBundle: func(_ context.Context, _ string) ([]int, error) {
				calls++
				// Present in initial (1), post-quit (2), pre-SIGTERM (3); gone before SIGKILL (4).
				if calls <= 3 {
					return []int{90020}, nil
				}
				return nil, nil
			},
			quitBundle: func(_ context.Context, _ string) {},
			signalPID: func(pid int, sig unix.Signal) error {
				events = append(events, sigEvent{pid: pid, sig: sig})
				return nil
			},
			pidAlive:  func(int) bool { return true },
			quitWait:  10 * time.Millisecond,
			termGrace: 30 * time.Millisecond,
			killWait:  30 * time.Millisecond,
		}

		rep, err := stopAppWith(context.Background(), 0, "com.example.mac-debug", hooks)
		if err != nil {
			t.Fatalf("stopAppWith: %v", err)
		}
		if len(events) != 1 || events[0] != (sigEvent{pid: 90020, sig: unix.SIGTERM}) {
			t.Fatalf("expected only SIGTERM before PID vanished from lookup, got %+v", events)
		}
		if rep.Stopped != 0 {
			t.Fatalf("Stopped = %d, want 0", rep.Stopped)
		}
	})

	t.Run("escalates_to_sigkill_when_present_in_all_lookups", func(t *testing.T) {
		type sigEvent struct {
			pid int
			sig unix.Signal
		}
		alive := true
		var events []sigEvent
		hooks := stopHooks{
			lookupBundle: func(_ context.Context, _ string) ([]int, error) {
				if alive {
					return []int{90030}, nil
				}
				return nil, nil
			},
			quitBundle: func(_ context.Context, _ string) {},
			signalPID: func(pid int, sig unix.Signal) error {
				events = append(events, sigEvent{pid: pid, sig: sig})
				if sig == unix.SIGKILL {
					alive = false
				}
				return nil
			},
			pidAlive:  func(int) bool { return alive },
			quitWait:  10 * time.Millisecond,
			termGrace: 30 * time.Millisecond,
			killWait:  50 * time.Millisecond,
		}

		rep, err := stopAppWith(context.Background(), 0, "com.example.mac-debug", hooks)
		if err != nil {
			t.Fatalf("stopAppWith: %v", err)
		}
		want := []sigEvent{
			{pid: 90030, sig: unix.SIGTERM},
			{pid: 90030, sig: unix.SIGKILL},
		}
		if !reflect.DeepEqual(events, want) {
			t.Fatalf("signal events = %+v, want %+v", events, want)
		}
		if rep.Stopped != 1 {
			t.Fatalf("Stopped = %d, want 1", rep.Stopped)
		}
	})
}

// The time limit ends the log, and the app must stop all the same. A simulator that does not
// answer must not hold the command.
func TestStopAfterATimeLimit(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string, mode os.FileMode) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("App.app/Info.plist", `<?xml version="1.0"?><plist version="1.0"><dict><key>CFBundleIdentifier</key><string>com.example.App</string></dict></plist>`, 0o644)
	write("bin/xcrun", `#!/bin/sh
case "$2" in
list) echo '{"devices":{"com.apple.CoreSimulator.SimRuntime.iOS-26-0":[{"udid":"SIM-1","name":"iPhone","state":"Booted","isAvailable":true}]}}' ;;
launch) echo "com.example.App: 4242" ;;
spawn) exec sleep 30 ;;
terminate) echo "$*" > "$TRACE"; exec sleep 30 ;;
esac
`, 0o755)
	t.Setenv("PATH", filepath.Join(dir, "bin")+":"+os.Getenv("PATH"))
	t.Setenv("TRACE", filepath.Join(dir, "trace"))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	old := cleanupLimit
	cleanupLimit = 500 * time.Millisecond
	defer func() { cleanupLimit = old }()
	start := time.Now()
	info, err := LaunchIOSSimulator(ctx, xcode.LaunchRequest{AppPath: filepath.Join(dir, "App.app"), Device: "SIM-1", LogDurationSec: 20, StopAfter: true})
	if took := time.Since(start); err != nil || info.Stopped || took > 10*time.Second {
		t.Errorf("%+v, %v after %s", info, err, took)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "trace")); !strings.Contains(string(data), "terminate SIM-1 com.example.App") {
		t.Errorf("the app was not stopped: %q", data)
	}
}
