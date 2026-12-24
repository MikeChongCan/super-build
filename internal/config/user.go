package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/paths"
)

// User is ~/.config/super-build/config.toml. It holds what only the owner of the Mac may decide.
type User struct {
	Cache UserCache `toml:"cache" json:"cache,omitzero"`
	Trust UserTrust `toml:"trust" json:"trust,omitzero"`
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

	DeveloperDir   string // DEVELOPER_DIR or SUPER_BUILD_XCODE_DEVELOPER_DIR
	XcodeSearchDir string
	Configuration  string
	CacheRemarks   bool
	AutoClean      bool
	LockWait       time.Duration
	TailLines      int
}

// EnvInfo describes one environment variable for `super-build schema`.
type EnvInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	apply       func(s *Settings, v string) error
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

func setPath(field func(*Settings) *string) func(*Settings, string) error {
	return func(s *Settings, v string) error {
		*field(s) = paths.AbsReal(v)
		return nil
	}
}

// EnvInfos is the complete list of environment variables. The order is the order of application.
var EnvInfos = []EnvInfo{
	{"SUPER_BUILD_CACHE_ROOT", "Cache folder. Default ~/Library/Caches/super-build", setPath(func(s *Settings) *string { return &s.CacheRoot })},
	{"SUPER_BUILD_XCODE_CACHE_ROOT", "Xcode DerivedData root for worktree and compilation caches", setPath(func(s *Settings) *string { return &s.XcodeCacheRoot })},
	{"SUPER_BUILD_DERIVED_DATA", "DerivedData folder that you manage. Never cleaned", setPath(func(s *Settings) *string { return &s.DerivedData })},
	{"SUPER_BUILD_CAS_PATH", "Compilation cache folder that you manage. Never cleaned", setPath(func(s *Settings) *string { return &s.CASPath })},
	{"SUPER_BUILD_XCODE_HOST_TOOLS", "Manage new sk-host-tools.noindex entries under SUPER_BUILD_XCODE_CACHE_ROOT", setBool(func(s *Settings) *bool { return &s.XcodeHostTools })},
	{"SUPER_BUILD_HOST_TOOLS_ROOT", "Shared host tools folder that you manage. Never cleaned", setPath(func(s *Settings) *string { return &s.HostToolsRoot })},
	{"SUPER_BUILD_CAS_LIMIT_GB", "Overrides [cache] cas_limit_gb", setInt(func(s *Settings) *int { return &s.Limits.CASLimitGB })},
	{"SUPER_BUILD_CAS_LIMIT_BYTES", "Exact Xcode cache limit in bytes. Overrides SUPER_BUILD_CAS_LIMIT_GB", func(s *Settings, v string) error {
		s.CASLimitBytes = new(int)
		return setInt(func(*Settings) *int { return s.CASLimitBytes })(s, v)
	}},
	{"SUPER_BUILD_CAS_MAX_GB", "Overrides [cache] cas_max_gb", setInt(func(s *Settings) *int { return &s.Limits.CASMaxGB })},
	{"SUPER_BUILD_HOST_TOOLS_MAX_GB", "Overrides [cache] host_tools_max_gb", setInt(func(s *Settings) *int { return &s.Limits.HostToolsMaxGB })},
	{"SUPER_BUILD_MAX_TOTAL_GB", "Overrides [cache] max_total_gb", setInt(func(s *Settings) *int { return &s.Limits.MaxTotalGB })},
	{"SUPER_BUILD_MIN_FREE_GB", "Overrides [cache] min_free_gb", setInt(func(s *Settings) *int { return &s.Limits.MinFreeGB })},
	{"SUPER_BUILD_MAX_IDLE_DAYS", "Overrides [cache] max_idle_days", setInt(func(s *Settings) *int { return &s.Limits.MaxIdleDays })},
	{"SUPER_BUILD_SKIP_MACRO_VALIDATION", "Overrides [trust] skip_macro_validation", setBool(func(s *Settings) *bool { return &s.SkipMacroValidation })},
	{"SUPER_BUILD_SKIP_PLUGIN_VALIDATION", "Overrides [trust] skip_plugin_validation", setBool(func(s *Settings) *bool { return &s.SkipPluginValidation })},
	{"SUPER_BUILD_XCODE_DEVELOPER_DIR", "Contents/Developer folder of the Xcode to use", setPath(func(s *Settings) *string { return &s.DeveloperDir })},
	{"DEVELOPER_DIR", "Standard Xcode variable. Used before every other Xcode choice", setPath(func(s *Settings) *string { return &s.DeveloperDir })},
	{"SUPER_BUILD_XCODE_SEARCH_DIR", "Folder with Xcode*.app for a pinned version. Default /Applications", setPath(func(s *Settings) *string { return &s.XcodeSearchDir })},
	{"SUPER_BUILD_CONFIGURATION", "Default build configuration. Default Debug", func(s *Settings, v string) error { s.Configuration = v; return nil }},
	{"SUPER_BUILD_CACHE_REMARKS", "true prints one cache remark per task to the raw log", setBool(func(s *Settings) *bool { return &s.CacheRemarks })},
	{"SUPER_BUILD_AUTOCLEAN", "false stops the cleanup before builds. Default true, and false when CI=true", setBool(func(s *Settings) *bool { return &s.AutoClean })},
	{"SUPER_BUILD_LOCK_WAIT_SEC", "Seconds to wait for a busy worktree. Default 3", func(s *Settings, v string) error {
		var n int
		if err := setInt(func(*Settings) *int { return &n })(s, v); err != nil {
			return err
		}
		s.LockWait = time.Duration(n) * time.Second
		return nil
	}},
	{"SUPER_BUILD_TAIL_LINES", "Raw log lines to show when a failure has no parsed error. Default 40", setInt(func(s *Settings) *int { return &s.TailLines })},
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
		XcodeSearchDir: "/Applications",
		Configuration:  "Debug",
		AutoClean:      getenv("CI") != "true",
		LockWait:       3 * time.Second,
		TailLines:      40,
	}

	path := UserFile(getenv)
	var u User
	_, undecoded, err := decode(path, &u)
	if err != nil {
		return s, err
	}
	if err := unknownKeys(path, undecoded); err != nil {
		return s, err
	}
	for _, v := range []struct {
		key  string
		from *int
		to   *int
	}{
		{"cas_limit_gb", u.Cache.CASLimitGB, &s.Limits.CASLimitGB},
		{"cas_max_gb", u.Cache.CASMaxGB, &s.Limits.CASMaxGB},
		{"host_tools_max_gb", u.Cache.HostToolsMaxGB, &s.Limits.HostToolsMaxGB},
		{"max_total_gb", u.Cache.MaxTotalGB, &s.Limits.MaxTotalGB},
		{"min_free_gb", u.Cache.MinFreeGB, &s.Limits.MinFreeGB},
		{"max_idle_days", u.Cache.MaxIdleDays, &s.Limits.MaxIdleDays},
	} {
		if v.from == nil {
			continue
		}
		if *v.from < 0 {
			return s, model.Errorf(model.CodeConfig, "%s: [cache] %s must be 0 or more", path, v.key).Steps("Edit " + path)
		}
		*v.to = *v.from
	}
	if u.Trust.SkipMacroValidation != nil {
		s.SkipMacroValidation = *u.Trust.SkipMacroValidation
	}
	if u.Trust.SkipPluginValidation != nil {
		s.SkipPluginValidation = *u.Trust.SkipPluginValidation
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

// Load reads the settings from the real environment.
func Load() (Settings, error) { return LoadSettings(os.Getenv) }
