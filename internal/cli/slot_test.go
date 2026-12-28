package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/slots"
)

func TestAloneDefaultTimeout(t *testing.T) {
	repo := newRepo(t, "App")
	t.Setenv("SUPER_BUILD_SLOTS_DIR", filepath.Join(t.TempDir(), "slots"))
	t.Setenv("SUPER_BUILD_MAX_PARALLEL", "1")
	t.Setenv("SUPER_BUILD_KILL_GRACE_MS", "100")
	old := slots.DefaultAloneTimeout
	if old != 30*time.Minute {
		t.Fatalf("default limit is %s", old)
	}
	slots.DefaultAloneTimeout = 400 * time.Millisecond
	t.Cleanup(func() { slots.DefaultAloneTimeout = old })

	write(t, filepath.Join(repo, "Package.swift"), "// swift-tools-version: 6.0\n")
	bin := filepath.Join(t.TempDir(), "bin")
	write(t, filepath.Join(bin, "xcrun"), "#!/bin/sh\nexec sleep 30\n")
	write(t, filepath.Join(bin, "swift"), "#!/bin/sh\nexec sleep 30\n")
	t.Setenv("PATH", bin+":/usr/bin:/bin")

	t.Run("slot", func(t *testing.T) {
		code, _, stderr := execute(false, "slot", "--alone", "--", "sleep", "30")
		if code != model.ExitTimeout || !strings.Contains(stderr, "400ms") || !strings.Contains(stderr, "--timeout") {
			t.Fatalf("exit %d, stderr %q", code, stderr)
		}
	})
	t.Run("spm test", func(t *testing.T) {
		code, out, stderr := execute(false, "spm", "test", "--alone")
		var got model.Result
		if err := json.Unmarshal([]byte(out), &got); err != nil || code != model.ExitTimeout || got.ErrorCode != model.CodeTimeout {
			t.Fatalf("exit %d, stdout %q, stderr %q, error %v", code, out, stderr, err)
		}
		if !strings.Contains(stderr, "400ms") || !strings.Contains(stderr, "--timeout") {
			t.Errorf("stderr %q", stderr)
		}
	})
	t.Run("spm test precedence", func(t *testing.T) {
		write(t, filepath.Join(repo, ".super-build.toml"), `version = 1
[spm]
packages_dir = "Packages"
default_timeout = "250ms"
[spm.timeouts]
One = "150ms"
`)
		write(t, filepath.Join(repo, "Packages", "One", "Package.swift"), "")
		for _, tc := range []struct {
			args []string
			want string
		}{
			{nil, "250ms"},
			{[]string{"--package", "One"}, "150ms"},
			{[]string{"--package", "One", "--timeout", "550ms"}, "550ms"},
		} {
			code, out, stderr := execute(false, append([]string{"spm", "test", "--alone"}, tc.args...)...)
			var got model.Result
			if err := json.Unmarshal([]byte(out), &got); err != nil || code != model.ExitTimeout || !strings.Contains(got.Message, tc.want) {
				t.Fatalf("%v: want %s, exit %d, stdout %q, stderr %q", tc.args, tc.want, code, out, stderr)
			}
			if strings.Contains(stderr, "400ms") || !slices.Contains(tc.args, "--timeout") && !strings.Contains(stderr, tc.want) {
				t.Errorf("%v: wrong limit in stderr %q", tc.args, stderr)
			}
		}
	})
	for _, args := range [][]string{
		{"slot", "--alone", "--timeout", "0", "--", "true"},
		{"spm", "test", "--alone", "--timeout", "0"},
		{"xcode", "build", "--alone", "--timeout", "0"},
	} {
		r := result(t, args...)
		if r.ErrorCode != model.CodeUsage || r.ExitCode != model.ExitUsage || !strings.Contains(strings.Join(r.NextSteps, " "), "--timeout") {
			t.Errorf("%v: %+v", args, r)
		}
	}
}

func TestTimedSlotProcess(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "super-build")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/super-build").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	repo := newRepo(t, "App")
	t.Setenv("SUPER_BUILD_SLOTS_DIR", filepath.Join(t.TempDir(), "slots"))
	t.Setenv("SUPER_BUILD_MAX_PARALLEL", "1")
	t.Setenv("SUPER_BUILD_KILL_GRACE_MS", "150")

	run := func(args ...string) (int, string, string) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Dir = repo
		var out, errOut bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errOut
		cmd.Stdin = strings.NewReader("input\x00bytes\n")
		err := cmd.Run()
		if err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				t.Fatal(err)
			}
		}
		return cmd.ProcessState.ExitCode(), out.String(), errOut.String()
	}

	for _, status := range []int{0, 7} {
		code, out, stderr := run("slot", "--timeout", "5s", "--", "sh", "-c", fmt.Sprintf("cat; printf '\\001\\377'; exit %d", status))
		if code != status || out != "input\x00bytes\n\x01\xff" || stderr != "" {
			t.Errorf("exit %d, stdout %q, stderr %q", code, out, stderr)
		}
	}

	t.Run("timeout kills grandchild and releases slot", func(t *testing.T) {
		pidFile := filepath.Join(repo, "grandchild.pid")
		script := `(trap '' TERM; exec sleep 10) &
	echo $! > "$1"
	wait`
		code, out, stderr := run("slot", "--timeout", "600ms", "--", "sh", "-c", script, "sh", pidFile)
		if code != model.ExitTimeout || out != "" || !strings.Contains(stderr, "600ms") || !strings.Contains(stderr, "stopped") || !strings.Contains(stderr, "timeout") || strings.Count(stderr, "\n") != 1 {
			t.Errorf("exit %d, stdout %q, stderr %q", code, out, stderr)
		}
		data, err := os.ReadFile(pidFile)
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Errorf("grandchild %d is still present: %v", pid, err)
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		if code, out, stderr := run("slot", "--wait-timeout", "1s", "--timeout", "1s", "--", "true"); code != 0 {
			t.Errorf("slot was not released: exit %d, stdout %q, stderr %q", code, out, stderr)
		}
	})

	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		t.Run("forward "+sig.String(), func(t *testing.T) {
			ready := filepath.Join(t.TempDir(), "ready")
			script := `trap 'exit 37' "$1"; echo ready > "$2"; while :; do sleep 0.05; done`
			cmd := exec.Command(bin, "slot", "--timeout", "10s", "--", "sh", "-c", script, "sh", strconv.Itoa(int(sig)), ready)
			cmd.Dir = repo
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cmd.Process.Kill() })
			waitForFile(t, ready)
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			_ = cmd.Wait()
			if cmd.ProcessState.ExitCode() != 37 {
				t.Errorf("exit %d, stderr %q", cmd.ProcessState.ExitCode(), stderr.String())
			}
		})
	}

	t.Run("missing command", func(t *testing.T) {
		code, stdout, _ := run("slot", "--alone", "--", "no-such-command")
		var got model.Result
		if err := json.Unmarshal([]byte(stdout), &got); err != nil || got.ErrorCode != model.CodeUsage || code != model.ExitUsage {
			t.Fatalf("exit %d, stdout %q", code, stdout)
		}
	})

	t.Run("killed parent retains all slots", func(t *testing.T) {
		t.Setenv("SUPER_BUILD_MAX_PARALLEL", "2")
		dir := t.TempDir()
		ready, release := filepath.Join(dir, "ready"), filepath.Join(dir, "release")
		out, err := os.Create(filepath.Join(dir, "output"))
		if err != nil {
			t.Fatal(err)
		}
		defer out.Close()
		script := `echo $$ > "$1"; while [ ! -e "$2" ]; do sleep 0.05; done`
		cmd := exec.Command(bin, "slot", "--alone", "--timeout", "15s", "--", "sh", "-c", script, "sh", ready, release)
		cmd.Dir, cmd.Stdout, cmd.Stderr = repo, out, out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = os.WriteFile(release, nil, 0o600) })
		waitForFile(t, ready)
		if err := cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		_ = cmd.Wait()
		code, stdout, stderr := run("slot", "--wait-timeout", "300ms", "--timeout", "1s", "--", "true")
		var got model.Result
		if err := json.Unmarshal([]byte(stdout), &got); err != nil || got.ErrorCode != model.CodeSlotTimeout {
			t.Errorf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
		}
		if err := os.WriteFile(release, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if code, out, stderr := run("slot", "--wait-timeout", "3s", "--timeout", "1s", "--", "true"); code != 0 {
			t.Errorf("slot was not released: exit %d, stdout %q, stderr %q", code, out, stderr)
		}
	})
}

func TestMaxTurnSlotProcess(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "super-build")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/super-build").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	for _, key := range []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI"} {
		t.Setenv(key, "")
	}
	repo := newRepo(t, "App")
	t.Setenv("SUPER_BUILD_SLOTS_DIR", filepath.Join(t.TempDir(), "slots"))
	t.Setenv("SUPER_BUILD_MAX_PARALLEL", "1")
	t.Setenv("SUPER_BUILD_KILL_GRACE_MS", "100")

	start := func(args ...string) (*exec.Cmd, *bytes.Buffer, *bytes.Buffer) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Dir = repo
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		return cmd, &stdout, &stderr
	}
	run := func(args ...string) (int, string, string) {
		t.Helper()
		cmd, stdout, stderr := start(args...)
		if err := cmd.Wait(); err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				t.Fatal(err)
			}
		}
		return cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()
	}

	t.Run("implicit max_turn exits with 76, keeps stdout, stops child and frees slot", func(t *testing.T) {
		t.Setenv("SUPER_BUILD_MAX_TURN", "300ms")
		pidFile := filepath.Join(t.TempDir(), "child.pid")
		script := `echo child-started
	(trap '' TERM; exec sleep 10) &
	echo $! > "$1"
	wait`
		code, stdout, stderr := run("--format", "json", "slot", "--", "sh", "-c", script, "sh", pidFile)
		if code != model.ExitTurnLimit || stdout != "child-started\n" {
			t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
		}
		for _, want := range []string{"turn_limit: stopped after 300ms", "not a build or test failure", "--reason"} {
			if !strings.Contains(stderr, want) {
				t.Errorf("stderr has no %q: %q", want, stderr)
			}
		}
		data, err := os.ReadFile(pidFile)
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Errorf("child %d is still present: %v", pid, err)
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		if code, stdout, stderr := run("slot", "--wait-timeout", "1s", "--timeout", "100ms", "--", "true"); code != 0 {
			t.Errorf("slot was not released: exit %d, stdout %q, stderr %q", code, stdout, stderr)
		}
	})

	t.Run("max_turn runs without a slot lock and still limits the command", func(t *testing.T) {
		t.Setenv("SUPER_BUILD_MAX_TURN", "300ms")
		blocked := filepath.Join(t.TempDir(), "not-a-folder")
		if err := os.WriteFile(blocked, []byte("blocked"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("SUPER_BUILD_SLOTS_DIR", filepath.Join(blocked, "slots"))

		code, stdout, stderr := run("slot", "--", "sh", "-c", "echo started; sleep 2")
		if code != model.ExitTurnLimit || stdout != "started\n" {
			t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
		}
		if !strings.Contains(stderr, "warning: this build runs without a limit for parallel builds") || !strings.Contains(stderr, "turn_limit") {
			t.Errorf("stderr should warn about slots and the turn limit: %q", stderr)
		}

		for _, args := range [][]string{
			{"slot", "--timeout", "1s", "--reason", "required task", "--", "true"},
			{"slot", "--alone", "--", "true"},
		} {
			code, stdout, stderr := run(append([]string{"--format", "json"}, args...)...)
			var got model.Result
			if err := json.Unmarshal([]byte(stdout), &got); err != nil || code != model.ExitLockBusy || got.ErrorCode != model.CodeBusy || !strings.Contains(got.Message, "cannot acquire a build slot") || strings.Contains(stderr, "warning: this build runs without a limit") {
				t.Errorf("%q: exit %d, stdout %q, stderr %q", args, code, stdout, stderr)
			}
		}
	})

	t.Run("long timeout without reason fails before waiting", func(t *testing.T) {
		t.Setenv("SUPER_BUILD_MAX_TURN", "250ms")
		ready := filepath.Join(t.TempDir(), "ready")
		holder, _, _ := start("slot", "--timeout", "2s", "--reason", "existing long run", "--", "sh", "-c", `touch "$1"; sleep 1.2`, "sh", ready)
		t.Cleanup(func() {
			if err := holder.Wait(); err != nil {
				t.Errorf("holder did not succeed: %v", err)
			}
		})
		waitForFile(t, ready)
		started := time.Now()
		code, stdout, stderr := run("--format", "json", "slot", "--wait-timeout", "2s", "--timeout", "1s", "--", "true")
		var got model.Result
		if err := json.Unmarshal([]byte(stdout), &got); err != nil {
			t.Fatalf("JSON result: %v in %q; stderr %q", err, stdout, stderr)
		}
		if code != model.ExitUsage || got.ErrorCode != model.CodeUsage || !strings.Contains(got.Message, "--reason") || len(got.NextSteps) != 2 || time.Since(started) >= time.Second {
			t.Errorf("long timeout waited or was accepted: exit %d, elapsed %s, result %+v, stderr %q", code, time.Since(started), got, stderr)
		}
	})

	t.Run("reason appears to waiters and doctor", func(t *testing.T) {
		t.Setenv("SUPER_BUILD_MAX_TURN", "250ms")
		ready := filepath.Join(t.TempDir(), "ready")
		holder, _, _ := start("slot", "--timeout", "2s", "--reason", "release train", "--", "sh", "-c", `touch "$1"; sleep 0.7`, "sh", ready)
		t.Cleanup(func() {
			if err := holder.Wait(); err != nil {
				t.Errorf("holder did not succeed: %v", err)
			}
		})
		waitForFile(t, ready)

		code, text, stderr := run("--format", "text", "doctor")
		if code != 0 || !strings.Contains(text, "(limit 2s: release train)") {
			t.Errorf("doctor text: exit %d, stdout %q, stderr %q", code, text, stderr)
		}
		code, stdout, stderr := run("--format", "json", "doctor")
		var got model.Result
		if err := json.Unmarshal([]byte(stdout), &got); err != nil {
			t.Fatalf("doctor JSON: %v in %q; stderr %q", err, stdout, stderr)
		}
		if code != 0 || got.Doctor == nil || got.Doctor.Slots == nil || len(got.Doctor.Slots.Running) != 1 {
			t.Fatalf("doctor result: exit %d, %+v, stderr %q", code, got, stderr)
		}
		use := got.Doctor.Slots.Running[0]
		if use.LimitSec != 2 || use.Reason != "release train" {
			t.Errorf("doctor slot use: %+v", use)
		}

		code, stdout, stderr = run("slot", "--wait-timeout", "2s", "--timeout", "100ms", "--", "true")
		if code != 0 || !strings.Contains(stderr, "(limit 2s: release train)") {
			t.Errorf("waiter did not report the reason: exit %d, stdout %q, stderr %q", code, stdout, stderr)
		}
	})

	t.Run("nested turn inherits the outer limit", func(t *testing.T) {
		t.Setenv("SUPER_BUILD_MAX_TURN", "200ms")
		code, stdout, stderr := run("slot", "--timeout", "1200ms", "--reason", "nested task", "--",
			bin, "slot", "--timeout", "800ms", "--", "sh", "-c", "sleep 0.45")
		if code != 0 || stdout != "" || strings.Contains(stderr, "turn_limit") {
			t.Errorf("nested slot was limited: exit %d, stdout %q, stderr %q", code, stdout, stderr)
		}
	})

	t.Run("output and exit code of the command pass through", func(t *testing.T) {
		t.Setenv("SUPER_BUILD_MAX_TURN", "30s")
		code, stdout, stderr := run("slot", "--", "sh", "-c", "echo answer; exit 7")
		if code != 7 || stdout != "answer\n" {
			t.Errorf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
		}
	})

	t.Run("CI has no max_turn", func(t *testing.T) {
		t.Setenv("SUPER_BUILD_MAX_TURN", "100ms")
		t.Setenv("CI", "true")
		code, stdout, stderr := run("slot", "--", "sh", "-c", "sleep 0.3")
		if code != 0 || stdout != "" || strings.Contains(stderr, "turn_limit") {
			t.Errorf("CI slot was limited: exit %d, stdout %q, stderr %q", code, stdout, stderr)
		}
	})
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", path)
}
