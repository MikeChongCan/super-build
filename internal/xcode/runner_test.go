package xcode

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MikeChongCan/super-build/internal/cache"
	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/model"
)

func TestBuildSettings(t *testing.T) {
	p := settingsParams{worktree: "/private/var/wt", derivedData: "/dd", casPath: "/cas", casLimitGB: 2, prefixMapping: true, project: map[string]string{"B": "2", "A": "1"}}
	got := buildSettings(p)
	for _, want := range []string{
		"COMPILATION_CACHE_ENABLE_CACHING=YES", "COMPILATION_CACHE_CAS_PATH=/cas", "COMPILATION_CACHE_LIMIT_SIZE=2147483648",
		"SWIFT_ENABLE_PREFIX_MAPPING=YES", "CLANG_ENABLE_PREFIX_MAPPING=YES", "COMPILER_INDEX_STORE_ENABLE=NO",
		"SWIFT_OTHER_PREFIX_MAPPINGS=$(inherited) /private/var/wt=/^wt /var/wt=/^wt /dd=/^dd",
	} {
		if !slices.Contains(got, want) {
			t.Errorf("missing %s in\n%s", want, strings.Join(got, "\n"))
		}
	}
	if n := len(got); got[n-2] != "A=1" || got[n-1] != "B=2" {
		t.Errorf("the project settings must be last: %v", got[n-2:])
	}
	if text := strings.Join(got, "\n"); strings.Contains(text, "ALTERNATE_LINKER_PATH") {
		t.Error("host tools are redirected without a linker")
	}

	p.prefixMapping, p.linker, p.hostToolsDir = false, "/tools/ld", "/tools/key"
	text := strings.Join(buildSettings(p), "\n")
	if strings.Contains(text, "/^wt") || !strings.Contains(text, "SWIFT_ENABLE_PREFIX_MAPPING=NO") {
		t.Errorf("mapping is still on:\n%s", text)
	}
	if !strings.Contains(text, "SUPER_BUILD_HOST_DIR_com_apple_product_type_tool_host_build=/tools/key") {
		t.Errorf("no host tools folder:\n%s", text)
	}
}

func TestDestination(t *testing.T) {
	for _, tc := range []struct{ platform, arch, device, want string }{
		{config.PlatformMacOS, "x86_64", "", "platform=macOS,arch=x86_64"},
		{config.PlatformIOSSimulator, "", "", "generic/platform=iOS Simulator"},
		{config.PlatformIOSSimulator, "", "UDID", "platform=iOS Simulator,id=UDID"},
		{config.PlatformIOSDevice, "", "", "generic/platform=iOS"},
		{config.PlatformIOSDevice, "", "Test iPhone", "platform=iOS,name=Test iPhone"},
		{config.PlatformIOSDevice, "", "00000000-0000000000000000", "platform=iOS,id=00000000-0000000000000000"},
	} {
		got := destinationFor(tc.platform, tc.arch, tc.device)
		if got != tc.want || platformOf(got) != tc.platform {
			t.Errorf("destinationFor(%+v) = %s, platform %s", tc, got, platformOf(got))
		}
	}
}

func TestBuildSuccess(t *testing.T) {
	f := newFixture(t, `echo CompilationCacheMetrics; echo "note: 3 hits / 4 cacheable tasks (75%)"; echo "App.swift:1:1: warning: old"; exit 0`)
	r := f.run(RunRequest{Action: "build", ExtraArgs: []string{"-quiet"}})
	if !r.OK || r.ExitCode != 0 || r.Cache == nil || r.Cache.Hits != 3 || *r.Cache.HitRatePct != 75 {
		t.Fatalf("%+v cache %+v", r, r.Cache)
	}
	if r.HostTools == nil || r.HostTools.State != model.HostToolsUnused || r.HostTools.Reason == "" {
		t.Errorf("host tools: %+v", r.HostTools)
	}
	if data, err := os.ReadFile(r.Paths.RawLogPath); err != nil || !strings.Contains(string(data), "3 hits") {
		t.Errorf("raw log: %s, %v", data, err)
	}
	build := f.calls("-quiet")
	if len(build) != 1 || !strings.HasSuffix(build[0], " -quiet build") || !strings.Contains(build[0], "-project App.xcodeproj -scheme App -derivedDataPath "+r.Paths.DerivedData) {
		t.Errorf("calls: %q", build)
	}
	if strings.Contains(build[0], "-skipMacroValidation") {
		t.Error("macros are trusted without a request")
	}

	// Nothing changed, so the second build does not resolve the packages again.
	f.run(RunRequest{Action: "build", TrustMacros: true, TrustPlugins: true})
	if n := len(f.calls("-resolvePackageDependencies")); n != 1 {
		t.Errorf("%d resolve steps", n)
	}
	if len(f.calls("-skipMacroValidation -skipPackagePluginValidation")) != 1 {
		t.Error("the trust flags did not arrive")
	}
}

func TestBuildSharesHostTools(t *testing.T) {
	f := newFixture(t, "exit 0")
	write(t, filepath.Join(f.tmp, "state.json"), stateJSON(7, remote))
	target, err := ResolveTarget(f.env, TargetRequest{})
	if err != nil {
		t.Fatal(err)
	}
	write(t, resolvedPath(target.Container), pinsJSON("remote", "abc"))
	r := f.run(RunRequest{Action: "build"})
	if !r.OK || r.HostTools.State != model.HostToolsShared || !exists(r.HostTools.Dir) {
		t.Fatalf("%s %+v", r.Message, r.HostTools)
	}
	build := f.calls("COMPILATION_CACHE_CAS_PATH")
	if len(build) != 1 || !strings.Contains(build[0], "-onlyUsePackageVersionsFromResolvedFile") || !strings.Contains(build[0], "="+r.HostTools.Dir) {
		t.Errorf("calls: %q", build)
	}
	f.run(RunRequest{Action: "clean"})
	if clean := f.calls(" clean"); len(clean) != 1 || strings.Contains(clean[0], r.HostTools.Dir) {
		t.Errorf("clean must not see the shared folder: %q", clean)
	}
}

func TestBuildErrors(t *testing.T) {
	f := newFixture(t, `case "$MODE" in
fail) echo "/^wt/App.swift:3:4: error: broken"; exit 65 ;;
trust) echo "p: error: Macro “M” from package “p” must be enabled before it can be used"; exit 65 ;;
test) echo "✘ Test a() recorded an issue at A.swift:1:2: no file /^wt/x"; echo "✘ Test a() failed after 0.1 seconds with 1 issue."; exit 65 ;;
hang) trap 'exit 143' TERM; sleep 30 & wait ;;
esac`)
	t.Setenv("MODE", "fail")
	r := f.run(RunRequest{Action: "build"})
	wantError(t, r, model.CodeBuildFailed, 65)
	if len(r.Errors) != 1 || r.Errors[0].File != "App.swift" || r.Errors[0].Line != 3 {
		t.Errorf("errors: %+v", r.Errors)
	}

	t.Setenv("MODE", "trust")
	r = f.run(RunRequest{Action: "build"})
	wantError(t, r, model.CodeMacroNotTrusted, 65)
	if !slices.Contains(r.RetryFlags, "--skip-macro-validation") {
		t.Errorf("retry flags: %v", r.RetryFlags)
	}

	t.Setenv("MODE", "test")
	r = f.run(RunRequest{Action: "test"})
	wantError(t, r, model.CodeTestFailed, 65)
	if !strings.Contains(strings.Join(r.NextSteps, "\n"), "prefix_mapping = false") {
		t.Errorf("no #filePath advice: %q", r.NextSteps)
	}

	t.Setenv("MODE", "hang")
	wantError(t, f.run(RunRequest{Action: "build", Timeout: time.Second}), model.CodeTimeout, model.ExitTimeout)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(500*time.Millisecond, cancel)
	r = Execute(ctx, f.env, RunRequest{Action: "build", TargetRequest: TargetRequest{Platform: "macos"}}, os.Stderr)
	if r.OK || r.ErrorCode != model.CodeCancelled || r.ExitCode == 0 {
		t.Errorf("cancel: %+v", r)
	}

	if err := os.Remove(Selection{DeveloperDir: f.env.Settings.DeveloperDir}.Xcodebuild()); err != nil {
		t.Fatal(err)
	}
	wantError(t, f.run(RunRequest{Action: "build"}), model.CodeXcodeNotFound, model.ExitUsage)
}

func TestBusyWorktree(t *testing.T) {
	f := newFixture(t, "exit 0")
	f.lockDerivedData()
	wantError(t, f.run(RunRequest{Action: "build"}), model.CodeBusy, model.ExitLockBusy)
	if calls := f.calls(""); len(calls) != 0 && calls[0] != "" {
		t.Errorf("xcodebuild ran: %q", calls)
	}
	// A dry run needs no lock.
	if r := f.run(RunRequest{Action: "build", DryRun: true}); !r.OK || r.DryRun == nil {
		t.Errorf("dry run: %+v", r)
	}
}

func TestDryRunChangesNothing(t *testing.T) {
	f := newFixture(t, "exit 0")
	r := f.run(RunRequest{Action: "build", DryRun: true})
	if !r.OK || !slices.Contains(r.DryRun.Command, "SWIFT_ENABLE_COMPILE_CACHE=YES") {
		t.Fatalf("%+v", r)
	}
	if exists(f.env.Settings.CacheRoot) {
		t.Error("the dry run created the cache folder")
	}
}

func TestSpacesInThePath(t *testing.T) {
	f := newFixture(t, "exit 0")
	f.env.RepoRoot = filepath.Join(f.tmp, "my repo")
	write(t, filepath.Join(f.env.RepoRoot, ".git"), "x")
	makeProject(t, filepath.Join(f.env.RepoRoot, "App.xcodeproj"), "App")
	wantError(t, f.run(RunRequest{Action: "build"}), model.CodePathHasSpace, model.ExitUsage)
	off := false
	f.env.Project.Schemes = map[string]config.Scheme{"App": {PrefixMapping: &off}}
	if r := f.run(RunRequest{Action: "build"}); !r.OK {
		t.Errorf("without mapping a space is fine: %s", r.Message)
	}
}

func TestPlatformIsDetectedOnce(t *testing.T) {
	f := newFixture(t, "exit 0")
	for range 2 {
		r := Execute(context.Background(), f.env, RunRequest{Action: "build"}, os.Stderr)
		if !r.OK || r.Target.Platform != config.PlatformMacOS {
			t.Fatalf("%+v", r)
		}
	}
	calls := f.calls("-showBuildSettings")
	if len(calls) != 1 || !strings.Contains(calls[0], "-derivedDataPath "+f.env.Settings.CacheRoot) {
		t.Errorf("%q", calls)
	}
}

func TestAppPathAndRun(t *testing.T) {
	f := newFixture(t, "exit 0")
	wantError(t, f.run(RunRequest{Action: "app-path"}), model.CodeAppNotFound, model.ExitFailure)
	app := filepath.Join(f.tmp, "products", "App.app")
	if err := os.MkdirAll(app, 0o755); err != nil {
		t.Fatal(err)
	}
	if r := f.run(RunRequest{Action: "app-path"}); !r.OK || r.Paths.AppPath != app {
		t.Errorf("%+v", r)
	}

	f.env.Project.Schemes = map[string]config.Scheme{"App": {LaunchEnv: map[string]string{"A": "{{worktree}}", "B": "config"}}}
	var got LaunchRequest
	launcher := func(_ context.Context, req LaunchRequest) (*model.RunInfo, error) {
		got = req
		return &model.RunInfo{PID: 7}, nil
	}
	r := f.run(RunRequest{Action: "run", Launcher: launcher, RunEnv: map[string]string{"B": "flag"}, RunArgs: []string{"x"}})
	if !r.OK || r.Run.PID != 7 || got.AppPath != app || got.Env["A"] != f.env.RepoRoot || got.Env["B"] != "flag" {
		t.Errorf("%+v, launch %+v", r, got)
	}
	r = f.run(RunRequest{Action: "run", Launcher: func(context.Context, LaunchRequest) (*model.RunInfo, error) { return nil, errors.New("no") }})
	wantError(t, r, model.CodeRunFailed, model.ExitFailure)
}

// Two builds of different worktrees hold the compilation cache at the same time, and the cleanup
// cannot take it from them.
func TestBuildHoldsTheSharedCache(t *testing.T) {
	f := newFixture(t, `touch "$READY"; while [ ! -f "$GO" ]; do sleep 0.02; done`)
	ready, goOn := filepath.Join(f.tmp, "ready"), filepath.Join(f.tmp, "go")
	t.Setenv("READY", ready)
	t.Setenv("GO", goOn)
	done := make(chan *model.Result)
	go func() { done <- f.run(RunRequest{Action: "build"}) }()
	for deadline := time.Now().Add(10 * time.Second); !exists(ready) && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if lock, err := f.env.Store.Lock(cache.CAS, cache.CASName, 0); err == nil {
		lock.Release()
		t.Error("the compilation cache is not locked during a build")
	}
	if lock, err := f.env.Store.LockShared(cache.CAS, cache.CASName, 0); err != nil {
		t.Errorf("another build cannot use the cache: %v", err)
	} else {
		lock.Release()
	}
	write(t, goOn, "")
	if r := <-done; !r.OK {
		t.Errorf("%+v", r)
	}
}
