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
	"github.com/MikeChongCan/super-build/internal/logparse"
	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/paths"
	"github.com/MikeChongCan/super-build/internal/proc"
	"github.com/MikeChongCan/super-build/internal/xcode"
)

// RunRequest is one `super-build spm` command.
type RunRequest struct {
	Action      string // build or test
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
	WaitTimeout time.Duration // for the line; 0: no limit
	Alone       bool          // no other build runs at the same time
	ExtraArgs   []string
	DryRun      bool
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

// Execute runs `swift build` or `swift test`. Progress lines go to progress.
func Execute(ctx context.Context, env *xcode.Env, req RunRequest, progress io.Writer) *model.Result {
	start := time.Now()
	res := model.NewResult("spm_" + req.Action)
	res.Timing = &model.TimingInfo{StartedAt: start.Format(time.RFC3339)}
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
	sel, err := xcode.SelectXcode(env)
	if err != nil {
		return err
	}
	name := filepath.Base(dir)
	argv := append([]string{"xcrun", "swift", req.Action}, arguments(req)...)
	timeout := req.Timeout
	if timeout == 0 && req.Action == "test" {
		timeout = env.Project.SPM.Timeout(name)
	}
	res.Target = &model.TargetInfo{Package: name, Platform: "macos", XcodeVersion: sel.Version, DeveloperDir: sel.DeveloperDir}
	res.Paths = &model.PathsInfo{RepoRoot: env.RepoRoot}
	if req.DryRun {
		res.OK = true
		res.DryRun = &model.DryRunInfo{Command: argv}
		return nil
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
	slot, err := env.TakeSlot(ctx, "spm "+req.Action, req.WaitTimeout, req.Alone, progress)
	if err != nil {
		res.Timing.WaitedMS = time.Since(waiting).Milliseconds()
		return err
	}
	defer slot.Release()
	if slot != nil {
		res.Timing.WaitedMS = slot.Waited.Milliseconds()
	}
	ctx, cancel := xcode.WithTimeLimit(ctx, "swift "+req.Action, timeout)
	defer cancel()

	logs := xcode.LogUnit("spm", dir)
	lock, err := env.Store.LockShared(cache.Logs, logs, 5*time.Second)
	if err != nil {
		return err
	}
	defer lock.Release()
	logPath := req.LogPath
	if logPath == "" {
		logPath, err = env.Store.NewLog(logs, dir, name+"-"+req.Action, start)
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
	fmt.Fprintf(progress, "super-build: log %s\nsuper-build: swift %s, package %s\n", logPath, req.Action, name)

	parser := logparse.New(logparse.Options{RepoRoot: env.RepoRoot, TailLines: env.Settings.TailLines})
	command, args := slot.Command(argv[0], argv[1:])
	run, runErr, logErr := logparse.Run(ctx, parser, logFile, proc.RunOptions{
		Name: command, Args: args, Dir: dir, Env: append(xcode.EnvWithDeveloperDir(nil, sel.DeveloperDir), slot.Env()...),
	})
	parser.ApplyToResult(res, run.ExitCode)
	res.ExitCode = run.ExitCode
	res.OK = run.ExitCode == 0

	openLog := "less " + logPath
	switch {
	case runErr != nil || run.TimedOut:
		return xcode.ChildError(ctx, "swift "+req.Action, run, runErr)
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
	return nil
}

func arguments(req RunRequest) []string {
	var out []string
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

func contains(args []string, flag string) bool {
	for _, a := range args {
		if a == flag || strings.HasPrefix(a, flag+"=") {
			return true
		}
	}
	return false
}
