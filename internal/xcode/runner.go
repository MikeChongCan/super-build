package xcode

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/MikeChongCan/super-build/internal/cache"
	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/logparse"
	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/proc"
)

// AppLauncher starts a built app. The device package has the real one.
type AppLauncher func(ctx context.Context, req LaunchRequest) (*model.RunInfo, error)

type LaunchRequest struct {
	Platform       string
	AppPath        string
	Device         string
	DeveloperDir   string
	Args           []string
	Env            map[string]string
	LogDurationSec int
	LaunchTimeout  time.Duration
	LogPredicate   string
	StopAfter      bool
	LogFilePath    string
}

// Actions are the xcodebuild actions of `super-build xcode`.
var Actions = []string{"build", "test", "build-for-testing", "test-without-building", "run", "app-path", "clean"}

// RunRequest is one `super-build xcode` command.
type RunRequest struct {
	Action string
	TargetRequest
	Configuration string
	Arch          string
	Destination   string
	Device        string
	OnlyTesting   []string
	SkipTesting   []string
	CacheRemarks  bool
	TrustMacros   bool
	TrustPlugins  bool
	LogPath       string
	DryRun        bool
	ExtraArgs     []string
	Timeout       time.Duration

	// For the action run.
	AppPath       string
	RunArgs       []string
	RunEnv        map[string]string
	LogSeconds    int
	LaunchTimeout time.Duration
	LogPredicate  string
	StopAfter     bool
	Launcher      AppLauncher
}

// maxLogSeconds is the longest time that `run` reads the log of the app.
const maxLogSeconds = 120

func (r RunRequest) validate() error {
	if !slices.Contains(Actions, r.Action) {
		return model.Errorf(model.CodeUsage, "unknown action %q", r.Action)
	}
	if len(r.OnlyTesting)+len(r.SkipTesting) > 0 && !strings.Contains(r.Action, "test") {
		return model.Errorf(model.CodeUsage, "--only-testing and --skip-testing work only with test actions")
	}
	if r.LogSeconds < 0 || r.LogSeconds > maxLogSeconds {
		return model.Errorf(model.CodeUsage, "--log-seconds must be from 0 to %d", maxLogSeconds)
	}
	return nil
}

// builds reports whether the action compiles something.
func (r RunRequest) builds() bool {
	switch r.Action {
	case "build", "test", "build-for-testing", "run":
		return true
	}
	return false
}

// run is the state of one command.
type run struct {
	env      *Env
	req      RunRequest
	res      *model.Result
	progress io.Writer

	sel         Selection
	target      Target
	unit        string
	derivedData string
	device      string
	cmd         command
	childEnv    []string // environment of xcodebuild
}

// Execute runs one xcodebuild action. Progress lines go to progress, and everything else is in the result.
func Execute(ctx context.Context, env *Env, req RunRequest, progress io.Writer) *model.Result {
	start := time.Now()
	r := &run{env: env, req: req, progress: progress, res: model.NewResult("xcode_" + strings.ReplaceAll(req.Action, "-", "_"))}
	r.res.Timing = &model.TimingInfo{StartedAt: start.Format(time.RFC3339), PhasesMS: map[string]int64{}}
	if err := r.execute(ctx, start); err != nil {
		r.res.Fail(err)
	}
	r.res.Timing.DurationMS = time.Since(start).Milliseconds()
	return r.res
}

func (r *run) execute(ctx context.Context, start time.Time) error {
	if err := r.req.validate(); err != nil {
		return err
	}
	if err := r.prepare(ctx); err != nil {
		return err
	}
	if r.req.DryRun {
		return r.dryRun()
	}
	lock, err := r.env.Store.Lock(cache.DerivedData, r.unit, r.env.Settings.LockWait)
	if err != nil {
		return err
	}
	defer lock.Release()
	if r.req.Action == "app-path" {
		return r.appPath(ctx)
	}
	return r.build(ctx, start)
}

// prepare finds the Xcode, the target and all paths. It changes nothing except the platform record.
func (r *run) prepare(ctx context.Context) (err error) {
	env, req, s := r.env, r.req, r.env.Settings
	if r.target, err = ResolveTarget(env, req.TargetRequest); err != nil {
		return err
	}
	if r.sel, err = SelectXcode(env); err != nil {
		return err
	}
	if r.sel.Outdated() {
		r.res.Hints = append(r.res.Hints, fmt.Sprintf("Xcode %s is older than %d: the cache can have a low hit rate or no effect", r.sel.Version, MinXcodeMajor))
	}
	t := &r.target
	if t.Platform == "" {
		t.Platform = platformOf(req.Destination)
	}
	if t.Platform == "" {
		if t.Platform, err = DetectPlatform(ctx, env, r.sel, *t); err != nil {
			return err
		}
	}

	r.unit = UnitName(env.RepoRoot, *t)
	r.derivedData = env.Store.Path(cache.DerivedData, r.unit)
	mapped := t.Config.UsesPrefixMapping()
	if mapped {
		if err := checkSpaces(env.RepoRoot, r.derivedData); err != nil {
			return err
		}
	}

	r.device = req.Device
	needsDevice := req.Action == "run" || req.Action == "test" || req.Action == "test-without-building"
	if t.Platform == config.PlatformIOSSimulator && req.Destination == "" && (r.device != "" || needsDevice) {
		sims, err := ListSimulators(ctx, r.sel.DeveloperDir)
		if err != nil {
			return err
		}
		sim, err := SelectSimulator(sims, r.device)
		if err != nil {
			return err
		}
		r.device = sim.UDID
	}

	configuration := req.Configuration
	if configuration == "" {
		configuration = s.Configuration
	}
	destination := req.Destination
	if destination == "" {
		destination = destinationFor(t.Platform, req.Arch, r.device)
	}
	r.childEnv = EnvWithDeveloperDir(nil, r.sel.DeveloperDir)
	buildEnv := config.Expand(t.Config.BuildEnv, env.RepoRoot, r.derivedData)
	for _, k := range slices.Sorted(maps.Keys(buildEnv)) {
		r.childEnv = append(r.childEnv, k+"="+buildEnv[k])
	}
	r.cmd = command{
		sel: r.sel, target: *t, configuration: configuration, destination: destination, derivedData: r.derivedData,
		trustMacros:  req.TrustMacros || s.SkipMacroValidation,
		trustPlugins: req.TrustPlugins || s.SkipPluginValidation,
		onlyTesting:  req.OnlyTesting, skipTesting: req.SkipTesting, extra: req.ExtraArgs, action: req.Action,
	}
	r.useHostTools("")

	r.res.Target = &model.TargetInfo{
		Scheme: t.Scheme, Platform: t.Platform, Configuration: configuration, Destination: destination, Device: r.device,
		XcodeVersion: r.sel.Version, DeveloperDir: r.sel.DeveloperDir,
	}
	r.res.Paths = &model.PathsInfo{
		RepoRoot: env.RepoRoot, DerivedData: r.derivedData, CASPath: env.Store.Path(cache.CAS, cache.CASName),
		ProductsDir: productsDir(r.derivedData, configuration, t.Platform),
	}
	if mapped {
		r.res.Paths.LLDBSourceMap = lldbSourceMap(env.RepoRoot, r.derivedData)
	}
	return nil
}

// useHostTools writes the build settings. An empty key keeps host tools inside DerivedData.
func (r *run) useHostTools(key string) {
	s := r.env.Settings
	p := settingsParams{
		worktree: r.env.RepoRoot, derivedData: r.derivedData,
		casPath: r.env.Store.Path(cache.CAS, cache.CASName), casLimitGB: s.Limits.CASLimitGB,
		prefixMapping: r.target.Config.UsesPrefixMapping(),
		cacheRemarks:  r.req.CacheRemarks || s.CacheRemarks,
		project:       config.Expand(r.target.Config.BuildSettings, r.env.RepoRoot, r.derivedData),
	}
	if key != "" {
		p.hostToolsDir = r.env.Store.Path(cache.HostTools, key)
		p.linker = linkerPath(filepath.Dir(p.hostToolsDir))
	}
	r.cmd.settings = buildSettings(p)
	r.cmd.onlyResolved = key != ""
}

func (r *run) getenv(name string) string {
	for i := len(r.childEnv) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(r.childEnv[i], name+"="); ok {
			return v
		}
	}
	return ""
}

func (r *run) inputs() hostToolInputs {
	return hostToolInputs{
		scheme: r.target.Config, sel: r.sel, platform: r.target.Platform, arch: r.req.Arch,
		configuration: r.cmd.configuration, extraArgs: r.req.ExtraArgs, getenv: r.getenv, knownSetting: knownSettingIn(r.sel),
	}
}

// graph returns the package graph. It runs the resolve step only when a file changed since the last build.
func (r *run) graph(ctx context.Context, log io.Writer) (packageGraph, error) {
	print := fingerprint(r.target, r.sel, r.derivedData, r.getenv)
	if rec, ok := readRecord(r.derivedData); ok && print != "" && rec.Fingerprint == print {
		return rec.Graph, nil
	}
	if !r.req.builds() || r.req.DryRun {
		return unproven("the packages were not resolved yet; the next build does it"), nil
	}
	start := time.Now()
	r.say("resolving Swift packages")
	args := append(baseArgs(r.target, r.derivedData), "-resolvePackageDependencies")
	res, err := proc.Run(ctx, proc.RunOptions{
		Name: r.sel.Xcodebuild(), Args: args, Dir: r.env.RepoRoot, Env: r.childEnv, Stdout: log, Stderr: log, Timeout: r.req.Timeout,
	})
	r.res.Timing.PhasesMS["resolve"] = time.Since(start).Milliseconds()
	if err != nil || res.TimedOut {
		return packageGraph{}, r.childError("xcodebuild -resolvePackageDependencies", res, err)
	}
	if res.ExitCode != 0 {
		// The build step resolves again and reports the exact error.
		return unproven("the packages could not be resolved"), nil
	}
	g := readGraph(ctx, r.target, r.derivedData, dumpWith(r.sel, r.childEnv))
	if print = fingerprint(r.target, r.sel, r.derivedData, r.getenv); print != "" && ctx.Err() == nil {
		if err := writeRecord(r.derivedData, packageRecord{print, g}); err != nil {
			return g, err
		}
	}
	return g, nil
}

// decideHostTools returns where host tools go and the key of the shared folder.
func (r *run) decideHostTools(ctx context.Context, log io.Writer) (model.HostToolsInfo, string, error) {
	in := r.inputs()
	if reason := in.blockedBy(); reason != "" {
		return isolated(reason), "", nil
	}
	if strings.Contains(r.env.Store.Path(cache.HostTools, ""), " ") {
		return isolated("the host tools folder has a space in its path"), "", nil
	}
	g, err := r.graph(ctx, log)
	if err != nil {
		return model.HostToolsInfo{}, "", err
	}
	info, key := in.decide(g)
	if key != "" {
		info.Dir = r.env.Store.Path(cache.HostTools, key)
	}
	return info, key, nil
}

func (r *run) dryRun() error {
	if r.req.builds() {
		info, key, err := r.decideHostTools(context.Background(), io.Discard)
		if err != nil {
			return err
		}
		r.res.HostTools = &info
		r.useHostTools(key)
	}
	r.res.DryRun = &model.DryRunInfo{Command: r.cmd.argv()}
	if r.cleans() {
		plan, err := r.env.Store.Prune(cache.PruneOptions{Limits: r.env.Settings.Limits, DryRun: true})
		if err != nil {
			return err
		}
		r.res.DryRun.PrunePlan = plan
	}
	r.res.OK = true
	return nil
}

func (r *run) cleans() bool { return r.env.Settings.AutoClean && r.req.builds() }

// sharedWait is how long to wait for a folder that many builds use. Others hold it exclusively
// only for a moment, so a few seconds are enough even when the user asked for no wait.
func sharedWait(env *Env) time.Duration { return max(env.Settings.LockWait, 5*time.Second) }

func (r *run) say(format string, args ...any) {
	fmt.Fprintf(r.progress, "super-build: "+format+"\n", args...)
}

// build does the real work. The caller holds the lock on DerivedData. The order is important: the
// cleanup comes before the shared locks, because it cannot delete what this process holds.
func (r *run) build(ctx context.Context, start time.Time) error {
	store := r.env.Store
	if r.cleans() {
		rep, err := store.Prune(cache.PruneOptions{Limits: r.env.Settings.Limits})
		if err != nil {
			return err
		}
		if n := len(rep.Actions) + rep.ActionsOmitted; n > 0 {
			r.say("cleaned %d old cache items, %d MB", n, rep.FreedBytes>>20)
		}
		r.res.Hints = append(r.res.Hints, rep.Warnings...)
	}

	logLock, err := store.LockShared(cache.Logs, r.unit, sharedWait(r.env))
	if err != nil {
		return err
	}
	defer logLock.Release()
	logPath := r.req.LogPath
	if logPath == "" {
		if logPath, err = store.NewLog(r.unit, r.env.RepoRoot, unsafeName.ReplaceAllString(r.target.Scheme, "-")+"-"+r.req.Action, start); err != nil {
			return err
		}
	} else if logPath, err = filepath.Abs(logPath); err != nil {
		return err
	}
	logFile, err := os.Create(logPath)
	if err != nil {
		return model.Errorf(model.CodeUsage, "create the log file: %v", err)
	}
	defer logFile.Close()
	r.res.Paths.RawLogPath = logPath
	r.say("log %s", logPath)

	casLock, err := store.LockShared(cache.CAS, cache.CASName, sharedWait(r.env))
	if err != nil {
		return err
	}
	defer casLock.Release()
	if _, err := store.Ensure(cache.CAS, cache.CASName, ""); err != nil {
		return err
	}
	if _, err := store.Ensure(cache.DerivedData, r.unit, r.env.RepoRoot); err != nil {
		return err
	}

	if r.req.Action != "clean" { // clean must never delete tools that other worktrees use
		info, key, err := r.decideHostTools(ctx, logFile)
		if err != nil {
			return err
		}
		if key != "" {
			toolsLock, err := store.LockShared(cache.HostTools, key, sharedWait(r.env))
			if err != nil {
				return err
			}
			defer toolsLock.Release()
			dir, err := store.Ensure(cache.HostTools, key, "")
			if err != nil {
				return err
			}
			if _, err := installLinker(filepath.Dir(dir)); err != nil {
				return err
			}
		}
		r.res.HostTools = &info
		r.useHostTools(key)
	}

	if err := r.xcodebuild(ctx, logFile); err != nil {
		return err
	}
	if r.req.Action == "run" {
		return r.launch(ctx)
	}
	return nil
}

func (r *run) xcodebuild(ctx context.Context, logFile *os.File) error {
	argv := r.cmd.argv()
	parser := logparse.New(logparse.Options{
		RepoRoot: r.env.RepoRoot, DerivedData: r.derivedData, TailLines: r.env.Settings.TailLines,
		RemarksEnabled: r.req.CacheRemarks || r.env.Settings.CacheRemarks,
	})
	start := time.Now()
	r.say("xcodebuild %s, scheme %s", r.cmd.action, r.target.Scheme)
	res, runErr, logErr := logparse.Run(ctx, parser, logFile, proc.RunOptions{
		Name: argv[0], Args: argv[1:], Dir: r.env.RepoRoot, Env: r.childEnv, Timeout: r.req.Timeout,
	})
	r.res.Timing.PhasesMS["xcodebuild"] = time.Since(start).Milliseconds()
	parser.ApplyToResult(r.res, res.ExitCode)
	r.res.ExitCode = res.ExitCode
	r.res.OK = res.ExitCode == 0

	if runErr != nil || res.TimedOut {
		return r.childError("xcodebuild "+r.req.Action, res, runErr)
	}
	if res.ExitCode != 0 {
		return r.buildError(parser)
	}
	if logErr != nil {
		return model.Errorf(model.CodeLogWriteFailed, "write the raw log: %v", logErr)
	}
	return nil
}

func startError(err error) error {
	var start *proc.StartError
	if errors.As(err, &start) {
		return model.Errorf(model.CodeStartFailed, "%v", err)
	}
	return err
}

// childError describes a child that did not end on its own.
func (r *run) childError(what string, res proc.RunResult, err error) error {
	switch {
	case res.TimedOut:
		return model.Errorf(model.CodeTimeout, "%s was stopped after %s", what, r.req.Timeout)
	case res.Canceled:
		r.res.ExitCode = res.ExitCode
		return model.Errorf(model.CodeCancelled, "%s was cancelled", what)
	}
	return startError(err)
}

// buildError describes a failed build or test. The exit code of xcodebuild is already in the result.
func (r *run) buildError(p *logparse.Parser) error {
	openLog := "less " + r.res.Paths.RawLogPath
	if p.NotTrusted() {
		e := model.Errorf(model.CodeMacroNotTrusted, "Xcode needs your approval before it runs a Swift macro or package plugin of this project").
			Steps(
				"Read the source of the package, then approve it in Xcode: build once and click Trust & Enable",
				"Or add [trust] skip_macro_validation = true and skip_plugin_validation = true to "+config.UserFile(os.Getenv)+" to trust all projects on this Mac",
			)
		e.RetryFlags = []string{"--skip-macro-validation", "--skip-plugin-validation"}
		return e
	}
	sum := r.res.Summary
	if strings.HasPrefix(r.req.Action, "test") {
		e := model.Errorf(model.CodeTestFailed, "%d of %d tests failed", sum.TestsFailed, sum.TestsTotal)
		if sum.TestsFailed == 0 {
			e = model.Errorf(model.CodeTestFailed, "the test run failed with %d errors", sum.ErrorCount)
		}
		e.Steps("Fix the problems in `failing_tests` and `errors`", openLog)
		for _, f := range r.res.FailingTests {
			if strings.Contains(f.Message+f.File, mappedWorktree) {
				e.NextSteps = append(e.NextSteps, "If a test reads files through #filePath: set prefix_mapping = false in [schemes."+r.target.Scheme+"] of "+config.ProjectFile)
				break
			}
		}
		return e
	}
	return model.Errorf(model.CodeBuildFailed, "the build failed with %d errors", sum.ErrorCount).Steps("Fix the problems in `errors`", openLog)
}

// appPath finds the built app and checks that it exists.
func (r *run) appPath(ctx context.Context) error {
	path, err := r.findApp(ctx)
	if err != nil {
		return err
	}
	r.res.Paths.AppPath = path
	r.res.OK = true
	return nil
}

func (r *run) findApp(ctx context.Context) (string, error) {
	show := r.cmd
	show.action = "app-path"
	argv := show.argv()
	var stdout, stderr bytes.Buffer
	res, err := proc.Run(ctx, proc.RunOptions{
		Name: argv[0], Args: argv[1:], Dir: r.env.RepoRoot, Env: r.childEnv, Stdout: &stdout, Stderr: &stderr, Timeout: r.req.Timeout,
	})
	if err != nil || res.TimedOut {
		return "", r.childError("xcodebuild -showBuildSettings", res, err)
	}
	if res.ExitCode != 0 {
		return "", model.Errorf(model.CodeAppNotFound, "xcodebuild -showBuildSettings failed: %s", lastLines(stderr.String(), 5))
	}
	all, err := parseShowBuildSettings(stdout.Bytes())
	if err != nil {
		return "", err
	}
	path := appOf(all, r.target.Scheme)
	if path == "" {
		return "", model.Errorf(model.CodeAppNotFound, "the scheme %q builds no app", r.target.Scheme)
	}
	if !exists(path) {
		return "", model.Errorf(model.CodeAppNotFound, "the app is not built: %s", path)
	}
	return path, nil
}

// appOf returns the app of the target with the name of the scheme, else the first app.
func appOf(all []targetSettings, scheme string) string {
	first := ""
	for _, t := range all {
		dir, name := t.Settings["TARGET_BUILD_DIR"], t.Settings["FULL_PRODUCT_NAME"]
		if dir == "" || !strings.HasSuffix(name, ".app") {
			continue
		}
		path := filepath.Join(dir, name)
		if t.Target == scheme {
			return path
		}
		if first == "" {
			first = path
		}
	}
	return first
}

func (r *run) launch(ctx context.Context) error {
	app := r.req.AppPath
	if app == "" {
		var err error
		if app, err = r.findApp(ctx); err != nil {
			return err
		}
	} else if !exists(app) {
		return model.Errorf(model.CodeAppNotFound, "the app does not exist: %s", app)
	}
	r.res.Paths.AppPath = app
	env := config.Expand(r.target.Config.LaunchEnv, r.env.RepoRoot, r.derivedData)
	maps.Copy(env, r.req.RunEnv)
	r.say("starting %s", app)
	info, err := r.req.Launcher(ctx, LaunchRequest{
		Platform: r.target.Platform, AppPath: app, Device: r.device, DeveloperDir: r.sel.DeveloperDir,
		Args: r.req.RunArgs, Env: env, LogDurationSec: r.req.LogSeconds, LaunchTimeout: r.req.LaunchTimeout,
		LogPredicate: r.req.LogPredicate, StopAfter: r.req.StopAfter, LogFilePath: r.res.Paths.RawLogPath,
	})
	if err != nil {
		var known *model.Error
		if errors.As(err, &known) {
			return err
		}
		e := model.Errorf(model.CodeRunFailed, "%v", err).Steps("less " + r.res.Paths.RawLogPath)
		var coded interface{ ExitCode() int }
		if errors.As(err, &coded) {
			if e.ExitCode = coded.ExitCode(); e.ExitCode == model.ExitTimeout {
				e.Code = model.CodeTimeout
			}
		}
		return e
	}
	r.res.Run = info
	return nil
}
