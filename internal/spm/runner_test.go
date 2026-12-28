package spm

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MikeChongCan/super-build/internal/cache"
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
	write(t, filepath.Join(tmp, "bin", "swift"), "#!/bin/sh\nexec xcrun swift \"$@\"\n") // Linux has no xcrun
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
	if got := strings.TrimPrefix(strings.Join(r.DryRun.Command, " "), "xcrun "); !r.OK || got != "swift build --target T --triple x --build-system native --jobs 6 -v" {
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
	if want := "/Packages/One "; !strings.Contains(string(data), want) || config.HasXcode() && !strings.Contains(string(data), want+env.Settings.DeveloperDir) {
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
	env.Settings.MaxBuilds, env.Settings.SlotsDir, env.Settings.MaxTurn = 1, t.TempDir(), time.Minute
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

func TestCacheScratchPathAndArgOrder(t *testing.T) {
	env := newEnv(t, `printf '%s\n' "$@"`)
	env.Settings.SPMBuildDir = config.SPMBuildDirCache
	unitOne := xcode.LogUnit("spm", filepath.Join(env.RepoRoot, "Packages", "One"))
	wantOne := filepath.Join(env.Store.Path(cache.DerivedData, unitOne), "build")
	req := RunRequest{Action: "build", Package: "One", Target: "T", ExtraArgs: []string{"-v"}, DryRun: true}

	dry := run(env, req)
	if !dry.OK {
		t.Fatalf("dry run failed: %+v", dry)
	}
	wantCmd := []string{"xcrun", "swift", "build", "--scratch-path", wantOne, "--target", "T", "-v"}
	if !config.HasXcode() {
		wantCmd = wantCmd[1:]
	}
	if !slices.Equal(dry.DryRun.Command, wantCmd) {
		t.Errorf("dry run command = %q, want %q", dry.DryRun.Command, wantCmd)
	}
	if dry.Paths.ScratchPath != wantOne {
		t.Errorf("dry run ScratchPath = %q, want %q", dry.Paths.ScratchPath, wantOne)
	}
	if _, err := os.Stat(env.Settings.CacheRoot); !os.IsNotExist(err) {
		t.Errorf("dry run created cache root: %v", err)
	}

	req.DryRun = false
	real := run(env, req)
	if !real.OK {
		t.Fatalf("real run failed: %+v", real)
	}
	if real.Paths.ScratchPath != wantOne {
		t.Errorf("real run ScratchPath = %q, want %q", real.Paths.ScratchPath, wantOne)
	}
	data, err := os.ReadFile(real.Paths.RawLogPath)
	if err != nil {
		t.Fatal(err)
	}
	gotArgs := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if want := wantCmd[slices.Index(wantCmd, "swift"):]; !slices.Equal(gotArgs, want) { // the fake xcrun gets them
		t.Errorf("real run args = %q, want %q", gotArgs, want)
	}
	marker := filepath.Join(env.Store.Path(cache.DerivedData, unitOne), ".super-build-owner")
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("missing unit marker %s: %v", marker, err)
	}

	unitTwo := xcode.LogUnit("spm", filepath.Join(env.RepoRoot, "Packages", "Two"))
	if unitTwo == unitOne {
		t.Fatalf("packages One and Two share unit %s", unitOne)
	}
	two := run(env, RunRequest{Action: "build", Package: "Two"})
	if !two.OK {
		t.Fatalf("package Two failed: %+v", two)
	}
	wantTwo := filepath.Join(env.Store.Path(cache.DerivedData, unitTwo), "build")
	if two.Paths.ScratchPath != wantTwo || two.Paths.ScratchPath == real.Paths.ScratchPath {
		t.Errorf("package Two ScratchPath = %q, want %q (different from %q)", two.Paths.ScratchPath, wantTwo, real.Paths.ScratchPath)
	}
}

func TestCacheExtraArgsOverride(t *testing.T) {
	for _, tc := range []struct {
		name  string
		extra []string
	}{
		{"scratch-path space", []string{"--scratch-path", "X"}},
		{"scratch-path equals", []string{"--scratch-path=X"}},
		{"build-path space", []string{"--build-path", "X"}},
		{"package-path space", []string{"--package-path", "X"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newEnv(t, `printf '%s\n' "$@"`)
			env.Settings.SPMBuildDir = config.SPMBuildDirCache
			r := run(env, RunRequest{Action: "build", Package: "One", ExtraArgs: tc.extra})
			if !r.OK {
				t.Fatalf("run failed: %+v", r)
			}
			if r.Paths.ScratchPath != "" {
				t.Errorf("ScratchPath = %q, want empty", r.Paths.ScratchPath)
			}
			data, err := os.ReadFile(r.Paths.RawLogPath)
			if err != nil {
				t.Fatal(err)
			}
			unit := xcode.LogUnit("spm", filepath.Join(env.RepoRoot, "Packages", "One"))
			managed := filepath.Join(env.Store.Path(cache.DerivedData, unit), "build")
			if strings.Contains(string(data), managed) {
				t.Errorf("managed scratch path %s passed despite override %v: %s", managed, tc.extra, data)
			}
			entries, err := os.ReadDir(filepath.Join(env.Settings.CacheRoot, string(cache.DerivedData)))
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if len(entries) > 0 {
				t.Errorf("created DerivedData entries despite override: %v", entries)
			}
		})
	}
}

func TestCacheOwnDerivedData(t *testing.T) {
	env := newEnv(t, `printf '%s\n' "$@"`)
	ownDD := paths.AbsReal(t.TempDir())
	reloaded, err := xcode.Load(config.Settings{
		CacheRoot:    env.Settings.CacheRoot,
		DerivedData:  ownDD,
		DeveloperDir: env.Settings.DeveloperDir,
		SPMBuildDir:  config.SPMBuildDirCache,
		TailLines:    40,
	}, env.RepoRoot)
	if err != nil {
		t.Fatal(err)
	}
	reloaded.Project.SPM.PackagesDir = "Packages"

	var progress bytes.Buffer
	r := Execute(context.Background(), reloaded, RunRequest{Action: "build", Package: "One"}, &progress)
	if !r.OK {
		t.Fatalf("run failed: %+v", r)
	}
	if r.Paths.ScratchPath != "" {
		t.Errorf("ScratchPath = %q, want empty", r.Paths.ScratchPath)
	}
	data, err := os.ReadFile(r.Paths.RawLogPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "--scratch-path") {
		t.Errorf("passed --scratch-path with SUPER_BUILD_DERIVED_DATA set: %s", data)
	}
	if entries, err := os.ReadDir(ownDD); err != nil || len(entries) != 0 {
		t.Errorf("DerivedData not empty: %v %v", entries, err)
	}
	if !strings.Contains(progress.String(), "SUPER_BUILD_DERIVED_DATA") {
		t.Errorf("progress = %q, want SUPER_BUILD_DERIVED_DATA note", progress.String())
	}
}

func TestCacheStatusAndPrune(t *testing.T) {
	env := newEnv(t, `while [ $# -gt 0 ]; do
	if [ "$1" = "--scratch-path" ]; then
		mkdir -p "$2"
		echo built > "$2/artifact"
	fi
	shift
done`)
	env.Settings.SPMBuildDir = config.SPMBuildDirCache
	unit := xcode.LogUnit("spm", filepath.Join(env.RepoRoot, "Packages", "One"))

	r := run(env, RunRequest{Action: "build", Package: "One"})
	if !r.OK {
		t.Fatalf("run failed: %+v", r)
	}
	status := env.Store.Status(time.Now())
	var found bool
	for _, e := range status.DerivedData {
		if e.Name == unit {
			found = true
			if !e.Owned {
				t.Errorf("unit %s Owned = false, want true", unit)
			}
		}
	}
	if !found {
		t.Fatalf("unit %s not listed in Status: %+v", unit, status.DerivedData)
	}
	rep, err := env.Store.Prune(cache.PruneOptions{
		Force:  true,
		Limits: config.Limits{MaxIdleDays: 1},
		Now:    time.Now().Add(48 * time.Hour),
	})
	if err != nil {
		t.Fatalf("Prune failed: %v", err)
	}
	if len(rep.Actions) == 0 {
		t.Errorf("Prune performed no actions: %+v", rep)
	}
	if _, err := os.Stat(env.Store.Path(cache.DerivedData, unit)); !os.IsNotExist(err) {
		t.Errorf("unit %s still exists after Prune: %v", unit, err)
	}
}

func TestCacheNotesOldBuildDir(t *testing.T) {
	env := newEnv(t, "exit 0")
	pkgDir := filepath.Join(env.RepoRoot, "Packages", "One")
	oldBuild := filepath.Join(pkgDir, ".build")
	marker := filepath.Join(oldBuild, "keep")
	write(t, marker, "keep")
	wantNote := "super-build: note: " + oldBuild + " is no longer used by super-build; delete it if nothing else needs it"

	for _, tc := range []struct {
		name     string
		mode     string
		extra    []string
		wantNote bool
	}{
		{"cache active", config.SPMBuildDirCache, nil, true},
		{"package mode", config.SPMBuildDirPackage, nil, false},
		{"cache overridden by scratch-path", config.SPMBuildDirCache, []string{"--scratch-path", "X"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env.Settings.SPMBuildDir = tc.mode
			var progress bytes.Buffer
			r := Execute(context.Background(), env, RunRequest{Action: "build", Package: "One", ExtraArgs: tc.extra}, &progress)
			if !r.OK {
				t.Fatalf("run failed: %+v", r)
			}
			got := strings.Contains(progress.String(), wantNote)
			if got != tc.wantNote {
				t.Errorf("note present = %v, want %v; progress = %q", got, tc.wantNote, progress.String())
			}
			if b, err := os.ReadFile(marker); err != nil || string(b) != "keep" {
				t.Errorf(".build/keep modified or removed: %q %v", b, err)
			}
		})
	}
}

func TestCacheUnitLock(t *testing.T) {
	env := newEnv(t, "exit 0")
	env.Settings.SPMBuildDir = config.SPMBuildDirCache
	unit := xcode.LogUnit("spm", filepath.Join(env.RepoRoot, "Packages", "One"))

	t.Run("busy fails immediately", func(t *testing.T) {
		env.Settings.LockWait = 0
		lock, err := env.Store.Lock(cache.DerivedData, unit, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Release()
		r := run(env, RunRequest{Action: "build", Package: "One"})
		if r.ErrorCode != model.CodeBusy || r.ExitCode != model.ExitLockBusy {
			t.Errorf("got %+v, want %s/%d", r, model.CodeBusy, model.ExitLockBusy)
		}
	})

	t.Run("waits and succeeds", func(t *testing.T) {
		env.Settings.LockWait = 2 * time.Second
		lock, err := env.Store.Lock(cache.DerivedData, unit, 0)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() {
			time.Sleep(100 * time.Millisecond)
			lock.Release()
			close(done)
		}()
		defer func() { <-done }()

		r := run(env, RunRequest{Action: "build", Package: "One"})
		if !r.OK {
			t.Errorf("expected wait to succeed, got %+v", r)
		}
	})
}

func TestTurnLimitKeepsPartialResults(t *testing.T) {
	env := newEnv(t, `trap 'exit 65' TERM
echo "App.swift:3:4: error: broken"
echo "✘ Test a() recorded an issue at A.swift:1:2: no file"
echo "✘ Test a() failed after 0.1 seconds with 1 issue."
sleep 30 & wait`)
	s := &env.Settings
	s.MaxBuilds, s.SlotsDir, s.MaxTurn = 1, t.TempDir(), 400*time.Millisecond
	req := RunRequest{Action: "test", Package: "One"}
	r := run(env, req)
	if r.OK || r.ErrorCode != model.CodeTurnLimit || r.ExitCode != 76 || len(r.FailingTests) != 1 || len(r.Errors) != 1 || len(r.NextSteps) != 2 {
		t.Fatalf("machine limit: %+v", r)
	}
	req.Timeout, req.Reason = 500*time.Millisecond, "all tests"
	r = run(env, req)
	if r.OK || r.ErrorCode != model.CodeTimeout || r.ExitCode != 124 {
		t.Fatalf("explicit timeout: %+v", r)
	}
	req.DryRun, req.Reason = true, ""
	if r := run(env, req); !r.OK {
		t.Fatalf("dry run: %+v", r)
	}
}

func TestMaxTurnCapsTheProjectLimit(t *testing.T) {
	env := newEnv(t, "sleep 30 & wait")
	env.Settings.MaxBuilds, env.Settings.SlotsDir = 1, t.TempDir()
	for _, tc := range []struct {
		name, project string
		maxTurn       time.Duration
		code          model.ErrorCode
		line          string
	}{
		{"longer project limit is cut", "2500s", 300 * time.Millisecond, model.CodeTurnLimit,
			`[builds] max_turn limits this run to 300ms instead of 41m40s. For more time use --timeout 2500s --reason`},
		{"shorter project limit stays", "300ms", time.Minute, model.CodeTimeout, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env.Settings.MaxTurn = tc.maxTurn
			env.Project.SPM.Timeouts = map[string]string{"One": tc.project}
			var progress strings.Builder
			r := Execute(context.Background(), env, RunRequest{Action: "test", Package: "One"}, &progress)
			if r.ErrorCode != tc.code {
				t.Errorf("%+v", r)
			}
			if got := progress.String(); !strings.Contains(got, tc.line) || (tc.line == "" && strings.Contains(got, "max_turn")) {
				t.Errorf("progress: %s", got)
			}
		})
	}
}

func TestXtoolBuild(t *testing.T) {
	env := newEnv(t, "exit 1")
	xtool := filepath.Join(filepath.Dir(env.RepoRoot), "bin", "xtool")
	req := RunRequest{Action: ActionApp, Package: "One", Configuration: "release", IPA: true, ExtraArgs: []string{"-v"}}
	if r := run(env, req); r.OK || r.ErrorCode != model.CodeToolNotFound || len(r.NextSteps) == 0 {
		t.Errorf("without xtool: %+v", r)
	}

	write(t, xtool, "#!/bin/sh\nmkdir -p xtool/One.ipa; echo \"$*\" > args; echo Planning...; echo Wrote to \"$PWD/xtool/One.ipa\"\n")
	env.Settings.SPMBuildDir = config.SPMBuildDirCache // xtool cannot use it
	r := run(env, req)
	dir := filepath.Join(env.RepoRoot, "Packages", "One")
	if !r.OK || r.Operation != "xtool_build" || r.Target.Platform != config.PlatformIOSDevice || r.Paths.AppPath != filepath.Join(dir, "xtool", "One.ipa") || r.Paths.ScratchPath != "" {
		t.Errorf("%+v, target %+v, paths %+v", r, r.Target, r.Paths)
	}
	if args, _ := os.ReadFile(filepath.Join(dir, "args")); string(args) != "dev build --configuration release --ipa -v\n" {
		t.Errorf("arguments %q", args)
	}

	req.Triple = "arm64-apple-ios-simulator"
	if r := run(env, req); r.Target.Platform != config.PlatformIOSSimulator {
		t.Errorf("target %+v", r.Target)
	}
	write(t, xtool, "#!/bin/sh\necho Wrote to /does/not/exist\n")
	if r := run(env, req); r.OK || r.ErrorCode != model.CodeAppNotFound {
		t.Errorf("without an app: %+v", r)
	}
	write(t, xtool, "#!/bin/sh\necho \"$PWD/A.swift:3:4: error: no such thing\"; exit 1\n")
	if r := run(env, req); r.ErrorCode != model.CodeBuildFailed || len(r.Errors) != 1 || r.Errors[0].Line != 3 {
		t.Errorf("a compiler error: %+v", r)
	}
}

func TestTargetPlatformOfCrossBuild(t *testing.T) {
	env := newEnv(t, "true")
	for _, c := range []struct {
		triple, want string
		args         []string
	}{
		{triple: "arm64-apple-ios", want: "ios-device"},
		{triple: "arm64-apple-ios17.0-simulator", want: "ios-simulator"},
		{triple: "arm64-apple-ios17.0-macabi", want: "macos"},
		{args: []string{"--swift-sdk", "arm64-apple-macosx"}, want: "macos"},
		{args: []string{"--swift-sdk=arm64-apple-ios"}, want: "ios-device"},
		{args: []string{"--triple", "x86_64-unknown-linux-gnu"}, want: "linux"},
		{args: []string{"--triple=aarch64-unknown-linux-android28"}, want: "android"},
		// The triple decides the target, also with a Swift SDK.
		{triple: "arm64-apple-macosx", args: []string{"--swift-sdk", "my-sdk"}, want: "macos"},
		{triple: "arm64-apple-macosx", args: []string{"--triple", "arm64-apple-ios"}, want: "ios-device"},
		{args: []string{"--swift-sdk", "my-sdk"}, want: ""},
	} {
		r := run(env, RunRequest{Action: "build", Package: "One", Triple: c.triple, ExtraArgs: c.args, DryRun: true})
		if !r.OK || r.Target.Platform != c.want {
			t.Errorf("triple %q, args %v: %+v, want platform %q", c.triple, c.args, r.Target, c.want)
		}
	}
}
