package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/device"
	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/proc"
	"github.com/MikeChongCan/super-build/internal/slots"
	"github.com/MikeChongCan/super-build/internal/spm"
	"github.com/MikeChongCan/super-build/internal/xcode"
)

func targetFlags(cmd *cobra.Command, t *xcode.TargetRequest) {
	f := cmd.Flags()
	f.StringVar(&t.Scheme, "scheme", "", "scheme name (default: default_scheme, or the only scheme)")
	f.StringVar(&t.Project, "project", "", ".xcodeproj path, relative to the repository root")
	f.StringVar(&t.Workspace, "workspace", "", ".xcworkspace path, relative to the repository root")
	f.StringVar(&t.Platform, "platform", "", strings.Join(config.Platforms, ", ")+" (default: from the config or the build settings)")
}

// optionalBool is a flag with three states. Without the flag the pointer stays nil, and then the
// environment or the user config decides. --flag=false wins over both.
type optionalBool struct{ value **bool }

func (o optionalBool) Set(v string) error {
	b, err := strconv.ParseBool(v)
	if err == nil {
		*o.value = &b
	}
	return err
}

func (o optionalBool) String() string {
	if o.value == nil || *o.value == nil {
		return ""
	}
	return strconv.FormatBool(**o.value)
}

func (optionalBool) Type() string { return "bool" }

func triState(f *pflag.FlagSet, value **bool, name, usage string) {
	f.VarPF(optionalBool{value}, name, "", usage).NoOptDefVal = "true"
}

func (a *app) xcodeCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "xcode", Short: "Build, test and run an Xcode scheme"}
	short := map[string]string{
		"build":                 "Build a scheme",
		"test":                  "Build a scheme and run its tests",
		"build-for-testing":     "Build a scheme and its tests, and do not run them",
		"test-without-building": "Run the tests of the last build-for-testing",
		"run":                   "Build a scheme, start its app and read the app log",
		"app-path":              "Print the path of the built app",
		"clean":                 "Delete the build products of this worktree; the shared cache stays",
	}
	for _, action := range xcode.Actions {
		cmd.AddCommand(a.xcodeAction(action, short[action]))
	}
	return cmd
}

func (a *app) xcodeAction(action, short string) *cobra.Command {
	req := xcode.RunRequest{Action: action, Launcher: device.Launch}
	var runEnv []string
	var launchTimeout string
	operation := "xcode_" + strings.ReplaceAll(action, "-", "_")
	cmd := &cobra.Command{
		Use: action + " [-- xcodebuild arguments]", Short: short, Args: onlyAfterDash,
		RunE: a.work(operation, func(c *cobra.Command, args []string) (*model.Result, error) {
			var err error
			if req.Timeout, err = a.duration("--timeout", a.timeout); err != nil {
				return nil, err
			}
			if req.WaitTimeout, err = a.duration("--wait-timeout", a.waitTimeout); err != nil {
				return nil, err
			}
			if req.LaunchTimeout, err = a.duration("--launch-timeout", launchTimeout); err != nil {
				return nil, err
			}
			req.RunEnv = map[string]string{}
			for _, kv := range runEnv {
				k, v, ok := strings.Cut(kv, "=")
				if !ok || k == "" {
					return nil, model.Errorf(model.CodeUsage, "--env %q is not KEY=VALUE", kv)
				}
				req.RunEnv[k] = v
			}
			req.ExtraArgs = args
			req.Alone = a.alone
			req.TimeoutSet, req.Reason = c.Flags().Changed("timeout"), a.reason
			env, err := a.env()
			if err != nil {
				return nil, err
			}
			return xcode.Execute(c.Context(), env, req, a.stderr), nil
		}),
	}
	targetFlags(cmd, &req.TargetRequest)
	f := cmd.Flags()
	f.StringVar(&req.Configuration, "configuration", "", "build configuration (default: SUPER_BUILD_CONFIGURATION or Debug)")
	f.StringVar(&req.Arch, "arch", "", "macOS architecture (default: the architecture of this Mac)")
	f.StringVar(&req.Destination, "destination", "", "complete -destination argument for xcodebuild")
	f.StringVar(&req.Device, "device", "", "name or UDID of the simulator, iPhone or iPad")
	triState(f, &req.TrustMacros, "skip-macro-validation", "build Swift macros without approval in Xcode; only for code that you trust (default: the user config)")
	triState(f, &req.TrustPlugins, "skip-plugin-validation", "run package plugins without approval in Xcode; only for code that you trust (default: the user config)")
	if action != "app-path" {
		f.BoolVar(&req.DryRun, "dry-run", false, "print the xcodebuild command and the cleanup plan, and change nothing")
		f.StringVar(&req.LogPath, "log", "", "path of the raw log (default: in the cache folder)")
		triState(f, &req.CacheRemarks, "cache-remarks", "write one cache hit or miss per task to the raw log")
	}
	if strings.Contains(action, "test") {
		f.StringArrayVar(&req.OnlyTesting, "only-testing", nil, "run only this test: Target/Class/method (repeatable)")
		f.StringArrayVar(&req.SkipTesting, "skip-testing", nil, "skip this test: Target/Class/method (repeatable)")
	}
	if action == "run" {
		f.StringVar(&req.AppPath, "app-path", "", "start this .app instead of the one that the scheme builds")
		f.IntVar(&req.LogSeconds, "log-seconds", 10, "read the app log for this time, 0 to 120")
		f.StringVar(&launchTimeout, "launch-timeout", "30s", "wait this long for the start on an iPhone or iPad")
		f.StringVar(&req.LogPredicate, "log-predicate", "", "filter for the app log, see `man log`")
		f.BoolVar(&req.StopAfter, "stop-after", false, "stop the app after reading its log")
		f.StringArrayVar(&runEnv, "env", nil, "environment variable of the app: KEY=VALUE (repeatable)")
		f.StringArrayVar(&req.RunArgs, "arg", nil, "argument of the app (repeatable)")
	}
	return cmd
}

func (a *app) spmCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "spm", Short: "Build and test Swift packages"}
	for _, action := range []string{"build", "test"} {
		req := spm.RunRequest{Action: action}
		sub := &cobra.Command{
			Use: action + " [-- swift arguments]", Short: "Run swift " + action + " for one package", Args: onlyAfterDash,
			RunE: a.work("spm_"+action, func(c *cobra.Command, args []string) (*model.Result, error) {
				return a.runPackage(c, &req, args)
			}),
		}
		f := sub.Flags()
		packageFlags(f, &req)
		if action == "build" {
			f.StringVar(&req.Target, "target", "", "build only this target")
		} else {
			f.StringVar(&req.Filter, "filter", "", "run only tests that match this regular expression")
			f.StringVar(&req.Skip, "skip", "", "skip tests that match this regular expression")
		}
		f.StringVar(&req.Triple, "triple", "", "target triple, for example x86_64-apple-macosx15.0")
		f.StringVar(&req.BuildSystem, "build-system", "", "SwiftPM build system: native or swiftbuild")
		f.IntVar(&req.Jobs, "jobs", 0, "number of parallel build jobs (default: decided by swift)")
		f.BoolVar(&req.DryRun, "dry-run", false, "print the swift command and run nothing")
		cmd.AddCommand(sub)
	}
	return cmd
}

func (a *app) xtoolCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "xtool", Short: "Build iOS apps from Swift packages with xtool, also on Linux"}
	req := spm.RunRequest{Action: spm.ActionApp}
	build := &cobra.Command{
		Use: "build [-- xtool arguments]", Short: "Run xtool dev build for one package", Args: onlyAfterDash,
		Long: `Run xtool dev build for one package, with the slots, logs and results of super-build.

It needs xtool (https://xtool.sh) and, on Linux, its Darwin SDK: xtool setup. The app is in
paths.app_path. To put it on a device: xtool install PATH.`,
		RunE: a.work("xtool_build", func(c *cobra.Command, args []string) (*model.Result, error) {
			return a.runPackage(c, &req, args)
		}),
	}
	f := build.Flags()
	packageFlags(f, &req)
	f.StringVar(&req.Configuration, "configuration", "", "debug or release (default: debug)")
	f.StringVar(&req.Triple, "triple", "", "target triple (default: arm64-apple-ios)")
	f.BoolVar(&req.IPA, "ipa", false, "make an .ipa file instead of an .app folder")
	f.BoolVar(&req.Sign, "sign", false, "sign the app; needs xtool auth login first")
	f.BoolVar(&req.DryRun, "dry-run", false, "print the xtool command and run nothing")
	cmd.AddCommand(build)
	return cmd
}

func packageFlags(f *pflag.FlagSet, req *spm.RunRequest) {
	f.StringVar(&req.LogPath, "log", "", "path of the raw log (default: in the cache folder)")
	f.StringVar(&req.Package, "package", "", "package name in packages_dir of .super-build.toml")
	f.StringVar(&req.PackagePath, "package-path", "", "package folder, relative to the repository root")
}

func (a *app) runPackage(c *cobra.Command, req *spm.RunRequest, args []string) (*model.Result, error) {
	var err error
	if req.Timeout, err = a.duration("--timeout", a.timeout); err != nil {
		return nil, err
	}
	if req.WaitTimeout, err = a.duration("--wait-timeout", a.waitTimeout); err != nil {
		return nil, err
	}
	req.ExtraArgs = args
	req.Alone = a.alone
	req.TimeoutSet, req.Reason = c.Flags().Changed("timeout"), a.reason
	env, err := a.env()
	if err != nil {
		return nil, err
	}
	return spm.Execute(c.Context(), env, *req, a.stderr), nil
}

// slotCmd runs a build that does not use super-build inside the same limit.
func (a *app) slotCmd() *cobra.Command {
	return &cobra.Command{
		Use: "slot -- COMMAND [arguments]", Short: "Wait for a build slot, then run any command in it",
		Long: `Wait for a build slot, then run any command in it, for example a script that calls xcodebuild.

Without a time limit the command replaces super-build. With a time limit,
super-build forwards input, output and signals and returns the command's exit code.
It stops the command and its children at the limit. A machine turn limit exits with 76. Other timeouts exit with 124.
A super-build command in the script uses the same slot.`,
		RunE: a.work("slot", func(c *cobra.Command, args []string) (*model.Result, error) {
			return nil, a.runSlot(c, args)
		}),
	}
}

func (a *app) runSlot(c *cobra.Command, args []string) error {
	if c.ArgsLenAtDash() != 0 || len(args) == 0 {
		return model.Errorf(model.CodeUsage, "slot needs a command after --").
			Steps("super-build slot -- ./build.sh")
	}
	timeout, err := a.duration("--timeout", a.timeout)
	if err != nil {
		return err
	}
	limit, err := a.duration("--wait-timeout", a.waitTimeout)
	if err != nil {
		return err
	}
	env, err := a.env()
	if err != nil {
		return err
	}
	turn, err := slots.DecideTurn(&env.Settings, slots.TurnInput{Timeout: timeout, TimeoutSet: c.Flags().Changed("timeout"), Alone: a.alone, Reason: a.reason})
	if err != nil {
		return err
	}
	turn.Announce(a.stderr)
	timeout = turn.Limit
	if timeout > 0 {
		// The slot helper replaces itself, so it cannot return a CLI usage error.
		if _, err := exec.LookPath(args[0]); err != nil {
			return model.Errorf(model.CodeUsage, "start %s: %v", args[0], err)
		}
	}
	env.WarnSettings(a.stderr)
	opts := env.SlotOptions(limit, a.alone, turn, a.stderr)
	opts.RequireLock = a.alone || (timeout > 0 && !turn.MachineLimit)
	slot, err := slots.Acquire(c.Context(), opts, "slot "+filepath.Base(args[0]), env.RepoRoot)
	if err != nil {
		return err
	}
	defer slot.Release()
	if timeout == 0 {
		return model.Errorf(model.CodeUsage, "start %s: %v", args[0], slot.Become(args))
	}

	signals := make(chan os.Signal, 3)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	if c.Context().Err() != nil {
		e := model.Errorf(model.CodeCancelled, "%s was cancelled before it started", args[0])
		e.ExitCode = 130
		return e
	}
	name, argv := slot.Command(args[0], args[1:])
	res, err := proc.Run(a.parent, proc.RunOptions{
		Name: name, Args: argv, Env: append(os.Environ(), slot.Env()...),
		Stdin: os.Stdin, Stdout: a.stdout, Stderr: a.stderr,
		Timeout: timeout, ForwardSignals: signals,
	})
	if res.StartFailed {
		return model.Errorf(model.CodeUsage, "%v", err)
	}
	a.exitCode = res.ExitCode
	if res.TimedOut {
		e := turn.TimeoutError(fmt.Sprintf("stopped %q and its children after %s", args[0], timeout))
		if e.Code == model.CodeTurnLimit {
			a.exitCode = model.ExitTurnLimit
		}
		// Only stderr: stdout belongs to the command, and a script may read it.
		fmt.Fprintf(a.stderr, "super-build: %s: %s\n", e.Code, e.Message)
		for _, step := range e.NextSteps {
			fmt.Fprintf(a.stderr, "super-build: next: %s\n", step)
		}
	} else if res.Signal == syscall.SIGINT || res.Signal == syscall.SIGTERM || res.Signal == syscall.SIGHUP {
		// A shell distinguishes death by Ctrl-C from an ordinary exit 130
		// when deciding whether to continue a loop. Re-raising a crash signal
		// instead would make the Go runtime report a crash of super-build.
		signal.Reset(res.Signal)
		_ = syscall.Kill(os.Getpid(), res.Signal)
		// Another thread can get the signal, so do not let the normal exit win.
		time.Sleep(time.Second)
	}
	return nil
}

func (a *app) appCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "app", Short: "Control an app that xcode run started"}
	var pid int
	var bundleID string
	stop := &cobra.Command{
		Use: "stop", Short: "Quit an app by process id or bundle id", Args: cobra.NoArgs,
		RunE: a.work("app_stop", func(c *cobra.Command, _ []string) (*model.Result, error) {
			rep, err := device.StopApp(c.Context(), pid, bundleID)
			if err != nil {
				var known *model.Error
				if !errors.As(err, &known) {
					err = model.Errorf(model.CodeStopFailed, "%v", err)
				}
				return nil, err
			}
			r := model.NewResult("app_stop")
			r.OK, r.Stop = true, rep
			return r, nil
		}),
	}
	stop.Flags().IntVar(&pid, "pid", 0, "process id")
	stop.Flags().StringVar(&bundleID, "bundle-id", "", "bundle id, for example com.example.App")
	cmd.AddCommand(stop)
	return cmd
}
