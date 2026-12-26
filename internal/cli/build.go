package cli

import (
	"errors"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/device"
	"github.com/MikeChongCan/super-build/internal/model"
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
				var err error
				if req.Timeout, err = a.duration("--timeout", a.timeout); err != nil {
					return nil, err
				}
				if req.WaitTimeout, err = a.duration("--wait-timeout", a.waitTimeout); err != nil {
					return nil, err
				}
				req.ExtraArgs = args
				req.Alone = a.alone
				env, err := a.env()
				if err != nil {
					return nil, err
				}
				return spm.Execute(c.Context(), env, req, a.stderr), nil
			}),
		}
		f := sub.Flags()
		f.StringVar(&req.LogPath, "log", "", "path of the raw log (default: in the cache folder)")
		f.StringVar(&req.Package, "package", "", "package name in packages_dir of .super-build.toml")
		f.StringVar(&req.PackagePath, "package-path", "", "package folder, relative to the repository root")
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

// slotCmd runs a build that does not use super-build inside the same limit.
func (a *app) slotCmd() *cobra.Command {
	return &cobra.Command{
		Use: "slot -- COMMAND [arguments]", Short: "Wait for a build slot, then run any command in it",
		Long: `Wait for a build slot, then run any command in it, for example a script that calls xcodebuild.

The command replaces super-build: output and exit code are its own. A super-build command that it
starts uses the same slot. There is a JSON result only when the command did not start.`,
		RunE: a.work("slot", func(c *cobra.Command, args []string) (*model.Result, error) {
			if c.ArgsLenAtDash() != 0 || len(args) == 0 {
				return nil, model.Errorf(model.CodeUsage, "slot needs a command after --").
					Steps("super-build slot -- ./build.sh")
			}
			if a.timeout != "" {
				return nil, model.Errorf(model.CodeUsage, "slot has no --timeout, because the command replaces super-build")
			}
			limit, err := a.duration("--wait-timeout", a.waitTimeout)
			if err != nil {
				return nil, err
			}
			env, err := a.env()
			if err != nil {
				return nil, err
			}
			env.WarnSettings(a.stderr)
			slot, err := env.TakeSlot(c.Context(), "slot "+filepath.Base(args[0]), limit, a.alone, a.stderr)
			if err != nil {
				return nil, err
			}
			defer slot.Release()
			return nil, model.Errorf(model.CodeUsage, "start %s: %v", args[0], slot.Become(args))
		}),
	}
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
