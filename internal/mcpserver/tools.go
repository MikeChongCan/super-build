package mcpserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The input types below become the JSON schemas of the tools.

type repoInput struct {
	RepoRoot string `json:"repo_root,omitempty" jsonschema:"Absolute path of the git worktree to use. Default: the folder where the MCP server started"`
}

type targetInput struct {
	Scheme               string `json:"scheme,omitempty" jsonschema:"Scheme name. Default: default_scheme in .super-build.toml, or the only scheme"`
	Project              string `json:"project,omitempty" jsonschema:".xcodeproj path, relative to the repository root"`
	Workspace            string `json:"workspace,omitempty" jsonschema:".xcworkspace path, relative to the repository root"`
	Platform             string `json:"platform,omitempty" jsonschema:"macos, ios-simulator or ios-device. Default: from the config or the build settings"`
	Configuration        string `json:"configuration,omitempty" jsonschema:"Build configuration. Default: Debug"`
	Arch                 string `json:"arch,omitempty" jsonschema:"macOS architecture. Default: the architecture of this Mac"`
	Destination          string `json:"destination,omitempty" jsonschema:"Complete -destination argument for xcodebuild"`
	Device               string `json:"device,omitempty" jsonschema:"Name or UDID of the simulator, iPhone or iPad"`
	SkipMacroValidation  *bool  `json:"skip_macro_validation,omitempty" jsonschema:"Build Swift macros without approval in Xcode. Ask the user first. Default: the user config"`
	SkipPluginValidation *bool  `json:"skip_plugin_validation,omitempty" jsonschema:"Run package plugins without approval in Xcode. Ask the user first. Default: the user config"`
}

type xcodeInput struct {
	repoInput
	targetInput
	DryRun         bool     `json:"dry_run,omitempty" jsonschema:"Return the xcodebuild command and change nothing"`
	CacheRemarks   *bool    `json:"cache_remarks,omitempty" jsonschema:"Write one cache hit or miss per task to the raw log"`
	ExtraArgs      []string `json:"extra_args,omitempty" jsonschema:"More arguments for xcodebuild"`
	TimeoutSec     int      `json:"timeout_sec,omitempty" jsonschema:"Stop after this many seconds once the slot is acquired. Default: 30 minutes when alone, and at most max_turn of this Mac"`
	Reason         string   `json:"reason,omitempty" jsonschema:"Required for an explicit timeout above max_turn. Waiting builds see this text. Up to 200 characters"`
	WaitTimeoutSec int      `json:"wait_timeout_sec,omitempty" jsonschema:"Give up when no build slot is free after this many seconds. Default: no limit"`
	Alone          bool     `json:"alone,omitempty" jsonschema:"Wait until no other build runs, and let no other build start until this one ends. For tests with time limits"`
}

type xcodeTestInput struct {
	xcodeInput
	OnlyTesting []string `json:"only_testing,omitempty" jsonschema:"Run only these tests: Target/Class/method"`
	SkipTesting []string `json:"skip_testing,omitempty" jsonschema:"Skip these tests: Target/Class/method"`
}

type appPathInput struct {
	repoInput
	targetInput
	ExtraArgs []string `json:"extra_args,omitempty" jsonschema:"More arguments for xcodebuild"`
}

type xcodeRunInput struct {
	xcodeInput
	AppPath          string            `json:"app_path,omitempty" jsonschema:"Start this .app instead of the one that the scheme builds"`
	Args             []string          `json:"args,omitempty" jsonschema:"Arguments of the app"`
	Env              map[string]string `json:"env,omitempty" jsonschema:"Environment variables of the app"`
	LogDurationSec   *int              `json:"log_duration_sec,omitempty" jsonschema:"Read the app log for this time, 0 to 120. Default: 10"`
	LaunchTimeoutSec int               `json:"launch_timeout_sec,omitempty" jsonschema:"Wait this long for the start on an iPhone or iPad. Default: 30"`
	LogPredicate     string            `json:"log_predicate,omitempty" jsonschema:"Filter for the app log"`
	StopAfter        bool              `json:"stop_after,omitempty" jsonschema:"Stop the app after reading its log"`
}

type spmInput struct {
	repoInput
	Package        string   `json:"package,omitempty" jsonschema:"Package name in packages_dir of .super-build.toml"`
	PackagePath    string   `json:"package_path,omitempty" jsonschema:"Package folder, relative to the repository root. Default: the repository root"`
	Triple         string   `json:"triple,omitempty" jsonschema:"Target triple, for example x86_64-apple-macosx15.0"`
	BuildSystem    string   `json:"build_system,omitempty" jsonschema:"SwiftPM build system: native or swiftbuild"`
	Jobs           int      `json:"jobs,omitempty" jsonschema:"Number of parallel build jobs. Default: decided by swift"`
	DryRun         bool     `json:"dry_run,omitempty" jsonschema:"Return the swift command and run nothing"`
	ExtraArgs      []string `json:"extra_args,omitempty" jsonschema:"More arguments for swift"`
	TimeoutSec     int      `json:"timeout_sec,omitempty" jsonschema:"Stop after this many seconds once the slot is acquired. Default: the project limit for tests, else 30 minutes when alone, and at most max_turn of this Mac"`
	Reason         string   `json:"reason,omitempty" jsonschema:"Required for an explicit timeout above max_turn. Waiting builds see this text. Up to 200 characters"`
	WaitTimeoutSec int      `json:"wait_timeout_sec,omitempty" jsonschema:"Give up when no build slot is free after this many seconds. Default: no limit"`
	Alone          bool     `json:"alone,omitempty" jsonschema:"Wait until no other build runs, and let no other build start until this one ends. For tests with time limits"`
}

type spmBuildInput struct {
	spmInput
	Target string `json:"target,omitempty" jsonschema:"Build only this target"`
}

type spmTestInput struct {
	spmInput
	Filter string `json:"filter,omitempty" jsonschema:"Run only tests that match this regular expression"`
	Skip   string `json:"skip,omitempty" jsonschema:"Skip tests that match this regular expression"`
}

type xtoolBuildInput struct {
	repoInput
	Package        string   `json:"package,omitempty" jsonschema:"Package name in packages_dir of .super-build.toml"`
	PackagePath    string   `json:"package_path,omitempty" jsonschema:"Package folder, relative to the repository root. Default: the repository root"`
	Configuration  string   `json:"configuration,omitempty" jsonschema:"debug or release. Default debug"`
	Triple         string   `json:"triple,omitempty" jsonschema:"Target triple. Default arm64-apple-ios"`
	IPA            bool     `json:"ipa,omitempty" jsonschema:"Make an .ipa file instead of an .app folder"`
	Sign           bool     `json:"sign,omitempty" jsonschema:"Sign the app. Needs xtool auth login first"`
	DryRun         bool     `json:"dry_run,omitempty" jsonschema:"Return the xtool command and run nothing"`
	ExtraArgs      []string `json:"extra_args,omitempty" jsonschema:"More arguments for xtool dev build"`
	TimeoutSec     int      `json:"timeout_sec,omitempty" jsonschema:"Stop after this many seconds once the slot is acquired"`
	Reason         string   `json:"reason,omitempty" jsonschema:"Required for an explicit timeout above max_turn. Up to 200 characters"`
	WaitTimeoutSec int      `json:"wait_timeout_sec,omitempty" jsonschema:"Give up when no build slot is free after this many seconds. Default: no limit"`
	Alone          bool     `json:"alone,omitempty" jsonschema:"Wait until no other build runs, and let no other build start until this one ends"`
}

type appStopInput struct {
	PID      int    `json:"pid,omitempty" jsonschema:"Process id"`
	BundleID string `json:"bundle_id,omitempty" jsonschema:"Bundle id, for example com.example.App"`
}

type cacheStatusInput struct{}

type cacheCleanInput struct {
	DryRun         bool `json:"dry_run,omitempty" jsonschema:"Show what would be deleted, and delete nothing"`
	MinFreeGB      *int `json:"min_free_gb,omitempty" jsonschema:"Delete until the disk has this much free space"`
	MaxTotalGB     *int `json:"max_total_gb,omitempty" jsonschema:"Delete the oldest DerivedData above this total"`
	MaxIdleDays    *int `json:"max_idle_days,omitempty" jsonschema:"Delete folders that were not used for this many days"`
	CASMaxGB       *int `json:"cas_max_gb,omitempty" jsonschema:"Delete the compilation cache above this size"`
	HostToolsMaxGB *int `json:"host_tools_max_gb,omitempty" jsonschema:"Delete the oldest shared host tools above this size"`
}

type jobStartInput struct {
	Tool string         `json:"tool" jsonschema:"Name of the tool to run, for example xcode_build, xcode_test or spm_test"`
	Args map[string]any `json:"args,omitempty" jsonschema:"Arguments of that tool"`
}

type jobIDInput struct {
	JobID string `json:"job_id" jsonschema:"The job_id from job_start"`
}

// args collects command-line arguments. Empty values add nothing.
type args []string

func (a *args) str(flag, v string) {
	if v != "" {
		*a = append(*a, flag+"="+v) // one word, so a value with a leading dash stays a value
	}
}

func (a *args) num(flag string, v int) {
	if v != 0 {
		a.str(flag, strconv.Itoa(v))
	}
}

func (a *args) ptr(flag string, v *int) {
	if v != nil {
		a.str(flag, strconv.Itoa(*v))
	}
}

func (a *args) bool(flag string, v bool) {
	if v {
		*a = append(*a, flag)
	}
}

// state passes true and false on. Only a missing value adds nothing.
func (a *args) state(flag string, v *bool) {
	if v != nil {
		a.str(flag, strconv.FormatBool(*v))
	}
}

func (a *args) list(flag string, values []string) {
	for _, v := range values {
		*a = append(*a, flag+"="+v)
	}
}

func (a *args) extra(values []string) {
	if len(values) > 0 {
		*a = append(append(*a, "--"), values...)
	}
}

func command(words ...string) *args {
	a := args(append(words, "--format=json"))
	return &a
}

func (in repoInput) add(a *args) { a.str("--repo", in.RepoRoot) }

func (in targetInput) add(a *args) {
	a.str("--scheme", in.Scheme)
	a.str("--project", in.Project)
	a.str("--workspace", in.Workspace)
	a.str("--platform", in.Platform)
	a.str("--configuration", in.Configuration)
	a.str("--arch", in.Arch)
	a.str("--destination", in.Destination)
	a.str("--device", in.Device)
	a.state("--skip-macro-validation", in.SkipMacroValidation)
	a.state("--skip-plugin-validation", in.SkipPluginValidation)
}

func (in xcodeInput) add(a *args) {
	in.repoInput.add(a)
	in.targetInput.add(a)
	a.num("--timeout", in.TimeoutSec)
	a.str("--reason", in.Reason)
	a.num("--wait-timeout", in.WaitTimeoutSec)
	a.bool("--alone", in.Alone)
	a.state("--cache-remarks", in.CacheRemarks)
	a.bool("--dry-run", in.DryRun)
}

func (in spmInput) add(a *args) {
	in.repoInput.add(a)
	a.num("--timeout", in.TimeoutSec)
	a.str("--reason", in.Reason)
	a.num("--wait-timeout", in.WaitTimeoutSec)
	a.bool("--alone", in.Alone)
	a.str("--package", in.Package)
	a.str("--package-path", in.PackagePath)
	a.str("--triple", in.Triple)
	a.str("--build-system", in.BuildSystem)
	a.num("--jobs", in.Jobs)
	a.bool("--dry-run", in.DryRun)
}

// childTool is a tool that runs one CLI command as a child process.
type childTool struct {
	name, description string
	register          func(h *Host, t childTool)
	// parse turns the JSON arguments of job_start into command-line arguments.
	parse func(raw []byte) ([]string, error)
	// job says that job_start accepts the tool.
	job bool
}

func tool[In any](name, description string, job bool, argv func(In) []string) childTool {
	return childTool{
		name: name, description: description, job: job,
		register: func(h *Host, t childTool) {
			mcp.AddTool(h.server, &mcp.Tool{Name: t.name, Description: t.description}, syncHandler(h, t.name, argv))
		},
		parse: func(raw []byte) ([]string, error) {
			var in In
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&in); err != nil {
				return nil, fmt.Errorf("arguments of %s: %w", name, err)
			}
			return argv(in), nil
		},
	}
}

func xcodeTool(name, action, description string) childTool {
	return tool(name, description, true, func(in xcodeInput) []string {
		a := command("xcode", action)
		in.add(a)
		a.extra(in.ExtraArgs)
		return *a
	})
}

func xcodeTestTool(name, action, description string) childTool {
	return tool(name, description, true, func(in xcodeTestInput) []string {
		a := command("xcode", action)
		in.xcodeInput.add(a)
		a.list("--only-testing", in.OnlyTesting)
		a.list("--skip-testing", in.SkipTesting)
		a.extra(in.ExtraArgs)
		return *a
	})
}

var childTools = []childTool{
	xcodeTool("xcode_build", "build", "Build an Xcode scheme with the shared compilation cache. Use job_start for builds that can take minutes"),
	xcodeTestTool("xcode_test", "test", "Build an Xcode scheme and run its tests"),
	xcodeTestTool("xcode_build_for_testing", "build-for-testing", "Build an Xcode scheme and its tests, and do not run them"),
	xcodeTestTool("xcode_test_without_building", "test-without-building", "Run the tests of the last xcode_build_for_testing"),
	xcodeTool("xcode_clean", "clean", "Delete the build products of this worktree. The shared cache stays"),
	tool("xcode_app_path", "Return the path of the built app", true, func(in appPathInput) []string {
		a := command("xcode", "app-path")
		in.repoInput.add(a)
		in.targetInput.add(a)
		a.extra(in.ExtraArgs)
		return *a
	}),
	tool("xcode_run", "Build an Xcode scheme, start its app on this Mac, a simulator or a device, and return the app log", true, func(in xcodeRunInput) []string {
		a := command("xcode", "run")
		in.xcodeInput.add(a)
		a.str("--app-path", in.AppPath)
		a.ptr("--log-seconds", in.LogDurationSec)
		a.num("--launch-timeout", in.LaunchTimeoutSec)
		a.str("--log-predicate", in.LogPredicate)
		a.bool("--stop-after", in.StopAfter)
		for _, k := range slices.Sorted(maps.Keys(in.Env)) {
			a.str("--env", k+"="+in.Env[k])
		}
		a.list("--arg", in.Args)
		a.extra(in.ExtraArgs)
		return *a
	}),
	tool("spm_build", "Run swift build for one Swift package", true, func(in spmBuildInput) []string {
		a := command("spm", "build")
		in.spmInput.add(a)
		a.str("--target", in.Target)
		a.extra(in.ExtraArgs)
		return *a
	}),
	tool("xtool_build", "Build an iOS app from a Swift package with xtool, also on Linux", true, func(in xtoolBuildInput) []string {
		a := command("xtool", "build")
		in.repoInput.add(a)
		a.num("--timeout", in.TimeoutSec)
		a.str("--reason", in.Reason)
		a.num("--wait-timeout", in.WaitTimeoutSec)
		a.bool("--alone", in.Alone)
		a.str("--package", in.Package)
		a.str("--package-path", in.PackagePath)
		a.str("--configuration", in.Configuration)
		a.str("--triple", in.Triple)
		a.bool("--ipa", in.IPA)
		a.bool("--sign", in.Sign)
		a.bool("--dry-run", in.DryRun)
		a.extra(in.ExtraArgs)
		return *a
	}),
	tool("spm_test", "Run swift test for one Swift package. Only one run without a filter can run on this Mac at a time", true, func(in spmTestInput) []string {
		a := command("spm", "test")
		in.spmInput.add(a)
		a.str("--filter", in.Filter)
		a.str("--skip", in.Skip)
		a.extra(in.ExtraArgs)
		return *a
	}),
	tool("targets_list", "List schemes, Swift packages, simulators and devices", false, func(in repoInput) []string {
		a := command("targets", "list")
		in.add(a)
		return *a
	}),
	tool("app_stop", "Quit an app by process id or bundle id", false, func(in appStopInput) []string {
		a := command("app", "stop")
		a.num("--pid", in.PID)
		a.str("--bundle-id", in.BundleID)
		return *a
	}),
	tool("cache_status", "Show the size and the last use of every cache folder", false, func(cacheStatusInput) []string {
		return *command("cache", "status")
	}),
	tool("cache_clean", "Delete old cache folders that super-build created. Limits that are not given come from the user config", true, func(in cacheCleanInput) []string {
		a := command("cache", "clean")
		a.bool("--dry-run", in.DryRun)
		a.ptr("--min-free-gb", in.MinFreeGB)
		a.ptr("--max-total-gb", in.MaxTotalGB)
		a.ptr("--max-idle-days", in.MaxIdleDays)
		a.ptr("--cas-max-gb", in.CASMaxGB)
		a.ptr("--host-tools-max-gb", in.HostToolsMaxGB)
		return *a
	}),
	tool("doctor", "Check the config, Xcode, the paths and the disk, and show which builds run and wait on this Mac", false, func(in repoInput) []string {
		a := command("doctor")
		in.add(a)
		return *a
	}),
}

// jobArgs returns the command-line arguments for a tool that job_start runs.
func jobArgs(name string, raw map[string]any) ([]string, error) {
	for _, t := range childTools {
		if t.name == name && t.job {
			if raw == nil {
				raw = map[string]any{}
			}
			data, err := json.Marshal(raw)
			if err != nil {
				return nil, err
			}
			return t.parse(data)
		}
	}
	var names []string
	for _, t := range childTools {
		if t.job {
			names = append(names, t.name)
		}
	}
	return nil, fmt.Errorf("job_start cannot run %q; use one of %v", name, names)
}
