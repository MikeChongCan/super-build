// Package spm builds and tests Swift packages with the same Xcode, logs and output as xcode builds.
package spm

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/MikeChongCan/super-build/internal/cache"
	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/logparse"
	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/paths"
	"github.com/MikeChongCan/super-build/internal/proc"
	"github.com/MikeChongCan/super-build/internal/slots"
	"github.com/MikeChongCan/super-build/internal/xcode"
)

// RunRequest is one `super-build spm` command.
type RunRequest struct {
	Action      string // build, test or app
	Package     string
	PackagePath string
	LogPath     string
	Target      string
	Filter      string
	Skip        string
	Triple      string
	BuildSystem string
	Jobs        int
	Timeout     time.Duration // for the work, without the time in the line for a slot
	TimeoutSet  bool
	Reason      string
	WaitTimeout time.Duration // for the line; 0: no limit
	Alone       bool          // no other build runs at the same time
	ExtraArgs   []string
	DryRun      bool

	// For the action app.
	Configuration string
	IPA           bool
	Sign          bool
}

// ListPackages returns the package names in packages_dir, sorted.
func ListPackages(env *xcode.Env) []string {
	names := []string{}
	if dir := env.Project.SPM.PackagesDir; dir != "" {
		entries, _ := os.ReadDir(filepath.Join(env.RepoRoot, dir))
		for _, e := range entries {
			if isPackage(filepath.Join(env.RepoRoot, dir, e.Name())) {
				names = append(names, e.Name())
			}
		}
	}
	return names
}

func isPackage(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "Package.swift"))
	return err == nil
}

// findPackage returns the package folder: --package-path, then --package in packages_dir, then a
// package in the repository root, then the only package in packages_dir.
func findPackage(env *xcode.Env, req RunRequest) (string, error) {
	var dir string
	switch {
	case req.PackagePath != "" && req.Package != "":
		return "", model.Errorf(model.CodeUsage, "--package and --package-path cannot be used together")
	case req.PackagePath != "":
		dir = req.PackagePath
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(env.RepoRoot, dir)
		}
	case req.Package != "":
		if env.Project.SPM.PackagesDir == "" {
			return "", model.Errorf(model.CodePackageNotFound, "--package needs packages_dir in [spm] of .super-build.toml").
				Steps("Pass --package-path DIR", "Add [spm] packages_dir = \"DIR\" to .super-build.toml")
		}
		dir = filepath.Join(env.RepoRoot, env.Project.SPM.PackagesDir, req.Package)
	case isPackage(env.RepoRoot):
		dir = env.RepoRoot
	default:
		names := ListPackages(env)
		if len(names) == 1 {
			dir = filepath.Join(env.RepoRoot, env.Project.SPM.PackagesDir, names[0])
			break
		}
		if len(names) == 0 {
			return "", model.Errorf(model.CodePackageNotFound, "no Package.swift in %s", env.RepoRoot).Steps("Pass --package-path DIR")
		}
		e := model.Errorf(model.CodeAmbiguous, "found %d packages; pass --package", len(names))
		for _, n := range names {
			e.Candidates = append(e.Candidates, model.Candidate{Package: n})
		}
		return "", e
	}
	dir = paths.AbsReal(dir)
	if !isPackage(dir) {
		return "", model.Errorf(model.CodePackageNotFound, "no Package.swift in %s", dir)
	}
	return dir, nil
}

// Execute runs `swift build`, `swift test` or `xtool dev build`. Progress lines go to progress.
func Execute(ctx context.Context, env *xcode.Env, req RunRequest, progress io.Writer) *model.Result {
	start := time.Now()
	res := model.NewResult(operationName(req))
	res.Timing = &model.TimingInfo{StartedAt: start.Format(time.RFC3339)}
	env.WarnSettings(progress)
	res.Hints = append(res.Hints, env.Settings.Warnings...)
	if err := execute(ctx, env, req, progress, start, res); err != nil {
		res.Fail(err)
	}
	res.Timing.DurationMS = time.Since(start).Milliseconds()
	return res
}

func execute(ctx context.Context, env *xcode.Env, req RunRequest, progress io.Writer, start time.Time, res *model.Result) error {
	dir, err := findPackage(env, req)
	if err != nil {
		return err
	}
	t, err := findTool(env, req)
	if err != nil {
		return err
	}
	name := filepath.Base(dir)
	unit := xcode.LogUnit("spm", dir)

	// xtool always builds in the folder .build of the package.
	useCache := env.Settings.SPMBuildDir == config.SPMBuildDirCache && !hasPathFlag(req.ExtraArgs) && req.Action != ActionApp
	if useCache && env.Settings.DerivedData != "" {
		useCache = false
		fmt.Fprintf(progress, "super-build: note: SUPER_BUILD_DERIVED_DATA is set, so SwiftPM keeps using %s\n", filepath.Join(dir, ".build"))
	}
	var scratchPath string
	if useCache {
		// SwiftPM can delete everything inside its scratch folder, so keep it below the unit marker.
		scratchPath = filepath.Join(env.Store.Path(cache.DerivedData, unit), "build")
		oldBuild := filepath.Join(dir, ".build")
		if _, err := os.Lstat(oldBuild); err == nil {
			fmt.Fprintf(progress, "super-build: note: %s is no longer used by super-build; delete it if nothing else needs it\n", oldBuild)
		}
	}

	argv := append(t.argv, arguments(req, scratchPath)...)
	res.Target = &model.TargetInfo{Package: name, Platform: t.platform, Configuration: req.Configuration, XcodeVersion: t.sel.Version, DeveloperDir: t.sel.DeveloperDir}
	res.Paths = &model.PathsInfo{RepoRoot: env.RepoRoot, ScratchPath: scratchPath}
	if req.DryRun {
		res.DryRun = &model.DryRunInfo{Command: argv}
		if useCache && cleansNow(env) {
			plan, err := env.Store.Prune(cache.PruneOptions{Limits: env.Settings.Limits, DryRun: true})
			if err != nil {
				return err
			}
			res.DryRun.PrunePlan = plan
		}
		res.OK = true
		return nil
	}

	var projectLimit time.Duration
	if req.Action == "test" {
		projectLimit = env.Project.SPM.Timeout(name)
	}
	turn, err := slots.DecideTurn(&env.Settings, slots.TurnInput{Timeout: req.Timeout, TimeoutSet: req.TimeoutSet, Reason: req.Reason, Alone: req.Alone, ProjectLimit: projectLimit})
	if err != nil {
		return err
	}
	turn.Announce(progress)

	// Before the slot: a second build of this package fails now, and not after a long time in line.
	if useCache || req.Action == ActionApp { // two runs of xtool would write the same app
		ddLock, err := env.Store.Lock(cache.DerivedData, unit, env.Settings.LockWait)
		if err != nil {
			return err
		}
		defer ddLock.Release()
	}

	// Two complete test runs at the same time make tests with time limits fail.
	if req.Action == "test" && req.Filter == "" && !contains(req.ExtraArgs, "--filter") {
		lock, err := env.Store.LockMachine("spm-test", "the complete swift test run", 0)
		if err != nil {
			return err
		}
		defer lock.Release()
	}

	waiting := time.Now()
	slot, err := env.TakeSlot(ctx, strings.ReplaceAll(operationName(req), "_", " "), req.WaitTimeout, req.Alone, turn, progress)
	if err != nil {
		res.Timing.WaitedMS = time.Since(waiting).Milliseconds()
		return err
	}
	defer slot.Release()
	if slot != nil {
		res.Timing.WaitedMS = slot.Waited.Milliseconds()
	}
	ctx, cancel := turn.WithTimeLimit(ctx, t.name)
	defer cancel()

	if useCache {
		// After the build, so that both do not use the disk at the same time.
		defer cleanLater(env, progress)
		if cleansNow(env) {
			rep, err := env.Store.Prune(cache.PruneOptions{Limits: env.Settings.Limits})
			if err != nil {
				return err
			}
			if n := len(rep.Actions) + rep.ActionsOmitted; n > 0 {
				fmt.Fprintf(progress, "super-build: cleaned %d old cache items, %d MB\n", n, rep.FreedBytes>>20)
			}
			res.Hints = append(res.Hints, rep.Warnings...)
		}
		if _, err := env.Store.Ensure(cache.DerivedData, unit, env.RepoRoot); err != nil {
			return err
		}
	}

	lock, err := env.Store.LockShared(cache.Logs, unit, max(env.Settings.LockWait, 5*time.Second))
	if err != nil {
		return err
	}
	defer lock.Release()
	logPath := req.LogPath
	if logPath == "" {
		logPath, err = env.Store.NewLog(unit, dir, name+"-"+req.Action, start)
	} else {
		logPath, err = filepath.Abs(logPath)
	}
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return model.Errorf(model.CodeUsage, "create the log folder: %v", err)
	}
	logFile, err := os.Create(logPath)
	if err != nil {
		return model.Errorf(model.CodeUsage, "create the log file: %v", err)
	}
	defer logFile.Close()
	res.Paths.RawLogPath = logPath
	fmt.Fprintf(progress, "super-build: log %s\nsuper-build: %s, package %s\n", logPath, t.name, name)

	parser := logparse.New(logparse.Options{RepoRoot: env.RepoRoot, TailLines: env.Settings.TailLines})
	command, args := slot.Command(argv[0], argv[1:])
	run, runErr, logErr := logparse.Run(ctx, parser, logFile, proc.RunOptions{
		Name: command, Args: args, Dir: dir, Env: append(xcode.EnvWithDeveloperDir(nil, t.sel.DeveloperDir), slot.Env()...),
	})
	parser.ApplyToResult(res, run.ExitCode)
	res.ExitCode = run.ExitCode
	res.OK = run.ExitCode == 0

	openLog := "less " + logPath
	switch {
	case runErr != nil || run.TimedOut:
		return xcode.ChildError(ctx, t.name, run, runErr)
	case run.ExitCode != 0 && req.Action == "test" && res.Summary.TestsFailed > 0:
		return model.Errorf(model.CodeTestFailed, "%d of %d tests failed", res.Summary.TestsFailed, res.Summary.TestsTotal).
			Steps("Fix the problems in `failing_tests`", openLog)
	case run.ExitCode != 0 && req.Action == "test":
		return model.Errorf(model.CodeTestFailed, "the test run failed with %d errors", res.Summary.ErrorCount).
			Steps("Fix the problems in `errors`", openLog)
	case run.ExitCode != 0:
		return model.Errorf(model.CodeBuildFailed, "the build failed with %d errors", res.Summary.ErrorCount).
			Steps("Fix the problems in `errors`", openLog)
	case logErr != nil:
		return model.Errorf(model.CodeLogWriteFailed, "write the raw log: %v", logErr)
	case req.Action == "test" && parser.Unfinished() > 0:
		// swift test takes the exit code of the test process. It is 0 when a test calls exit(0).
		return model.Errorf(model.CodeTestFailed, "the test process ended before all tests ran, with exit code 0: %d tests reported a result", res.Summary.TestsTotal).
			Steps("Find the test that ends the process, for example with exit(0): it is one of those that started and have no result", openLog)
	}
	if req.Action == ActionApp {
		if res.Paths.AppPath, err = builtApp(logPath, dir); err != nil {
			res.OK = false
			return err
		}
	}
	return nil
}

func operationName(req RunRequest) string {
	if req.Action == ActionApp {
		return "xtool_build"
	}
	return "spm_" + req.Action
}

func arguments(req RunRequest, scratchPath string) []string {
	if req.Action == ActionApp {
		return appArguments(req)
	}
	var out []string
	if scratchPath != "" {
		out = append(out, "--scratch-path", scratchPath)
	}
	for _, f := range [][2]string{
		{"--target", req.Target}, {"--filter", req.Filter}, {"--skip", req.Skip},
		{"--triple", req.Triple}, {"--build-system", req.BuildSystem},
	} {
		if f[1] != "" {
			out = append(out, f[0], f[1])
		}
	}
	if req.Jobs > 0 {
		out = append(out, "--jobs", strconv.Itoa(req.Jobs))
	}
	return append(out, req.ExtraArgs...)
}

func hasPathFlag(args []string) bool {
	for _, flag := range []string{"--scratch-path", "--build-path", "--package-path"} {
		if contains(args, flag) {
			return true
		}
	}
	return false
}

func cleansNow(env *xcode.Env) bool {
	return env.Settings.AutoClean && env.Store.LowDisk(env.Settings.Limits)
}

func cleanLater(env *xcode.Env, progress io.Writer) {
	if !env.Settings.AutoClean || env.Self == "" || !env.Store.PruneDue(time.Now()) {
		return
	}
	if err := proc.StartDetached(config.AbsoluteEnv(os.Environ()), env.Self, "cache", "clean", "--if-due"); err != nil {
		fmt.Fprintf(progress, "super-build: the cleanup did not start: %v\n", err)
	}
}

func contains(args []string, flag string) bool {
	for _, a := range args {
		if a == flag || strings.HasPrefix(a, flag+"=") {
			return true
		}
	}
	return false
}
