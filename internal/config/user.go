package config

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/paths"
)

const (
	SPMBuildDirPackage = "package"
	SPMBuildDirCache   = "cache"
)

// User is ~/.config/super-build/config.toml. It holds what only the owner of the Mac may decide.
type User struct {
	Cache  UserCache  `toml:"cache" json:"cache,omitzero"`
	Trust  UserTrust  `toml:"trust" json:"trust,omitzero"`
	Builds UserBuilds `toml:"builds" json:"builds,omitzero"`
	SPM    UserSPM    `toml:"spm" json:"spm,omitzero"`

	Simulator UserSimulator `toml:"simulator" json:"simulator,omitzero"`
}

type UserSimulator struct {
	Slim *bool `toml:"slim" json:"slim,omitempty" jsonschema:"Before xcode test and xcode run, turn off simulator background services with simslim to save memory. Default true"`
}

type UserSPM struct {
	BuildDir *string `toml:"build_dir" json:"build_dir,omitempty" jsonschema:"Where SwiftPM writes build files: package (default, <package>/.build) or cache (managed cache folder)"`
}

const MaxTurnSeconds = int64(math.MaxInt64 / time.Second)

// A named type lets the schema describe both TOML representations of max_turn.
type MaxTurnValue any

type UserBuilds struct {
	MaxParallel   *int         `toml:"max_parallel" json:"max_parallel,omitempty" jsonschema:"Builds and tests at the same time on this Mac. The others wait. Default: one for every 8 cores and 16 GB of memory, at least 1. 0 = no limit"`
	ExtraBuilds   *int         `toml:"extra_builds" json:"extra_builds,omitempty" jsonschema:"Extra builds allowed when the Mac has room. Default 0"`
	MaxPerProject *int         `toml:"max_per_project" json:"max_per_project,omitempty" jsonschema:"Places per repository when another project waits. Default 0 = no limit"`
	MaxTurn       MaxTurnValue `toml:"max_turn" json:"max_turn,omitempty" jsonschema:"Longest turn of a local build without --reason, as a duration string or whole seconds. Default: no limit. 0 = no limit"`
}

type UserCache struct {
	CASLimitGB     *int `toml:"cas_limit_gb" json:"cas_limit_gb,omitempty" jsonschema:"Xcode trims the compilation cache to this size. Default 60. 0 = the default of Xcode"`
	CASMaxGB       *int `toml:"cas_max_gb" json:"cas_max_gb,omitempty" jsonschema:"Delete the compilation cache above this size. Default 100. 0 = no limit"`
	HostToolsMaxGB *int `toml:"host_tools_max_gb" json:"host_tools_max_gb,omitempty" jsonschema:"Delete the least recently used shared host tools above this size. Default 10. 0 = no limit"`
	MaxTotalGB     *int `toml:"max_total_gb" json:"max_total_gb,omitempty" jsonschema:"Delete the least recently used DerivedData above this total. Default 200. 0 = no limit"`
	MinFreeGB      *int `toml:"min_free_gb" json:"min_free_gb,omitempty" jsonschema:"Delete cache folders when the disk has less free space. Default 40. 0 = no limit"`
	MaxIdleDays    *int `toml:"max_idle_days" json:"max_idle_days,omitempty" jsonschema:"Delete cache folders that were not used for this many days, or for one day when their worktree is deleted. Default 14. 0 = no limit"`
}

type UserTrust struct {
	SkipMacroValidation  *bool `toml:"skip_macro_validation" json:"skip_macro_validation,omitempty" jsonschema:"Build Swift macros without approval in Xcode. Default false"`
	SkipPluginValidation *bool `toml:"skip_plugin_validation" json:"skip_plugin_validation,omitempty" jsonschema:"Run package plugins without approval in Xcode. Default false"`
}

// Limits are the cache limits after flags, environment, user file and defaults.
type Limits struct {
	CASLimitGB     int
	CASMaxGB       int
	HostToolsMaxGB int
	MaxTotalGB     int
	MinFreeGB      int
	MaxIdleDays    int
}

// Settings are all machine settings after environment, user file and defaults.
type Settings struct {
	CacheRoot      string
	XcodeCacheRoot string
	XcodeHostTools bool
	// DerivedData, CASPath and HostToolsRoot are folders that the user picked. Empty means: inside
	// CacheRoot. super-build never marks and never cleans them.
	DerivedData   string
	CASPath       string
	HostToolsRoot string

	CASLimitBytes        *int
	Limits               Limits
	SkipMacroValidation  bool
	SkipPluginValidation bool
	SPMBuildDir          string // package or cache
	SlimSimulators       bool

	MaxBuilds      int // builds at the same time; 0: no limit
	ExtraBuilds    int
	MaxPerProject  int
	NoExtra        bool
	NoProjectLimit bool
	MaxTurn        time.Duration
	MaxTurnFromEnv bool
	SlotsDir       string // the same for all cache folders, because the limit is for the whole Mac
	SlotOwner      string // set by the super-build command that started this one
	CI             bool

	DeveloperDir   string // DEVELOPER_DIR or SUPER_BUILD_XCODE_DEVELOPER_DIR
	XcodeSearchDir string
	Configuration  string
	CacheRemarks   bool
	AutoClean      bool
	LockWait       time.Duration
	TailLines      int
	Warnings       []string
}

// EnvInfo describes one environment variable for `super-build schema`.
type EnvInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	apply       func(s *Settings, v string) error
	isPath      bool
}

func setInt(field func(*Settings) *int) func(*Settings, string) error {
	return func(s *Settings, v string) error {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return fmt.Errorf("%q is not a number of 0 or more", v)
		}
		*field(s) = n
		return nil
	}
}

func setBool(field func(*Settings) *bool) func(*Settings, string) error {
	return func(s *Settings, v string) error {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("%q is not true or false", v)
		}
		*field(s) = b
		return nil
	}
}

func parseSPMBuildDir(v string) (string, error) {
	switch v {
	case SPMBuildDirPackage, SPMBuildDirCache:
		return v, nil
	default:
		return "", fmt.Errorf("%q is not %s or %s", v, SPMBuildDirPackage, SPMBuildDirCache)
	}
}

func envVar(name, description string, apply func(*Settings, string) error) EnvInfo {
	return EnvInfo{Name: name, Description: description, apply: apply}
}

func pathVar(name, description string, field func(*Settings) *string) EnvInfo {
	return EnvInfo{Name: name, Description: description, isPath: true, apply: func(s *Settings, v string) error {
		*field(s) = paths.AbsReal(v)
		return nil
	}}
}

// EnvInfos is the complete list of environment variables. The order is the order of application.
var EnvInfos = []EnvInfo{
	pathVar("SUPER_BUILD_CACHE_ROOT", "Cache folder. Default ~/Library/Caches/super-build", func(s *Settings) *string { return &s.CacheRoot }),
	pathVar("SUPER_BUILD_XCODE_CACHE_ROOT", "Xcode DerivedData root for worktree and compilation caches", func(s *Settings) *string { return &s.XcodeCacheRoot }),
	pathVar("SUPER_BUILD_DERIVED_DATA", "DerivedData folder that you manage. Never cleaned", func(s *Settings) *string { return &s.DerivedData }),
	pathVar("SUPER_BUILD_CAS_PATH", "Compilation cache folder that you manage. Never cleaned", func(s *Settings) *string { return &s.CASPath }),
	envVar("SUPER_BUILD_XCODE_HOST_TOOLS", "Manage new sk-host-tools.noindex entries under SUPER_BUILD_XCODE_CACHE_ROOT", setBool(func(s *Settings) *bool { return &s.XcodeHostTools })),
	pathVar("SUPER_BUILD_HOST_TOOLS_ROOT", "Shared host tools folder that you manage. Never cleaned", func(s *Settings) *string { return &s.HostToolsRoot }),
	envVar("SUPER_BUILD_CAS_LIMIT_GB", "Overrides [cache] cas_limit_gb", setInt(func(s *Settings) *int { return &s.Limits.CASLimitGB })),
	envVar("SUPER_BUILD_CAS_LIMIT_BYTES", "Exact Xcode cache limit in bytes. Overrides SUPER_BUILD_CAS_LIMIT_GB", func(s *Settings, v string) error {
		s.CASLimitBytes = new(int)
		return setInt(func(*Settings) *int { return s.CASLimitBytes })(s, v)
	}),
	envVar("SUPER_BUILD_CAS_MAX_GB", "Overrides [cache] cas_max_gb", setInt(func(s *Settings) *int { return &s.Limits.CASMaxGB })),
	envVar("SUPER_BUILD_HOST_TOOLS_MAX_GB", "Overrides [cache] host_tools_max_gb", setInt(func(s *Settings) *int { return &s.Limits.HostToolsMaxGB })),
	envVar("SUPER_BUILD_MAX_TOTAL_GB", "Overrides [cache] max_total_gb", setInt(func(s *Settings) *int { return &s.Limits.MaxTotalGB })),
	envVar("SUPER_BUILD_MIN_FREE_GB", "Overrides [cache] min_free_gb", setInt(func(s *Settings) *int { return &s.Limits.MinFreeGB })),
	envVar("SUPER_BUILD_MAX_IDLE_DAYS", "Overrides [cache] max_idle_days", setInt(func(s *Settings) *int { return &s.Limits.MaxIdleDays })),
	envVar("SUPER_BUILD_SKIP_MACRO_VALIDATION", "Overrides [trust] skip_macro_validation", setBool(func(s *Settings) *bool { return &s.SkipMacroValidation })),
	envVar("SUPER_BUILD_SKIP_PLUGIN_VALIDATION", "Overrides [trust] skip_plugin_validation", setBool(func(s *Settings) *bool { return &s.SkipPluginValidation })),
	envVar("SUPER_BUILD_SPM_BUILD_DIR", "Overrides [spm] build_dir: package or cache", func(s *Settings, v string) error {
		mode, err := parseSPMBuildDir(v)
		if err != nil {
			return err
		}
		s.SPMBuildDir = mode
		return nil
	}),
	envVar("SUPER_BUILD_SLIM_SIMULATORS", "Overrides [simulator] slim", setBool(func(s *Settings) *bool { return &s.SlimSimulators })),
	envVar("SUPER_BUILD_MAX_PARALLEL", "Overrides [builds] max_parallel", setInt(func(s *Settings) *int { return &s.MaxBuilds })),
	envVar("SUPER_BUILD_EXTRA_BUILDS", "Overrides [builds] extra_builds", setInt(func(s *Settings) *int { return &s.ExtraBuilds })),
	envVar("SUPER_BUILD_MAX_PER_PROJECT", "Overrides [builds] max_per_project", setInt(func(s *Settings) *int { return &s.MaxPerProject })),
	envVar("SUPER_BUILD_NO_EXTRA", "Use a normal place and block extra starts while this build runs", setBool(func(s *Settings) *bool { return &s.NoExtra })),
	envVar("SUPER_BUILD_NO_PROJECT_LIMIT", "Exempt this build from max_per_project, but count it for other builds", setBool(func(s *Settings) *bool { return &s.NoProjectLimit })),
	envVar("SUPER_BUILD_MAX_TURN", "Overrides [builds] max_turn", func(s *Settings, v string) error {
		d, err := ParseDuration(v)
		if err != nil {
			return err
		}
		s.MaxTurn = d
		s.MaxTurnFromEnv = true
		return nil
	}),
	pathVar("SUPER_BUILD_SLOTS_DIR", "Folder for the build slots. Only builds with the same folder share a limit. Default ~/Library/Application Support/super-build/slots", func(s *Settings) *string { return &s.SlotsDir }),
	envVar("SUPER_BUILD_SLOT", "super-build sets it for its child processes, so that a build inside a build does not wait for itself. Do not set it", func(s *Settings, v string) error { s.SlotOwner = v; return nil }),
	pathVar("SUPER_BUILD_XCODE_DEVELOPER_DIR", "Contents/Developer folder of the Xcode to use", func(s *Settings) *string { return &s.DeveloperDir }),
	pathVar("DEVELOPER_DIR", "Standard Xcode variable. Used before every other Xcode choice", func(s *Settings) *string { return &s.DeveloperDir }),
	pathVar("SUPER_BUILD_XCODE_SEARCH_DIR", "Folder with Xcode*.app for a pinned version. Default /Applications", func(s *Settings) *string { return &s.XcodeSearchDir }),
	envVar("SUPER_BUILD_CONFIGURATION", "Default build configuration. Default Debug", func(s *Settings, v string) error { s.Configuration = v; return nil }),
	envVar("SUPER_BUILD_CACHE_REMARKS", "true prints one cache remark per task to the raw log", setBool(func(s *Settings) *bool { return &s.CacheRemarks })),
	envVar("SUPER_BUILD_AUTOCLEAN", "false stops the cleanup before builds. Default true, and false when CI=true", setBool(func(s *Settings) *bool { return &s.AutoClean })),
	envVar("SUPER_BUILD_LOCK_WAIT_SEC", "Seconds to wait for a busy worktree. Default 3", func(s *Settings, v string) error {
		var n int
		if err := setInt(func(*Settings) *int { return &n })(s, v); err != nil {
			return err
		}
		s.LockWait = time.Duration(n) * time.Second
		return nil
	}),
	envVar("SUPER_BUILD_TAIL_LINES", "Raw log lines to show when a failure has no parsed error. Default 40", setInt(func(s *Settings) *int { return &s.TailLines })),
}

// AbsoluteEnv returns the variables of environ for a process that runs in another folder: every
// setting with a relative path becomes absolute.
func AbsoluteEnv(environ []string) []string {
	out := slices.Clone(environ)
	for i, kv := range out {
		name, v, _ := strings.Cut(kv, "=")
		isPath := name == "XDG_CONFIG_HOME" || slices.ContainsFunc(EnvInfos, func(e EnvInfo) bool { return e.isPath && e.Name == name })
		if v = strings.TrimSpace(v); isPath && v != "" {
			out[i] = name + "=" + paths.AbsReal(v)
		}
	}
	return out
}

// UserFile returns the path of the user config.
func UserFile(getenv func(string) string) string {
	dir := getenv("XDG_CONFIG_HOME")
	if dir == "" {
		dir = filepath.Join(getenv("HOME"), ".config")
	}
	return filepath.Join(dir, "super-build", "config.toml")
}

// LoadSettings applies defaults, then the user file, then the environment.
func LoadSettings(getenv func(string) string) (Settings, error) {
	s := Settings{
		CacheRoot:      filepath.Join(getenv("HOME"), "Library", "Caches", "super-build"),
		Limits:         Limits{CASLimitGB: 60, CASMaxGB: 100, HostToolsMaxGB: 10, MaxTotalGB: 200, MinFreeGB: 40, MaxIdleDays: 14},
		SPMBuildDir:    SPMBuildDirPackage,
		SlimSimulators: true,
		XcodeSearchDir: "/Applications",
		Configuration:  "Debug",
		AutoClean:      getenv("CI") != "true",
		LockWait:       3 * time.Second,
		TailLines:      40,
		MaxBuilds:      defaultMaxBuilds(runtime.NumCPU(), memoryBytes()),
		// Not in Caches: when somebody empties that folder, running builds would not count anymore.
		SlotsDir: filepath.Join(getenv("HOME"), "Library", "Application Support", "super-build", "slots"),
		CI:       isCI(getenv),
	}

	path := UserFile(getenv)
	var u User
	_, undecoded, err := decode(path, &u)
	if err != nil {
		return s, err
	}
	if len(undecoded) > 0 {
		label := "unknown key"
		if len(undecoded) > 1 {
			label = "unknown keys"
		}
		// One Mac's user config is read by several super-build versions, so an unknown key must
		// warn rather than break builds in repositories pinned to an older version.
		s.Warnings = append(s.Warnings, fmt.Sprintf(
			"%s: %s: %s (ignored; may be a typing mistake or belong to a newer super-build)",
			path, label, strings.Join(unknownKeyNames(undecoded), ", "),
		))
	}
	for _, v := range []struct {
		key  string
		from *int
		to   *int
	}{
		{"[builds] max_parallel", u.Builds.MaxParallel, &s.MaxBuilds},
		{"[builds] extra_builds", u.Builds.ExtraBuilds, &s.ExtraBuilds},
		{"[builds] max_per_project", u.Builds.MaxPerProject, &s.MaxPerProject},
		{"[cache] cas_limit_gb", u.Cache.CASLimitGB, &s.Limits.CASLimitGB},
		{"[cache] cas_max_gb", u.Cache.CASMaxGB, &s.Limits.CASMaxGB},
		{"[cache] host_tools_max_gb", u.Cache.HostToolsMaxGB, &s.Limits.HostToolsMaxGB},
		{"[cache] max_total_gb", u.Cache.MaxTotalGB, &s.Limits.MaxTotalGB},
		{"[cache] min_free_gb", u.Cache.MinFreeGB, &s.Limits.MinFreeGB},
		{"[cache] max_idle_days", u.Cache.MaxIdleDays, &s.Limits.MaxIdleDays},
	} {
		if v.from == nil {
			continue
		}
		if *v.from < 0 {
			return s, model.Errorf(model.CodeConfig, "%s: %s must be 0 or more", path, v.key).Steps("Edit " + path)
		}
		*v.to = *v.from
	}
	switch v := u.Builds.MaxTurn.(type) {
	case nil:
	case string:
		d, err := ParseDuration(v)
		if err != nil {
			return s, model.Errorf(model.CodeConfig, "%s: [builds] max_turn: %v", path, err).Steps("Edit " + path)
		}
		s.MaxTurn = d
	case int64:
		if v < 0 || v > MaxTurnSeconds {
			return s, model.Errorf(model.CodeConfig, "%s: [builds] max_turn must be between 0 and %d seconds", path, MaxTurnSeconds).Steps("Edit " + path)
		}
		s.MaxTurn = time.Duration(v) * time.Second
	default:
		return s, model.Errorf(model.CodeConfig, "%s: [builds] max_turn must be a duration string or a whole number of seconds", path).Steps("Edit " + path)
	}
	if u.Trust.SkipMacroValidation != nil {
		s.SkipMacroValidation = *u.Trust.SkipMacroValidation
	}
	if u.Trust.SkipPluginValidation != nil {
		s.SkipPluginValidation = *u.Trust.SkipPluginValidation
	}
	if u.Simulator.Slim != nil {
		s.SlimSimulators = *u.Simulator.Slim
	}
	if u.SPM.BuildDir != nil {
		mode, err := parseSPMBuildDir(*u.SPM.BuildDir)
		if err != nil {
			return s, model.Errorf(model.CodeConfig, "%s: [spm] build_dir: %v", path, err).Steps("Edit " + path)
		}
		s.SPMBuildDir = mode
	}

	for _, e := range EnvInfos {
		v := strings.TrimSpace(getenv(e.Name))
		if v == "" {
			continue
		}
		if err := e.apply(&s, v); err != nil {
			return s, model.Errorf(model.CodeUsage, "%s: %v", e.Name, err).Steps("unset " + e.Name)
		}
	}
	if s.XcodeCacheRoot != "" {
		s.CacheRoot = filepath.Join(s.XcodeCacheRoot, ".super-build")
	}
	s.CacheRoot = paths.AbsReal(s.CacheRoot)
	return s, nil
}

// defaultMaxBuilds allows one build for every 8 cores and 16 GB of memory. One build already starts a
// compiler for every core. A second one only helps while the first one plans, links or tests, and each
// of these compilers can need a gigabyte.
func defaultMaxBuilds(cores int, memory uint64) int {
	n := cores / 8
	if memory > 0 { // 0: not known
		n = min(n, int(memory>>30)/16)
	}
	return max(n, 1)
}

// isCI reports whether a CI system started this process.
func isCI(getenv func(string) string) bool {
	return slices.ContainsFunc([]string{"CI", "GITLAB_CI", "GITHUB_ACTIONS"}, func(name string) bool {
		v := strings.ToLower(strings.TrimSpace(getenv(name)))
		return v != "" && v != "false" && v != "0"
	})
}

// Load reads the settings from the real environment.
func Load() (Settings, error) { return LoadSettings(os.Getenv) }
