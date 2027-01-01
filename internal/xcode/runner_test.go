package xcode

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MikeChongCan/super-build/internal/cache"
	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/slots"
)

func TestExactCacheLimit(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("SUPER_BUILD_CAS_LIMIT_GB", "1")
	t.Setenv("SUPER_BUILD_CAS_LIMIT_BYTES", "123456789")
	s, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	args := buildSettings(settingsParams{casLimitGB: s.Limits.CASLimitGB, casLimitBytes: s.CASLimitBytes})
	if !slices.Contains(args, "COMPILATION_CACHE_LIMIT_SIZE=123456789") {
		t.Fatal(args)
	}
}

func TestBuildSettings(t *testing.T) {
	p := settingsParams{worktree: "/private/var/wt", derivedData: "/dd", casPath: "/cas", casLimitGB: 2, prefixMapping: true, project: map[string]string{"B": "2", "A": "1"}}
	got := buildSettings(p)
	for _, want := range []string{
		"SUPER_BUILD_WORKTREE=/private/var/wt", "COMPILATION_CACHE_ENABLE_CACHING=YES", "COMPILATION_CACHE_CAS_PATH=/cas", "COMPILATION_CACHE_LIMIT_SIZE=2147483648",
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

// A project config may set everything except what buildSettings sets. Settings for the linker
// and the search paths are allowed there: they stop shared host tools.
func TestProjectCannotSetOwnedSettings(t *testing.T) {
	for _, mapping := range []bool{true, false} {
		for _, arg := range buildSettings(settingsParams{worktree: "/wt", derivedData: "/dd", casPath: "/cas", casLimitGB: 1, prefixMapping: mapping, linker: "/ld", hostToolsDir: "/t", cacheRemarks: true}) {
			name, _, _ := strings.Cut(arg, "=")
			if config.OwnsSetting(name) == slices.Contains(redirected, name) {
				t.Errorf("%s: owned %v", name, config.OwnsSetting(name))
			}
		}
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
	f.run(RunRequest{Action: "build", TrustMacros: new(true), TrustPlugins: new(true)})
	if n := len(f.calls("-resolvePackageDependencies")); n != 1 {
		t.Errorf("%d resolve steps", n)
	}
	if len(f.calls("-skipMacroValidation -skipPackagePluginValidation")) != 1 {
		t.Error("the trust flags did not arrive")
	}
}

func TestBuildSharesHostTools(t *testing.T) {
	f := newFixture(t, "exit 0")
	f.useRemotePackage()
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

// The compiler reads the checkout, not the pin. So every shared build looks at the checkout, also
// when the package graph is known.
func TestChangedCheckoutIsIsolated(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, dir string){
		"changed file": func(t *testing.T, dir string) { write(t, filepath.Join(dir, "Package.swift"), "// changed") },
		"new file":     func(t *testing.T, dir string) { write(t, filepath.Join(dir, "Sources", "new.swift"), "") },
		"ignored file": func(t *testing.T, dir string) { write(t, filepath.Join(dir, "Sources", "a.generated.swift"), "") },
		"other commit": func(t *testing.T, dir string) {
			if out, err := exec.Command("git", "-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "x").CombinedOutput(); err != nil {
				t.Fatalf("%s", out)
			}
		},
		"no repository": func(t *testing.T, dir string) {
			if err := os.Rename(filepath.Join(dir, ".git"), filepath.Join(filepath.Dir(dir), "old")); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, "exit 0")
			f.useRemotePackage()
			r := f.run(RunRequest{Action: "build"})
			if !r.OK || r.HostTools.State != model.HostToolsShared {
				t.Fatalf("%s %+v", r.Message, r.HostTools)
			}
			change(t, filepath.Join(r.Paths.DerivedData, "SourcePackages", "checkouts", "remote"))
			t.Setenv("GIT_DIR", filepath.Join(f.tmp, "remote", ".git")) // as in a git hook that starts a build
			r = f.run(RunRequest{Action: "build"})
			if !r.OK || r.HostTools.State != model.HostToolsIsolated || !strings.Contains(r.HostTools.Reason, "remote") {
				t.Errorf("%s %+v", r.Message, r.HostTools)
			}
			if n := len(f.calls("-resolvePackageDependencies")); n != 1 {
				t.Errorf("%d resolve steps: the second build must use the record", n)
			}
		})
	}
}

// A graph that was read from changed files must not be used after the files are right again.
func TestNoRecordFromAChangedCheckout(t *testing.T) {
	f := newFixture(t, "exit 0")
	f.useRemotePackage()
	t.Setenv("FAKE_DIRTY", "1")
	r := f.run(RunRequest{Action: "build"})
	if !r.OK || r.HostTools.State != model.HostToolsIsolated || !strings.Contains(r.HostTools.Reason, "remote") {
		t.Errorf("%+v", r.HostTools)
	}
	if _, found := readRecord(r.Paths.DerivedData); found {
		t.Error("the graph of a changed checkout was recorded")
	}
	t.Setenv("FAKE_DIRTY", "")
	if err := os.RemoveAll(filepath.Join(r.Paths.DerivedData, "SourcePackages", "checkouts")); err != nil {
		t.Fatal(err)
	}
	if r = f.run(RunRequest{Action: "build"}); r.HostTools.State != model.HostToolsShared {
		t.Errorf("after the checkout is right again: %+v", r.HostTools)
	}
}

// The probe for the platform is an xcodebuild call too, and it can resolve packages.
func TestPackageFlagsNeedAPlatform(t *testing.T) {
	for _, flag := range []string{"-onlyUsePackageVersionsFromResolvedFile", "-disableAutomaticPackageResolution", "-skipPackageUpdates", "-clonedSourcePackagesDirPath"} {
		f := newFixture(t, "exit 0")
		r := Execute(context.Background(), f.env, RunRequest{Action: "build", ExtraArgs: []string{flag, "x"}}, io.Discard)
		wantError(t, r, model.CodePlatform, model.ExitUsage)
		if len(r.Candidates) != len(config.Platforms) || exists(f.trace) {
			t.Errorf("%s: candidates %+v, calls %q", flag, r.Candidates, f.calls(""))
		}
	}
}

func TestPackageFlag(t *testing.T) {
	for arg, want := range map[string]string{
		"-packageCachePath": "-packageCachePath", "-scmProvider": "-scmProvider", "-IDEPackageAnything=YES": "-IDEPackageAnything=YES",
		"-skipPackagePluginValidation": "", "-only-testing:PackageTests": "", "PACKAGE=1": "", "-quiet": "",
	} {
		if got := packageFlag([]string{arg}); got != want {
			t.Errorf("packageFlag(%s) = %q", arg, got)
		}
	}
}

// With these arguments the caller forbids a change of the packages, and a resolve step could make one.
func TestCallerControlsPackages(t *testing.T) {
	for _, flag := range []string{"-onlyUsePackageVersionsFromResolvedFile", "-disableAutomaticPackageResolution", "-skipPackageUpdates"} {
		f := newFixture(t, "exit 0")
		f.useRemotePackage()
		r := f.run(RunRequest{Action: "build", ExtraArgs: []string{flag}})
		if !r.OK || r.HostTools.State != model.HostToolsIsolated || !strings.Contains(r.HostTools.Reason, flag) {
			t.Errorf("%s: %+v", flag, r.HostTools)
		}
		if n := len(f.calls("-resolvePackageDependencies")); n != 0 {
			t.Errorf("%s: %d resolve steps", flag, n)
		}
		if c := f.calls("COMPILATION_CACHE_CAS_PATH"); len(c) != 1 || strings.Count(c[0], flag) != 1 {
			t.Errorf("%s: %q", flag, c)
		}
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

func TestDryRunNeedsAPlatform(t *testing.T) {
	f := newFixture(t, "exit 0")
	r := Execute(context.Background(), f.env, RunRequest{Action: "build", DryRun: true}, io.Discard)
	wantError(t, r, model.CodePlatform, model.ExitUsage)
	if len(r.Candidates) != len(config.Platforms) || r.Candidates[0].Platform != config.PlatformMacOS {
		t.Errorf("candidates: %+v", r.Candidates)
	}
	if exists(f.env.Settings.CacheRoot) || exists(f.trace) {
		t.Error("the dry run created the cache folder or started xcodebuild")
	}
}

// The limit covers all child processes together, not each one.
func TestOneTimeLimit(t *testing.T) {
	f := newFixture(t, `sleep 1.2`)
	path := Selection{DeveloperDir: f.env.Settings.DeveloperDir}.Xcodebuild()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	write(t, path, strings.Replace(string(data), "case ", "case \" $* \" in *-resolvePackageDependencies*|*-showBuildSettings*) sleep 1.2 ;; esac\ncase ", 1))
	wantError(t, f.run(RunRequest{Action: "build", Timeout: 2 * time.Second}), model.CodeTimeout, model.ExitTimeout)

	r := Execute(context.Background(), f.env, RunRequest{Action: "build", Timeout: 500 * time.Millisecond}, io.Discard)
	wantError(t, r, model.CodeTimeout, model.ExitTimeout) // during the platform detection

	if err := os.MkdirAll(filepath.Join(f.tmp, "products", "App.app"), 0o755); err != nil {
		t.Fatal(err)
	}
	slow := func(ctx context.Context, _ LaunchRequest) (*model.RunInfo, error) {
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
		}
		return nil, errors.New("the launcher stopped")
	}
	wantError(t, f.run(RunRequest{Action: "run", Launcher: slow, Timeout: 5 * time.Second}), model.CodeTimeout, model.ExitTimeout)
}

func TestDestinationOfRun(t *testing.T) {
	f := newFixture(t, "exit 0")
	if err := os.MkdirAll(filepath.Join(f.tmp, "products", "App.app"), 0o755); err != nil {
		t.Fatal(err)
	}
	var got LaunchRequest
	run := func(platform, destination, device string) *model.Result {
		got = LaunchRequest{}
		return Execute(context.Background(), f.env, RunRequest{
			Action: "run", TargetRequest: TargetRequest{Platform: platform}, Destination: destination, Device: device,
			Launcher: func(_ context.Context, req LaunchRequest) (*model.RunInfo, error) {
				got = req
				return &model.RunInfo{PID: 1}, nil
			},
		}, io.Discard)
	}
	if r := run("", "platform=iOS Simulator, id=SIM-1", ""); !r.OK || got.Platform != config.PlatformIOSSimulator || got.Device != "SIM-1" {
		t.Errorf("%s: %+v", r.Message, got)
	}
	if r := run("", "platform=macOS,arch=arm64", ""); !r.OK || got.Platform != config.PlatformMacOS {
		t.Errorf("%s: %+v", r.Message, got)
	}
	for _, tc := range [][3]string{
		{"", "platform=iOS Simulator,name=iPhone 17", ""},
		{"", "generic/platform=iOS", ""},
		{"", "platform=tvOS Simulator,id=X", ""},
		{"macos", "platform=iOS,id=X", ""},
		{"", "platform=iOS,id=X", "Y"},
	} {
		wantError(t, run(tc[0], tc[1], tc[2]), model.CodeUsage, model.ExitUsage)
	}
	if r := run("", "platform=iOS Simulator,name=iPhone 17", ""); !strings.Contains(strings.Join(r.NextSteps, " "), "--device") {
		t.Errorf("next steps: %q", r.NextSteps)
	}
	f.env.Project.Schemes = map[string]config.Scheme{"App": {Platform: config.PlatformMacOS}}
	wantError(t, run("", "platform=iOS,id=X", ""), model.CodeUsage, model.ExitUsage)
}

func TestMoreThanOneApp(t *testing.T) {
	f := newFixture(t, "exit 0")
	two := func(a, b string) {
		var list []string
		for _, n := range []string{a, b} {
			list = append(list, fmt.Sprintf(`{"target":"%s","buildSettings":{"TARGET_BUILD_DIR":"%s","FULL_PRODUCT_NAME":"%s.app"}}`, n, f.tmp, n))
			if err := os.MkdirAll(filepath.Join(f.tmp, n+".app"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		write(t, filepath.Join(f.tmp, "settings.json"), "["+strings.Join(list, ",")+"]")
	}
	two("Other", "App")
	if r := f.run(RunRequest{Action: "app-path"}); !r.OK || r.Paths.AppPath != filepath.Join(f.tmp, "App.app") {
		t.Errorf("the target with the name of the scheme must win: %+v", r)
	}
	two("One", "Two")
	r := f.run(RunRequest{Action: "app-path"})
	wantError(t, r, model.CodeAmbiguous, model.ExitUsage)
	if len(r.Candidates) != 2 || !slices.Equal(r.Candidates[1].Flags(), []string{"--app-path", filepath.Join(f.tmp, "Two.app")}) {
		t.Errorf("candidates: %+v", r.Candidates)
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
	r := f.run(RunRequest{Action: "app-path"})
	wantError(t, r, model.CodeAppNotFound, model.ExitFailure)
	// xcodebuild creates the folder when it is missing, and then the cleanup would never delete it.
	if !exists(filepath.Join(r.Paths.DerivedData, ".super-build-owner")) {
		t.Error("app-path made a DerivedData folder without a marker")
	}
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
	r = f.run(RunRequest{Action: "run", Launcher: launcher, RunEnv: map[string]string{"B": "flag"}, RunArgs: []string{"x"}})
	if !r.OK || r.Run.PID != 7 || got.AppPath != app || got.Env["A"] != f.env.RepoRoot || got.Env["B"] != "flag" {
		t.Errorf("%+v, launch %+v", r, got)
	}
	r = f.run(RunRequest{Action: "run", Launcher: func(context.Context, LaunchRequest) (*model.RunInfo, error) { return nil, errors.New("no") }})
	wantError(t, r, model.CodeRunFailed, model.ExitFailure)
}

func TestRunLaunchDeadline(t *testing.T) {
	for _, tc := range []struct {
		name        string
		alone       bool
		timeout     time.Duration
		wantTimeout time.Duration
	}{
		{name: "machine limit only"},
		{name: "alone with machine limit", alone: true, wantTimeout: slots.DefaultAloneTimeout},
		{name: "explicit timeout", timeout: 20 * time.Minute, wantTimeout: 20 * time.Minute},
		{name: "alone with explicit timeout", alone: true, timeout: 20 * time.Minute, wantTimeout: 20 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, "exit 0")
			f.env.Settings.MaxBuilds, f.env.Settings.SlotsDir, f.env.Settings.MaxTurn = 1, t.TempDir(), 10*time.Minute
			write(t, filepath.Join(f.tmp, "products", "App.app", "x"), "")
			var called bool
			req := RunRequest{
				Action: "run", TargetRequest: TargetRequest{Platform: config.PlatformMacOS},
				Alone: tc.alone, Timeout: tc.timeout, TimeoutSet: tc.timeout > 0, Reason: "complete run",
				Launcher: func(ctx context.Context, _ LaunchRequest) (*model.RunInfo, error) {
					called = true
					deadline, ok := ctx.Deadline()
					if tc.wantTimeout == 0 {
						if ok {
							t.Errorf("machine limit reached launch: %v", deadline)
						}
					} else if remaining := time.Until(deadline); !ok || remaining > tc.wantTimeout || remaining < tc.wantTimeout-time.Minute {
						t.Errorf("launch deadline: %v, present %v; want about %v", remaining, ok, tc.wantTimeout)
					}
					return &model.RunInfo{}, nil
				},
			}
			r := Execute(context.Background(), f.env, req, io.Discard)
			if !r.OK || !called {
				t.Fatalf("result %+v; launcher called: %v", r, called)
			}
		})
	}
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

// Only a full disk makes a build wait for the cleanup. Otherwise it starts in the background.
func TestBuildCleansInTheBackground(t *testing.T) {
	f := newFixture(t, "exit 0")
	log := filepath.Join(f.tmp, "self.log")
	f.env.Self = filepath.Join(f.tmp, "self")
	// The rename makes the log appear with its content: a plain redirect creates an empty file first.
	write(t, f.env.Self, "#!/bin/sh\nsleep 0.3\necho \"$PWD $SUPER_BUILD_CACHE_ROOT $*\" >"+log+".new && mv "+log+".new "+log+"\n")
	started := func() string {
		for deadline := time.Now().Add(5 * time.Second); !exists(log) && time.Now().Before(deadline); {
			time.Sleep(10 * time.Millisecond)
		}
		data, _ := os.ReadFile(log)
		_ = os.Remove(log)
		return string(data)
	}
	old := func() string {
		dir, err := f.env.Store.Ensure(cache.DerivedData, "old", "")
		if err != nil {
			t.Fatal(err)
		}
		then := time.Now().Add(-30 * 24 * time.Hour)
		if err := os.Chtimes(filepath.Join(dir, ".super-build-owner"), then, then); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	build := func() {
		t.Helper()
		if r := f.run(RunRequest{Action: "build"}); !r.OK {
			t.Fatalf("%+v", r)
		}
	}

	t.Chdir(f.tmp)
	t.Setenv("SUPER_BUILD_CACHE_ROOT", "cache") // relative
	dir := old()
	build() // AutoClean is off in the fixture
	f.env.Settings.AutoClean = true
	f.env.Settings.Limits = config.Limits{MaxIdleDays: 14}
	if r := f.run(RunRequest{Action: "build", DryRun: true}); !r.OK || r.DryRun.PrunePlan != nil {
		t.Errorf("dry run: %+v", r.DryRun)
	}
	if exists(log) {
		t.Error("a cleanup started without need")
	}
	build()
	if exists(log) {
		t.Error("the build waited for the cleanup")
	}
	if got := started(); got != "/ "+filepath.Join(f.tmp, "cache")+" cache clean --if-due\n" {
		t.Errorf("started %q", got)
	}
	if !exists(dir) {
		t.Error("the build itself deleted a folder")
	}

	// Growth should start the same background command without blocking the build.
	f.env.Settings.Limits.MaxTotalGB = 10
	f.env.Free = func(string) int64 { return 20 << 30 }
	if _, err := f.env.Store.Prune(cache.PruneOptions{
		Force: true, Now: time.Now().Add(-15 * time.Minute), Limits: f.env.Settings.Limits, Free: f.env.Free,
	}); err != nil {
		t.Fatal(err)
	}
	dir = old()
	f.env.Free = func(string) int64 { return 9 << 30 }
	build()
	if !exists(dir) {
		t.Error("growth triggered a cleanup before the build")
	}
	if got := started(); got != "/ "+filepath.Join(f.tmp, "cache")+" cache clean --if-due\n" {
		t.Errorf("after disk usage grew, started %q", got)
	}

	f.env.Settings.Limits.MinFreeGB = 10 // the injected reading is 9 GiB
	build()
	if exists(dir) {
		t.Error("the build did not make space on a full disk")
	}
	time.Sleep(500 * time.Millisecond)
	if exists(log) {
		t.Error("a second cleanup started right after the first")
	}
}

// The build has a slot, and the app that it starts does not need one.
func TestRunGivesTheSlotBack(t *testing.T) {
	f := newFixture(t, `echo "$SUPER_BUILD_SLOT|$TEST_RUNNER_SUPER_BUILD_SLOT" > "$TRACE.slot"`)
	f.env.Settings.MaxBuilds, f.env.Settings.SlotsDir = 1, filepath.Join(f.tmp, "slots")
	write(t, filepath.Join(f.tmp, "products", "App.app", "x"), "")
	started := false
	r := f.run(RunRequest{Action: "run", Launcher: func(ctx context.Context, _ LaunchRequest) (*model.RunInfo, error) {
		started = true
		s, err := slots.Status(ctx, f.env.Settings.SlotsDir, 1)
		if err != nil || len(s.Running) != 0 {
			t.Errorf("the slot is still in use: %+v, %v", s, err)
		}
		return &model.RunInfo{}, nil
	}})
	if !r.OK || !started {
		t.Fatalf("%+v", r)
	}
	data, _ := os.ReadFile(f.trace + ".slot")
	if want := f.env.RepoRoot + "|" + f.env.RepoRoot + "\n"; string(data) != want {
		t.Errorf("the build has the variables %q, want %q", data, want)
	}
}

func TestActionsWithASlot(t *testing.T) {
	want := map[string]bool{"build": true, "test": true, "build-for-testing": true, "test-without-building": true, "run": true}
	for _, action := range Actions {
		if got := (RunRequest{Action: action}).needsSlot(); got != want[action] {
			t.Errorf("%s: %v", action, got)
		}
	}
}

func TestTurnLimitKeepsPartialResults(t *testing.T) {
	f := newFixture(t, `trap 'exit 65' TERM
echo "App.swift:3:4: error: broken"
echo "✘ Test a() recorded an issue at A.swift:1:2: no file"
echo "✘ Test a() failed after 0.1 seconds with 1 issue."
sleep 30 & wait`)
	s := &f.env.Settings
	s.MaxBuilds, s.SlotsDir, s.MaxTurn = 1, t.TempDir(), 400*time.Millisecond
	req := RunRequest{Action: "test"}
	r := f.run(req)
	if r.OK || r.ErrorCode != model.CodeTurnLimit || r.ExitCode != 76 || len(r.FailingTests) != 1 || len(r.Errors) != 1 || len(r.NextSteps) != 2 {
		t.Fatalf("machine limit: %+v", r)
	}
	req.Timeout, req.Reason = 500*time.Millisecond, "all tests"
	r = f.run(req)
	if r.OK || r.ErrorCode != model.CodeTimeout || r.ExitCode != 124 {
		t.Fatalf("explicit timeout: %+v", r)
	}
	req.DryRun, req.Reason = true, ""
	if r := f.run(req); !r.OK {
		t.Fatalf("dry run: %+v", r)
	}
}

func TestTurnLimitSkipsActionsWithoutSlots(t *testing.T) {
	f := newFixture(t, "exit 0")
	f.env.Settings.MaxBuilds, f.env.Settings.MaxTurn = 1, time.Millisecond
	write(t, filepath.Join(f.tmp, "products", "App.app", "x"), "")
	for _, action := range []string{"clean", "app-path", "build"} {
		var progress strings.Builder
		req := RunRequest{Action: action, DryRun: action == "build", Timeout: time.Minute, TargetRequest: TargetRequest{Platform: "macos"}}
		r := Execute(context.Background(), f.env, req, &progress)
		if !r.OK || strings.Contains(progress.String(), "max_turn") {
			t.Errorf("%s: %+v, progress %s", action, r, progress.String())
		}
	}
}

func TestCurrentLimitsKeepsLastValidSet(t *testing.T) {
	for _, e := range config.EnvInfos {
		t.Setenv(e.Name, "")
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	read := currentLimits(slots.Limits{Max: 1})
	for _, tc := range []struct {
		turn         string
		limits, want slots.Limits
	}{
		{"30m", slots.Limits{Max: 2, ExtraBuilds: 3, MaxPerProject: 4}, slots.Limits{Max: 2, ExtraBuilds: 3, MaxPerProject: 4}},
		{"bad", slots.Limits{Max: 3, ExtraBuilds: 5, MaxPerProject: 6}, slots.Limits{Max: 2, ExtraBuilds: 3, MaxPerProject: 4}},
		{"0", slots.Limits{Max: 4, ExtraBuilds: 0, MaxPerProject: 1}, slots.Limits{Max: 4, ExtraBuilds: 0, MaxPerProject: 1}},
	} {
		write(t, config.UserFile(os.Getenv), fmt.Sprintf("[builds]\nmax_parallel = %d\nextra_builds = %d\nmax_per_project = %d\nmax_turn = %q", tc.limits.Max, tc.limits.ExtraBuilds, tc.limits.MaxPerProject, tc.turn))
		if got := read(); got != tc.want {
			t.Errorf("max_turn %s: got %+v, want %+v", tc.turn, got, tc.want)
		}
	}
}
