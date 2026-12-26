package spm

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/paths"
	"github.com/MikeChongCan/super-build/internal/xcode"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
}

// newEnv returns a repository with the packages Packages/One and Packages/Two. `xcrun swift` is a
// script that runs `swift`.
func newEnv(t *testing.T, swift string) *xcode.Env {
	t.Helper()
	tmp := paths.AbsReal(t.TempDir())
	repo := filepath.Join(tmp, "repo")
	write(t, filepath.Join(repo, ".git"), "gitdir: elsewhere")
	write(t, filepath.Join(repo, "Packages", "One", "Package.swift"), "")
	write(t, filepath.Join(repo, "Packages", "Two", "Package.swift"), "")
	write(t, filepath.Join(repo, "Packages", "README"), "")
	write(t, filepath.Join(tmp, "dev", "usr", "bin", "xcodebuild"), "")
	write(t, filepath.Join(tmp, "bin", "xcrun"), "#!/bin/sh\n"+swift+"\n")
	t.Setenv("PATH", filepath.Join(tmp, "bin")+":/usr/bin:/bin")
	t.Setenv("SUPER_BUILD_KILL_GRACE_MS", "200")
	env, err := xcode.Load(config.Settings{CacheRoot: filepath.Join(tmp, "cache"), DeveloperDir: filepath.Join(tmp, "dev"), TailLines: 40}, repo)
	if err != nil {
		t.Fatal(err)
	}
	env.Project.SPM.PackagesDir = "Packages"
	return env
}

func run(env *xcode.Env, req RunRequest) *model.Result {
	return Execute(context.Background(), env, req, io.Discard)
}

func TestFindPackage(t *testing.T) {
	env := newEnv(t, "pwd")
	if got := ListPackages(env); !slices.Equal(got, []string{"One", "Two"}) {
		t.Errorf("ListPackages = %v", got)
	}
	r := run(env, RunRequest{Action: "build"})
	if r.ErrorCode != model.CodeAmbiguous || r.ExitCode != model.ExitUsage || len(r.Candidates) != 2 || r.Candidates[0].Package != "One" {
		t.Errorf("no package given: %+v", r)
	}
	for name, req := range map[string]RunRequest{
		"name": {Package: "Two"}, "path": {PackagePath: "Packages/Two"}, "absolute path": {PackagePath: filepath.Join(env.RepoRoot, "Packages", "Two")},
	} {
		req.Action = "build"
		if r := run(env, req); !r.OK || r.Target.Package != "Two" {
			t.Errorf("%s: %+v", name, r)
		}
	}
	if r := run(env, RunRequest{Action: "build", Package: "Three"}); r.ErrorCode != model.CodePackageNotFound {
		t.Errorf("missing package: %+v", r)
	}
	if r := run(env, RunRequest{Action: "build", Package: "One", PackagePath: "x"}); r.ErrorCode != model.CodeUsage {
		t.Errorf("both flags: %+v", r)
	}
	if err := os.RemoveAll(filepath.Join(env.RepoRoot, "Packages", "One")); err != nil {
		t.Fatal(err)
	}
	if r := run(env, RunRequest{Action: "build"}); !r.OK || r.Target.Package != "Two" {
		t.Errorf("the only package in packages_dir: %+v", r)
	}
	write(t, filepath.Join(env.RepoRoot, "Package.swift"), "")
	if r := run(env, RunRequest{Action: "build"}); !r.OK || r.Target.Package != "repo" {
		t.Errorf("package in the root: %+v", r)
	}
}

func TestArguments(t *testing.T) {
	env := newEnv(t, "exit 1")
	r := run(env, RunRequest{Action: "build", Package: "One", Target: "T", Triple: "x", BuildSystem: "native", Jobs: 6, ExtraArgs: []string{"-v"}, DryRun: true})
	if got := strings.Join(r.DryRun.Command, " "); !r.OK || got != "xcrun swift build --target T --triple x --build-system native --jobs 6 -v" {
		t.Errorf("%s", got)
	}
}

func TestResults(t *testing.T) {
	env := newEnv(t, `echo "$PWD $DEVELOPER_DIR"
case "$*" in
*Pass*) echo "✔ Test run with 4 tests in 1 suite passed after 0.010 seconds." ;;
*Fail*) echo "✘ Test a() recorded an issue at A.swift:1:2: no"; echo "✘ Test a() failed after 0.1 seconds with 1 issue."; exit 1 ;;
*Inputs*) echo "✘ Test a(x:) with 2 test cases failed after 0.1 seconds with 1 issue."; exit 1 ;;
*Early*) echo "◇ Test run started."; echo "✔ Test a() passed after 0.1 seconds."; echo "◇ Test b() started." ;;
*Unknown*) echo "✘ Test a() went wrong in a new way"; exit 1 ;;
*Error*) echo "$PWD/A.swift:3:4: error: broken"; exit 17 ;;
*Hang*) sleep 30 ;;
esac`)
	r := run(env, RunRequest{Action: "test", Package: "One", Filter: "Pass"})
	if !r.OK || r.Summary.TestsTotal != 4 {
		t.Errorf("pass: %+v %+v", r, r.Summary)
	}
	data, _ := os.ReadFile(r.Paths.RawLogPath)
	if !strings.Contains(string(data), "/Packages/One "+env.Settings.DeveloperDir) {
		t.Errorf("wrong folder or Xcode: %s", data)
	}
	r = run(env, RunRequest{Action: "test", Package: "One", Filter: "Fail"})
	if r.ErrorCode != model.CodeTestFailed || r.ExitCode != 1 || len(r.FailingTests) != 1 || len(r.NextSteps) == 0 {
		t.Errorf("fail: %+v", r)
	}
	r = run(env, RunRequest{Action: "test", Package: "One", Filter: "Inputs"})
	if r.OK || r.ErrorCode != model.CodeTestFailed || r.ExitCode != 1 || len(r.FailingTests) != 1 || r.Summary.TestsFailed != 1 {
		t.Errorf("only a test with several inputs fails: %+v %+v", r, r.Summary)
	}
	r = run(env, RunRequest{Action: "test", Package: "One", Filter: "Early"})
	if r.OK || r.ErrorCode != model.CodeTestFailed || r.ExitCode != model.ExitFailure || !strings.Contains(r.Message, "before all tests ran") {
		t.Errorf("the test process ended early with exit code 0: %+v", r)
	}
	// The exit code decides, also when the parser does not know the line.
	r = run(env, RunRequest{Action: "test", Package: "One", Filter: "Unknown"})
	if r.OK || r.ErrorCode != model.CodeTestFailed || r.ExitCode != 1 || len(r.Tail) == 0 {
		t.Errorf("unknown failure: %+v", r)
	}
	r = run(env, RunRequest{Action: "build", Package: "One", Target: "Error"})
	if r.ErrorCode != model.CodeBuildFailed || r.ExitCode != 17 || len(r.Errors) != 1 || r.Errors[0].File != "Packages/One/A.swift" {
		t.Errorf("error: %+v", r)
	}
	env.Project.SPM.Timeouts = map[string]string{"One": "300ms"}
	r = run(env, RunRequest{Action: "test", Package: "One", Filter: "Hang"})
	if r.ErrorCode != model.CodeTimeout || r.ExitCode != model.ExitTimeout {
		t.Errorf("timeout: %+v", r)
	}
}

// Only complete test runs wait for each other.
func TestOneCompleteTestRun(t *testing.T) {
	env := newEnv(t, "exit 0")
	lock, err := env.Store.LockMachine("spm-test", "test", 0)
	if err != nil {
		t.Fatal(err)
	}
	if r := run(env, RunRequest{Action: "test", Package: "One"}); r.ErrorCode != model.CodeBusy || r.ExitCode != model.ExitLockBusy {
		t.Errorf("complete run: %+v", r)
	}
	for _, req := range []RunRequest{{Action: "test", Filter: "A"}, {Action: "test", ExtraArgs: []string{"--filter=A"}}, {Action: "build"}} {
		req.Package = "One"
		if r := run(env, req); !r.OK {
			t.Errorf("%+v: %+v", req, r)
		}
	}
	lock.Release()
	if r := run(env, RunRequest{Action: "test", Package: "One", Timeout: time.Minute}); !r.OK {
		t.Errorf("after the release: %+v", r)
	}
}

func TestExplicitLog(t *testing.T) {
	env := newEnv(t, "echo complete")
	path := filepath.Join(env.RepoRoot, "artifacts", "test.log")
	req := RunRequest{Action: "test", Package: "One", LogPath: path, DryRun: true}
	if r := run(env, req); !r.OK {
		t.Fatal(r)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("dry run wrote a log")
	}
	req.DryRun = false
	if r := run(env, req); !r.OK || r.Paths.RawLogPath != path {
		t.Fatal(r)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "complete\n" {
		t.Fatalf("log %q: %v", b, err)
	}
}
