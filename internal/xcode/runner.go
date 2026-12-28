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
	"github.com/MikeChongCan/super-build/internal/slots"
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
	CacheRemarks  *bool // nil: from the settings
	TrustMacros   *bool
	TrustPlugins  *bool
	LogPath       string
	DryRun        bool
	ExtraArgs     []string
	Timeout       time.Duration // for the work, without the time in the line for a slot
	TimeoutSet    bool
	Reason        string
	WaitTimeout   time.Duration // for the line; 0: no limit
	Alone         bool          // no other build runs at the same time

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
	if r.Destination != "" && r.Device != "" {
		return model.Errorf(model.CodeUsage, "--destination and --device cannot be used together")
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

// needsSlot reports whether the action compiles or runs tests, which can use the whole Mac.
func (r RunRequest) needsSlot() bool { return r.builds() || r.Action == "test-without-building" }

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
	remarks     bool
	cmd         command
	childEnv    []string // environment of xcodebuild
	slot        *slots.Slot
}

// Execute runs one xcodebuild action. Progress lines go to progress, and everything else is in the result.
func Execute(ctx context.Context, env *Env, req RunRequest, progress io.Writer) *model.Result {
	start := time.Now()
	r := &run{env: env, req: req, progress: progress, res: model.NewResult("xcode_" + strings.ReplaceAll(req.Action, "-", "_"))}
	r.res.Timing = &model.TimingInfo{StartedAt: start.Format(time.RFC3339), PhasesMS: map[string]int64{}}
	env.WarnSettings(progress)
	r.res.Hints = append(r.res.Hints, env.Settings.Warnings...)
	if err := r.execute(ctx, start); err != nil {
		r.res.Fail(err)
	}
	r.res.Timing.DurationMS = time.Since(start).Milliseconds()
	return r.res
}

// limitOr returns the timeout error when the time limit ended, else err.
func limitOr(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return context.Cause(ctx)
	}
	return err
}

// ChildError describes a child process that did not end on its own.
func ChildError(ctx context.Context, what string, res proc.RunResult, err error) error {
	switch {
	case res.TimedOut:
		return limitOr(ctx, model.Errorf(model.CodeTimeout, "%s was stopped", what))
	case res.Canceled:
		e := model.Errorf(model.CodeCancelled, "%s was cancelled", what)
		e.ExitCode = res.ExitCode
		return e
	case res.StartFailed:
		return model.Errorf(model.CodeStartFailed, "%v", err)
	}
	return err
}

func (r *run) execute(ctx context.Context, start time.Time) error {
	if err := r.req.validate(); err != nil {
		return err
	}
	turn := slots.Turn{Limit: r.req.Timeout}
	if r.req.needsSlot() && !r.req.DryRun {
		var err error
		turn, err = slots.DecideTurn(&r.env.Settings, slots.TurnInput{Timeout: r.req.Timeout, TimeoutSet: r.req.TimeoutSet, Reason: r.req.Reason, Alone: r.req.Alone})
		if err != nil {
			return err
		}
		turn.Announce(r.progress)
	}
	// Preparation and launch take no slot. Only the command's own limit applies there.
	command := turn
	if turn.MachineLimit {
		command = slots.Turn{}
		if r.req.Alone {
			command.Limit = slots.DefaultAloneTimeout
		}
	}
	what := "xcode " + r.req.Action
	limited, cancel := command.WithTimeLimit(ctx, what)
	defer cancel()
	if err := r.prepare(limited); err != nil {
		return err
	}
	if r.req.DryRun {
		return r.dryRun(limited)
	}
	// Before the slot: a second build in this worktree fails now, and not after a long time in line.
	lock, err := r.env.Store.Lock(cache.DerivedData, r.unit, r.env.Settings.LockWait)
	if err != nil {
		return err
	}
	defer lock.Release()
	if r.req.Action == "app-path" {
		// xcodebuild creates the folder when it is missing, but without our marker.
		if _, err := r.env.Store.Ensure(cache.DerivedData, r.unit, r.env.RepoRoot); err != nil {
			return err
		}
		return r.appPath(limited)
	}
	if r.req.needsSlot() {
		waiting := time.Now()
		r.slot, err = r.env.TakeSlot(ctx, what, r.req.WaitTimeout, r.req.Alone, turn, r.progress)
		if err != nil {
			r.res.Timing.WaitedMS = time.Since(waiting).Milliseconds()
			return err
		}
		defer r.slot.Release()
		if r.slot != nil {
			r.res.Timing.WaitedMS = r.slot.Waited.Milliseconds()
		}
		r.childEnv = append(r.childEnv, r.slot.Env()...)
		limited, cancel = command.WithTimeLimit(ctx, what) // exclude the wait in line
		defer cancel()
	}
	buildCtx := limited
	if turn.MachineLimit {
		buildCtx, cancel = turn.WithTimeLimit(limited, what)
		defer cancel()
	}
	return r.build(buildCtx, limited, start)
}

// prepare finds the Xcode, the target and all paths. It changes nothing except the platform record.
func (r *run) prepare(ctx context.Context) (err error) {
	env, req, s := r.env, r.req, r.env.Settings
	if err := NeedXcode(env); err != nil {
		return err
	}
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
	if req.Destination != "" {
		if err := r.useDestination(); err != nil {
			return err
		}
	}
	if flag := packageFlag(req.ExtraArgs); t.Platform == "" && (req.DryRun || flag != "") {
		e := model.Errorf(model.CodePlatform, "the platform is not known, and a dry run does not start xcodebuild to find it")
		if flag != "" {
			e = model.Errorf(model.CodePlatform, "the platform is not known, and super-build cannot look for it because that can resolve packages without %s", flag).
				Steps("Pass --platform macos, ios-simulator or ios-device")
		}
		for _, p := range config.Platforms {
			e.Candidates = append(e.Candidates, t.candidate(t.Scheme, p))
		}
		return e
	}
	if t.Platform == "" {
		if t.Platform, err = DetectPlatform(ctx, env, r.sel, *t); err != nil {
			return err
		}
	}

	preferred := "wt-" + filepath.Base(env.RepoRoot)
	if t.Platform == config.PlatformIOSSimulator || t.Platform == config.PlatformIOSDevice {
		preferred += "-ios"
	}
	unique := UnitName(env.RepoRoot, *t)
	// APFS can treat different Unicode spellings as the same folder. Use
	// the ASCII name with the full target's hash for those worktrees.
	if unsafeName.MatchString(preferred) || len(preferred) > 255 {
		preferred = unique
	}
	r.unit, err = env.Store.XcodeUnit(preferred, unique, req.DryRun)
	if err != nil {
		return err
	}
	r.derivedData = env.Store.Path(cache.DerivedData, r.unit)
	mapped := t.Config.UsesPrefixMapping()
	if mapped {
		if err := checkSpaces(env.RepoRoot, r.derivedData); err != nil {
			return err
		}
	}

	if req.Destination == "" {
		r.device = req.Device
	}
	r.remarks = valueOr(req.CacheRemarks, s.CacheRemarks)
	needsDevice := req.Action == "run" || req.Action == "test" || req.Action == "test-without-building"
	if t.Platform == config.PlatformIOSSimulator && req.Destination == "" && (r.device != "" || needsDevice) {
		sims, err := ListSimulators(ctx, r.sel.DeveloperDir)
		if err != nil {
			return limitOr(ctx, err)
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
		trustMacros:  valueOr(req.TrustMacros, s.SkipMacroValidation),
		trustPlugins: valueOr(req.TrustPlugins, s.SkipPluginValidation),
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

// packageFlag returns the first argument that says how to resolve packages.
func packageFlag(args []string) string {
	for _, a := range args {
		if _, harmless := harmlessFlags[a]; harmless || !strings.HasPrefix(a, "-") {
			continue
		}
		a, _, _ = strings.Cut(a, ":") // -only-testing:PackageTests is not such a flag
		if strings.Contains(strings.ToLower(a), "package") || a == "-scmProvider" {
			return a
		}
	}
	return ""
}

// valueOr returns the flag, or the value of the settings when the flag was not given.
func valueOr(flag *bool, setting bool) bool {
	if flag != nil {
		return *flag
	}
	return setting
}

// useDestination takes the platform from --destination, and for `run` also the device.
func (r *run) useDestination() error {
	t, destination := &r.target, r.req.Destination
	platform := platformOf(destination)
	if platform != "" && t.Platform != "" && platform != t.Platform {
		return model.Errorf(model.CodeUsage, "--destination %q is for %s, but --platform or %s says %s", destination, platform, config.ProjectFile, t.Platform).
			Steps("Pass --platform "+platform, "Or remove --destination")
	}
	if platform != "" {
		t.Platform = platform
	}
	if r.req.Action != "run" {
		return nil
	}
	if platform == "" {
		return model.Errorf(model.CodeUsage, "xcode run cannot start an app on --destination %q", destination).
			Steps("Pass --platform macos, ios-simulator or ios-device instead of --destination")
	}
	if r.device = deviceOf(destination); r.device == "" && platform != config.PlatformMacOS {
		return model.Errorf(model.CodeUsage, "--destination %q has no id=, so xcode run does not know where to start the app", destination).
			Steps("Pass --platform "+platform+" --device NAME instead of --destination", "super-build targets list")
	}
	return nil
}

// useHostTools writes the build settings. An empty key keeps host tools inside DerivedData.
func (r *run) useHostTools(key string) {
	s := r.env.Settings
	p := settingsParams{
		worktree: r.env.RepoRoot, derivedData: r.derivedData,
		casPath: r.env.Store.Path(cache.CAS, cache.CASName), casLimitGB: s.Limits.CASLimitGB, casLimitBytes: s.CASLimitBytes,
		prefixMapping: r.target.Config.UsesPrefixMapping(),
		cacheRemarks:  r.remarks,
		project:       config.Expand(r.target.Config.BuildSettings, r.env.RepoRoot, r.derivedData),
	}
	if key != "" {
		p.hostToolsDir = r.env.Store.Path(cache.HostTools, key)
		p.linker = linkerPath(filepath.Dir(p.hostToolsDir))
	}
	r.cmd.settings = buildSettings(p)
	r.cmd.onlyResolved = key != ""
}

func (r *run) getenv(name string) (string, bool) {
	for i := len(r.childEnv) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(r.childEnv[i], name+"="); ok {
			return v, true
		}
	}
	return "", false
}

func (r *run) inputs() hostToolInputs {
	return hostToolInputs{
		scheme: r.target.Config, sel: r.sel, platform: r.target.Platform, arch: r.req.Arch,
		configuration: r.cmd.configuration, destination: r.req.Destination, extraArgs: r.req.ExtraArgs, getenv: r.getenv,
	}
}

// verify checks the package checkouts and adds its time to the result.
func (r *run) verify(ctx context.Context) string {
	start := time.Now()
	defer func() { r.res.Timing.PhasesMS["checkouts"] += time.Since(start).Milliseconds() }()
	return verifyCheckouts(ctx, r.derivedData, r.childEnv)
}

// graph returns the package graph, read from verified checkouts. It runs the resolve step only when
// a file changed since the last build.
func (r *run) graph(ctx context.Context, log io.Writer) (packageGraph, error) {
	print := fingerprint(r.target, r.sel, r.derivedData, r.getenv)
	if rec, ok := readRecord(r.derivedData); ok && print != "" && rec.Fingerprint == print {
		if rec.Graph.Empty || rec.Graph.Unproven != "" {
			return rec.Graph, nil
		}
		if reason := r.verify(ctx); reason != "" {
			return packageGraph{Unproven: reason}, nil
		}
		return rec.Graph, nil
	}
	if !r.req.builds() || r.req.DryRun {
		return unproven("the packages were not resolved yet; the next build does it"), nil
	}
	start := time.Now()
	r.say("resolving Swift packages")
	args := append(baseArgs(r.target, r.derivedData), "-resolvePackageDependencies")
	name, args := r.slot.Command(r.sel.Xcodebuild(), args)
	res, err := proc.Run(ctx, proc.RunOptions{
		Name: name, Args: args, Dir: r.env.RepoRoot, Env: r.childEnv, Stdout: log, Stderr: log,
	})
	r.res.Timing.PhasesMS["resolve"] = time.Since(start).Milliseconds()
	if err != nil || res.TimedOut {
		return packageGraph{}, ChildError(ctx, "xcodebuild -resolvePackageDependencies", res, err)
	}
	if res.ExitCode != 0 {
		// The build step resolves again and reports the exact error.
		return unproven("the packages could not be resolved"), nil
	}
	// The graph is only true for the files that it was read from. So the checkouts must be clean
	// before and after, and the fingerprint is from before: a later change makes the record old.
	print = fingerprint(r.target, r.sel, r.derivedData, r.getenv)
	if reason := r.verify(ctx); reason != "" {
		return packageGraph{Unproven: reason}, nil
	}
	g := readGraph(ctx, r.target, r.derivedData, dumpWith(r.sel, r.childEnv))
	if reason := r.verify(ctx); reason != "" {
		return packageGraph{Unproven: reason}, nil
	}
	if print != "" && ctx.Err() == nil {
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

func (r *run) dryRun(ctx context.Context) error {
	if r.req.builds() {
		info, key, err := r.decideHostTools(ctx, io.Discard)
		if err != nil {
			return err
		}
		r.res.HostTools = &info
		r.useHostTools(key)
	}
	r.res.DryRun = &model.DryRunInfo{Command: r.cmd.argv()}
	if r.cleansNow() {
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

// cleansNow says if the build has to make space first. Every other cleanup can wait: it measures all
// folders, which takes minutes on a slow disk.
func (r *run) cleansNow() bool { return r.cleans() && r.env.Store.LowDisk(r.env.Settings.Limits) }

// cleanLater starts the routine cleanup in its own process, which goes on after this one ends.
func (r *run) cleanLater() {
	if !r.cleans() || r.env.Self == "" || !r.env.Store.PruneDue(time.Now()) {
		return
	}
	if err := proc.StartDetached(config.AbsoluteEnv(os.Environ()), r.env.Self, "cache", "clean", "--if-due"); err != nil {
		r.say("the cleanup did not start: %v", err)
	}
}

// sharedWait is how long to wait for a folder that many builds use. Others hold it exclusively
// only for a moment, so a few seconds are enough even when the user asked for no wait.
func sharedWait(env *Env) time.Duration { return max(env.Settings.LockWait, 5*time.Second) }

func (r *run) say(format string, args ...any) {
	fmt.Fprintf(r.progress, "super-build: "+format+"\n", args...)
}

// build does the real work. The caller holds the lock on DerivedData. The order is important: the
// cleanup comes before the shared locks, because it cannot delete what this process holds.
func (r *run) build(ctx, launchCtx context.Context, start time.Time) error {
	store := r.env.Store
	// After the build, so that both do not use the disk at the same time.
	defer r.cleanLater()
	if r.cleansNow() {
		rep, err := store.Prune(cache.PruneOptions{Limits: r.env.Settings.Limits})
		if err != nil {
			return err
		}
		if n := len(rep.Actions) + rep.ActionsOmitted; n > 0 {
			r.say("cleaned %d old cache items, %d MB", n, rep.FreedBytes>>20)
		}
		r.res.Hints = append(r.res.Hints, rep.Warnings...)
	}

	// An explicit log can live under either cache. Create both ownership markers first.
	if _, err := store.Ensure(cache.DerivedData, r.unit, r.env.RepoRoot); err != nil {
		return err
	}
	casLock, err := store.LockShared(cache.CAS, cache.CASName, sharedWait(r.env))
	if err != nil {
		return err
	}
	defer casLock.Release()
	if _, err := store.Ensure(cache.CAS, cache.CASName, ""); err != nil {
		return err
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
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return model.Errorf(model.CodeUsage, "create the log folder: %v", err)
	}
	logFile, err := os.Create(logPath)
	if err != nil {
		return model.Errorf(model.CodeUsage, "create the log file: %v", err)
	}
	defer logFile.Close()
	r.res.Paths.RawLogPath = logPath
	r.say("log %s", logPath)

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

	if r.req.Action == "test" || r.req.Action == "test-without-building" {
		r.slimSimulator(ctx)
	}
	if err := r.xcodebuild(ctx, logFile); err != nil {
		return err
	}
	if r.req.Action == "run" {
		r.slot.Release() // an app that only runs needs no slot
		r.slimSimulator(launchCtx)
		return r.launch(launchCtx)
	}
	return nil
}

func (r *run) xcodebuild(ctx context.Context, logFile *os.File) error {
	argv := r.cmd.argv()
	name, args := r.slot.Command(argv[0], argv[1:])
	parser := logparse.New(logparse.Options{
		RepoRoot: r.env.RepoRoot, DerivedData: r.derivedData, TailLines: r.env.Settings.TailLines,
		RemarksEnabled: r.remarks,
	})
	start := time.Now()
	r.say("xcodebuild %s, scheme %s", r.cmd.action, r.target.Scheme)
	res, runErr, logErr := logparse.Run(ctx, parser, logFile, proc.RunOptions{
		Name: name, Args: args, Dir: r.env.RepoRoot, Env: r.childEnv,
	})
	r.res.Timing.PhasesMS["xcodebuild"] = time.Since(start).Milliseconds()
	parser.ApplyToResult(r.res, res.ExitCode)
	r.res.ExitCode = res.ExitCode
	r.res.OK = res.ExitCode == 0

	if runErr != nil || res.TimedOut {
		return ChildError(ctx, "xcodebuild "+r.req.Action, res, runErr)
	}
	if res.ExitCode != 0 {
		return r.buildError(parser)
	}
	if logErr != nil {
		return model.Errorf(model.CodeLogWriteFailed, "write the raw log: %v", logErr)
	}
	return nil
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
		if s := r.res.SimulatorSlim; s != nil && len(s.Disabled) > 0 {
			e.NextSteps = append(e.NextSteps, "If a test needs a simulator service that is off ("+strings.Join(s.Disabled, ", ")+"): add it to keep under [simulator] in "+config.ProjectFile+", for example keep = [\"store\"] for push and StoreKit")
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
		Name: argv[0], Args: argv[1:], Dir: r.env.RepoRoot, Env: r.childEnv, Stdout: &stdout, Stderr: &stderr,
	})
	if err != nil || res.TimedOut {
		return "", ChildError(ctx, "xcodebuild -showBuildSettings", res, err)
	}
	if res.ExitCode != 0 {
		return "", model.Errorf(model.CodeAppNotFound, "xcodebuild -showBuildSettings failed: %s", lastLines(stderr.String(), 5))
	}
	all, err := parseShowBuildSettings(stdout.Bytes())
	if err != nil {
		return "", err
	}
	apps := appsOf(all, r.target.Scheme)
	switch {
	case len(apps) == 0:
		return "", model.Errorf(model.CodeAppNotFound, "the scheme %q builds no app", r.target.Scheme)
	case len(apps) > 1:
		e := model.Errorf(model.CodeAmbiguous, "the scheme %q builds %d apps", r.target.Scheme, len(apps))
		for _, app := range apps {
			e.Candidates = append(e.Candidates, model.Candidate{AppPath: app})
		}
		return "", e
	}
	path := apps[0]
	if !exists(path) {
		return "", model.Errorf(model.CodeAppNotFound, "the app is not built: %s", path)
	}
	return path, nil
}

// appsOf returns the app of the target with the name of the scheme, else all apps.
func appsOf(all []targetSettings, scheme string) (apps []string) {
	for _, t := range all {
		dir, name := t.Settings["TARGET_BUILD_DIR"], t.Settings["FULL_PRODUCT_NAME"]
		if dir == "" || !strings.HasSuffix(name, ".app") {
			continue
		}
		path := filepath.Join(dir, name)
		if t.Target == scheme {
			return []string{path}
		}
		if !slices.Contains(apps, path) {
			apps = append(apps, path)
		}
	}
	return apps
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
	r.res.Run = info
	if err := limitOr(ctx, nil); err != nil {
		return err // the launcher stops early, with or without an error
	}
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
	return nil
}
