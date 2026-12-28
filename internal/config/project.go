// Package config reads every setting from outside: the project file, the user file and the
// environment. Other packages get the result and never read the environment themselves.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/MikeChongCan/super-build/internal/model"
)

// ProjectFile is the name of the project config in the repository root.
const ProjectFile = ".super-build.toml"

const (
	PlatformMacOS        = "macos"
	PlatformIOSSimulator = "ios-simulator"
	PlatformIOSDevice    = "ios-device"
)

// Platforms lists the values of `platform`.
var Platforms = []string{PlatformMacOS, PlatformIOSSimulator, PlatformIOSDevice}

// Project is .super-build.toml. It is committed, so it can come from a stranger:
// it has no trust options and no cache limits.
type Project struct {
	Version       int               `toml:"version" json:"version" jsonschema:"Always 1"`
	DefaultScheme string            `toml:"default_scheme" json:"default_scheme,omitempty" jsonschema:"Scheme for commands without --scheme"`
	Xcode         Xcode             `toml:"xcode" json:"xcode,omitzero"`
	Schemes       map[string]Scheme `toml:"schemes" json:"schemes,omitempty"`
	SPM           SPM               `toml:"spm" json:"spm,omitzero"`
	Simulator     Simulator         `toml:"simulator" json:"simulator,omitzero"`
}

type Simulator struct {
	Keep []string `toml:"keep" json:"keep,omitempty" jsonschema:"Simulator services that the app or its tests need, for example store for push and StoreKit. A category or launchd label from: simslim profiles"`
}

type Xcode struct {
	Version     string `toml:"version" json:"version,omitempty" jsonschema:"Xcode version, for example 27.3. 27 matches every 27.x"`
	VersionFile string `toml:"version_file" json:"version_file,omitempty" jsonschema:"File with the Xcode version, relative to the repository root"`
}

type Scheme struct {
	Project         string            `toml:"project" json:"project,omitempty" jsonschema:".xcodeproj path, relative to the repository root"`
	Workspace       string            `toml:"workspace" json:"workspace,omitempty" jsonschema:".xcworkspace path, relative to the repository root"`
	Platform        string            `toml:"platform" json:"platform,omitempty" jsonschema:"macos, ios-simulator or ios-device. Default: read from the build settings"`
	MissingHint     string            `toml:"missing_hint" json:"missing_hint,omitempty" jsonschema:"Command or text to show when the project file does not exist"`
	PrefixMapping   *bool             `toml:"prefix_mapping" json:"prefix_mapping,omitempty" jsonschema:"Default true. False keeps #filePath real but lowers the hit rate"`
	SharedHostTools *bool             `toml:"shared_host_tools" json:"shared_host_tools,omitempty" jsonschema:"Default true. False always links macros and plugins inside the worktree's own DerivedData"`
	BuildSettings   map[string]string `toml:"build_settings" json:"build_settings,omitempty" jsonschema:"Build settings for xcodebuild. Only a plain value of a setting that names no file, for example SWIFT_VERSION, keeps host tools shared. Put all others in the Xcode target. For the worktree path, use $(SUPER_BUILD_WORKTREE) in Info.plist or in the target settings"`
	BuildEnv        map[string]string `toml:"build_env" json:"build_env,omitempty" jsonschema:"Environment of xcodebuild, also for tests (TEST_RUNNER_ prefix)"`
	LaunchEnv       map[string]string `toml:"launch_env" json:"launch_env,omitempty" jsonschema:"Environment of the app that xcode run starts"`
}

type SPM struct {
	PackagesDir    string            `toml:"packages_dir" json:"packages_dir,omitempty" jsonschema:"Folder with SwiftPM packages, relative to the repository root"`
	DefaultTimeout string            `toml:"default_timeout" json:"default_timeout,omitempty" jsonschema:"Limit of spm test, for example 880s. Default: 30 minutes when alone, otherwise no limit"`
	Timeouts       map[string]string `toml:"timeouts" json:"timeouts,omitempty" jsonschema:"Limit of spm test per package name"`
}

// UsesPrefixMapping applies the default of prefix_mapping.
func (s Scheme) UsesPrefixMapping() bool { return s.PrefixMapping == nil || *s.PrefixMapping }

// SharesHostTools applies the default of shared_host_tools.
func (s Scheme) SharesHostTools() bool { return s.SharedHostTools == nil || *s.SharedHostTools }

// Timeout returns the test limit of one package. Zero means no limit.
func (s SPM) Timeout(pkg string) time.Duration {
	v, ok := s.Timeouts[pkg]
	if !ok {
		v = s.DefaultTimeout
	}
	d, _ := ParseDuration(v) // checked by validate
	return d
}

// ParseDuration reads "20m", "120s" or plain seconds. Empty is zero.
func ParseDuration(raw string) (time.Duration, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		d, err = time.ParseDuration(v + "s")
	}
	if err != nil || d < 0 {
		return 0, fmt.Errorf("%q is not a duration like 20m, 120s or 120", raw)
	}
	return d, nil
}

// LoadProject reads repoRoot/.super-build.toml. A missing file gives an empty config.
func LoadProject(repoRoot string) (*Project, error) {
	path := filepath.Join(repoRoot, ProjectFile)
	var p Project
	found, undecoded, err := decode(path, &p)
	if err != nil {
		return nil, err
	}
	if !found {
		return &Project{Version: 1}, nil
	}
	for _, key := range undecoded {
		if key[0] == "trust" || key[0] == "cache" {
			return nil, model.Errorf(model.CodeConfig, "%s: [%s] is not allowed in a project config, because the project must not change security or disk limits of your Mac", path, key[0]).
				Steps(fmt.Sprintf("Move [%s] from %s to %s", key[0], path, UserFile(os.Getenv)))
		}
		if len(key) >= 2 && key[0] == "spm" && key[1] == "build_dir" {
			return nil, model.Errorf(model.CodeConfig, "%s: [spm] build_dir is not allowed in a project config, because the project must not change where this Mac stores caches", path).
				Steps(fmt.Sprintf("Move [spm] build_dir from %s to %s", path, UserFile(os.Getenv)))
		}
	}
	if err := unknownKeys(path, undecoded); err != nil {
		return nil, err
	}
	if err := p.validate(); err != nil {
		return nil, model.Errorf(model.CodeConfig, "%s: %v", path, err).Steps("Edit "+path, "super-build schema")
	}
	return &p, nil
}

var (
	settingName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\[[A-Za-z0-9_=*.,-]+\])*$`)
	envName     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	serviceName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

// WorktreeSetting is the build setting with the path of the worktree. Projects use it in
// Info.plist and in target settings. Remote packages do not know it.
const WorktreeSetting = "SUPER_BUILD_WORKTREE"

// ownedSettings make the shared cache work and protect it. super-build sets all of them, and a
// project config must not. A name that ends with _ covers all settings with this prefix.
var ownedSettings = []string{
	"COMPILATION_CACHE_", "SUPER_BUILD_",
	"SWIFT_ENABLE_COMPILE_CACHE", "CLANG_ENABLE_COMPILE_CACHE",
	"SWIFT_ENABLE_PREFIX_MAPPING", "CLANG_ENABLE_PREFIX_MAPPING",
	"SWIFT_ENABLE_PROJECT_PREFIX_MAPPING", "CLANG_ENABLE_PROJECT_PREFIX_MAPPING",
	"SWIFT_OTHER_PREFIX_MAPPINGS", "CLANG_OTHER_PREFIX_MAPPINGS",
	"COMPILER_INDEX_STORE_ENABLE", "INDEX_ENABLE_DATA_STORE",
}

// SettingBase returns the name of a build setting without its conditions like [sdk=macosx*].
func SettingBase(name string) string {
	base, _, _ := strings.Cut(name, "[")
	return base
}

// OwnsSetting reports whether only super-build may set a build setting.
func OwnsSetting(name string) bool {
	name = SettingBase(name)
	return slices.ContainsFunc(ownedSettings, func(own string) bool {
		return name == own || strings.HasSuffix(own, "_") && strings.HasPrefix(name, own)
	})
}

func (p *Project) validate() error {
	if p.Version != 1 {
		return fmt.Errorf("version must be 1, found %d", p.Version)
	}
	if p.Xcode.Version != "" && p.Xcode.VersionFile != "" {
		return errors.New("[xcode] can have version or version_file, not both")
	}
	if p.DefaultScheme != "" && len(p.Schemes) > 0 {
		if _, ok := p.Schemes[p.DefaultScheme]; !ok {
			return fmt.Errorf("default_scheme %q has no [schemes.%s] table", p.DefaultScheme, p.DefaultScheme)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Schemes)) {
		s := p.Schemes[name]
		if s.Project != "" && s.Workspace != "" {
			return fmt.Errorf("[schemes.%s] can have project or workspace, not both", name)
		}
		if s.Platform != "" && !slices.Contains(Platforms, s.Platform) {
			return fmt.Errorf("[schemes.%s] platform %q is not one of %s", name, s.Platform, strings.Join(Platforms, ", "))
		}
		// A name is the left side of NAME=VALUE in the xcodebuild arguments. A name like
		// "-skipMacroValidation" would be an option, so only real names are allowed.
		for _, table := range []struct {
			key    string
			values map[string]string
			valid  *regexp.Regexp
		}{
			{"build_settings", s.BuildSettings, settingName},
			{"build_env", s.BuildEnv, envName},
			{"launch_env", s.LaunchEnv, envName},
		} {
			for k := range table.values {
				if !table.valid.MatchString(k) {
					return fmt.Errorf("[schemes.%s.%s] %q is not a valid name", name, table.key, k)
				}
			}
		}
		for _, k := range slices.Sorted(maps.Keys(s.BuildSettings)) {
			if OwnsSetting(k) {
				return fmt.Errorf("[schemes.%s.build_settings] super-build sets %s itself", name, k)
			}
		}
	}
	for _, name := range p.Simulator.Keep {
		if !serviceName.MatchString(name) { // it becomes an argument of simslim
			return fmt.Errorf("[simulator] keep: %q is not a valid name", name)
		}
	}
	if _, err := ParseDuration(p.SPM.DefaultTimeout); err != nil {
		return fmt.Errorf("[spm] default_timeout: %w", err)
	}
	for pkg, v := range p.SPM.Timeouts {
		if _, err := ParseDuration(v); err != nil {
			return fmt.Errorf("[spm.timeouts] %s: %w", pkg, err)
		}
	}
	return nil
}

// Expand replaces {{worktree}} and {{derived_data}} in every value.
func Expand(values map[string]string, worktree, derivedData string) map[string]string {
	r := strings.NewReplacer("{{worktree}}", worktree, "{{derived_data}}", derivedData)
	out := make(map[string]string, len(values))
	for k, v := range values {
		out[k] = r.Replace(v)
	}
	return out
}

func decode(path string, into any) (found bool, undecoded []toml.Key, err error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, model.Errorf(model.CodeConfig, "read config: %v", err).Steps("ls -l " + path)
	}
	md, err := toml.Decode(string(data), into)
	if err != nil {
		return false, nil, model.Errorf(model.CodeConfig, "%s: %v", path, err).Steps("Edit "+path, "super-build schema")
	}
	return true, md.Undecoded(), nil
}

func unknownKeyNames(undecoded []toml.Key) []string {
	names := make([]string, len(undecoded))
	for i, k := range undecoded {
		names[i] = k.String()
	}
	return names
}

func unknownKeys(path string, undecoded []toml.Key) error {
	if len(undecoded) == 0 {
		return nil
	}
	return model.Errorf(model.CodeConfig, "%s: unknown key: %s", path, strings.Join(unknownKeyNames(undecoded), ", ")).
		Steps("Remove or rename the key in "+path, "super-build schema")
}
