package xcode

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/model"
)

// Swift macros and package plugins are small programs that run on the Mac during a build. The
// compiler puts the path and the content of each one into the cache key of every module that uses
// it. So the second worktree gets full cache hits only when it uses the same binary at the same
// path. A wrong binary makes wrong code, so super-build shares them only when it can prove that
// both worktrees build them from the same source in the same way.

//go:embed assets/host-tool-ld.sh
var linkerScript []byte

// installLinker writes the linker wrapper into dir. The name has the hash of the content, so an
// old and a new super-build never change each other's file.
func installLinker(dir string) (string, error) {
	path := linkerPath(dir)
	if data, err := os.ReadFile(path); err == nil && bytes.Equal(data, linkerScript) {
		return path, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".host-tool-ld-")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(linkerScript)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), 0o755)
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	return path, err
}

func linkerPath(dir string) string {
	sum := sha256.Sum256(linkerScript)
	return filepath.Join(dir, "host-tool-ld-"+hex.EncodeToString(sum[:4])+".sh")
}

// hostToolInputs is everything outside the package graph that can change a host tool.
type hostToolInputs struct {
	scheme        config.Scheme
	sel           Selection
	platform      string
	arch          string
	configuration string
	extraArgs     []string
	destination   string                      // only an explicit --destination
	getenv        func(string) (string, bool) // environment of xcodebuild; false: not set
}

// redirected are the settings that super-build sets to share host tools.
var redirected = []string{
	"ALTERNATE_LINKER_PATH", "CONFIGURATION_BUILD_DIR", "SWIFT_INCLUDE_PATHS", "LIBRARY_SEARCH_PATHS", "FRAMEWORK_SEARCH_PATHS",
}

// safeSettings are the build settings that name no file and whose value alone, which is part of the
// key, says what they do to a host tool. Every other setting isolates host tools, because it can
// bring in a file that is different in each worktree.
var safeSettings = []string{
	// language and conditions
	"SWIFT_VERSION", "SWIFT_ACTIVE_COMPILATION_CONDITIONS", "GCC_PREPROCESSOR_DEFINITIONS",
	"SWIFT_STRICT_CONCURRENCY", "SWIFT_DEFAULT_ACTOR_ISOLATION", "SWIFT_APPROACHABLE_CONCURRENCY",
	"GCC_C_LANGUAGE_STANDARD", "CLANG_CXX_LANGUAGE_STANDARD",
	// optimization, architectures and deployment targets
	"SWIFT_OPTIMIZATION_LEVEL", "GCC_OPTIMIZATION_LEVEL", "SWIFT_COMPILATION_MODE", "LLVM_LTO",
	"ARCHS", "EXCLUDED_ARCHS", "VALID_ARCHS", "ONLY_ACTIVE_ARCH",
	"MACOSX_DEPLOYMENT_TARGET", "IPHONEOS_DEPLOYMENT_TARGET", "TVOS_DEPLOYMENT_TARGET", "WATCHOS_DEPLOYMENT_TARGET", "XROS_DEPLOYMENT_TARGET",
	"TARGETED_DEVICE_FAMILY",
	// warnings, checks and debugging
	"SWIFT_TREAT_WARNINGS_AS_ERRORS", "GCC_TREAT_WARNINGS_AS_ERRORS", "SWIFT_SUPPRESS_WARNINGS", "GCC_WARN_INHIBIT_ALL_WARNINGS",
	"ENABLE_ADDRESS_SANITIZER", "ENABLE_THREAD_SANITIZER", "ENABLE_UNDEFINED_BEHAVIOR_SANITIZER",
	"ENABLE_CODE_COVERAGE", "CLANG_ENABLE_CODE_COVERAGE", "ENABLE_TESTABILITY", "ENABLE_NS_ASSERTIONS",
	"DEBUG_INFORMATION_FORMAT", "ENABLE_DEBUG_DYLIB",
	// products
	"BUILD_LIBRARY_FOR_DISTRIBUTION", "DEAD_CODE_STRIPPING", "COPY_PHASE_STRIP", "ENABLE_USER_SCRIPT_SANDBOXING",
	"MARKETING_VERSION", "CURRENT_PROJECT_VERSION", "PRODUCT_BUNDLE_IDENTIFIER",
	// code signing, but not the entitlements file
	"CODE_SIGN_IDENTITY", "CODE_SIGN_STYLE", "CODE_SIGNING_ALLOWED", "CODE_SIGNING_REQUIRED", "AD_HOC_CODE_SIGNING_ALLOWED",
	"CODE_SIGN_INJECT_BASE_ENTITLEMENTS", "DEVELOPMENT_TEAM", "PROVISIONING_PROFILE", "PROVISIONING_PROFILE_SPECIFIER", "ENABLE_HARDENED_RUNTIME",
}

func isSafeSetting(name string) bool {
	name = config.SettingBase(name)
	// Each upcoming feature of Swift has its own switch.
	return slices.Contains(safeSettings, name) || strings.HasPrefix(name, "SWIFT_UPCOMING_FEATURE_")
}

// harmlessFlags are the xcodebuild flags that cannot change what is compiled, and how many values
// each one takes. Every other flag isolates host tools.
var harmlessFlags = map[string]int{
	"-quiet": 0, "-verbose": 0, "-parallelizeTargets": 0, "-hideShellScriptEnvironment": 0, "-showBuildTimingSummary": 0,
	"-skipMacroValidation": 0, "-skipPackagePluginValidation": 0,
	"-allowProvisioningUpdates": 0, "-allowProvisioningDeviceRegistration": 0,
	"-jobs": 1, "-resultBundlePath": 1, "-resultStreamPath": 1, "-destination-timeout": 1,
	// test runs
	"-retry-tests-on-failure": 0, "-run-tests-until-failure": 0, "-test-iterations": 1, "-test-repetition-relaunch-enabled": 1,
	"-parallel-testing-enabled": 1, "-parallel-testing-worker-count": 1, "-maximum-parallel-testing-workers": 1,
	"-maximum-concurrent-test-device-destinations": 1, "-maximum-concurrent-test-simulator-destinations": 1,
	"-test-timeouts-enabled": 1, "-default-test-execution-time-allowance": 1, "-maximum-test-execution-time-allowance": 1,
	"-collect-test-diagnostics": 1, "-only-test-configuration": 1, "-skip-test-configuration": 1,
}

type setting struct{ name, value string }

var settingArg = regexp.MustCompile(`(?s)^([A-Za-z_][A-Za-z0-9_]*(?:\[[^\]]*\])*)=(.*)$`)

// settings returns every build setting of the request: first build_settings, then the NAME=value
// arguments. unknown is the first argument that is neither a setting nor a harmless flag.
func (in hostToolInputs) settings() (all []setting, unknown string) {
	for _, name := range slices.Sorted(maps.Keys(in.scheme.BuildSettings)) {
		all = append(all, setting{name, in.scheme.BuildSettings[name]})
	}
	for i := 0; i < len(in.extraArgs); i++ {
		a := in.extraArgs[i]
		if m := settingArg.FindStringSubmatch(a); m != nil {
			all = append(all, setting{m[1], m[2]})
			continue
		}
		if strings.HasPrefix(a, "-only-testing:") || strings.HasPrefix(a, "-skip-testing:") {
			continue
		}
		values, ok := harmlessFlags[a]
		if !ok || i+values >= len(in.extraArgs) || values == 1 && strings.HasPrefix(in.extraArgs[i+1], "-") {
			return all, a
		}
		i += values
	}
	return all, ""
}

// blockedBy returns the reason why the request alone, without the package graph, stops sharing.
func (in hostToolInputs) blockedBy() string {
	switch {
	case !in.scheme.SharesHostTools():
		return "shared_host_tools is false in " + config.ProjectFile
	case !in.scheme.UsesPrefixMapping():
		return "prefix_mapping is false in " + config.ProjectFile
	case in.sel.Build == "":
		return "the Xcode build number is unknown"
	case isSet(in.getenv, "XCODE_XCCONFIG_FILE"):
		return "XCODE_XCCONFIG_FILE is set"
	}
	all, unknown := in.settings()
	for _, s := range all {
		switch {
		case slices.Contains(redirected, config.SettingBase(s.name)) || config.OwnsSetting(s.name):
			return "the request sets " + s.name + ", which super-build needs for shared host tools"
		case strings.Contains(s.value, "{{worktree}}"):
			return "the build setting " + s.name + " has the path of the worktree; use $(" + config.WorktreeSetting + ") in Info.plist or in the target settings instead"
		case !isSafeSetting(s.name):
			return "the build setting " + s.name + " is not known to be safe for shared host tools; put it in the Xcode target instead"
		case strings.ContainsAny(s.value, `$@/\`) || strings.Contains(s.value, "{{"):
			return "the build setting " + s.name + " is not a plain value: it has a path or a reference"
		}
	}
	if unknown != "" {
		return "the xcodebuild argument " + unknown + " can change the packages or how they are compiled"
	}
	return ""
}

func isSet(getenv func(string) (string, bool), name string) bool {
	_, ok := getenv(name)
	return ok
}

// envParts are the hash parts of an environment variable. A manifest can ask whether a variable is
// set at all, so an empty value is not the same as no value.
func envParts(getenv func(string) (string, bool), name string) []string {
	if v, ok := getenv(name); ok {
		return []string{"env", name, v}
	}
	return []string{"no env", name}
}

// key names the folder of shared host tools. Two builds get the same key only when every input is
// the same.
func (in hostToolInputs) key(g packageGraph) string {
	h := sha256.New()
	add := func(parts ...string) {
		for _, p := range parts {
			fmt.Fprintf(h, "%d:%s", len(p), p)
		}
	}
	add("packages", g.Identity)
	add("linker", string(linkerScript))
	add("xcode", in.sel.Build)
	add(envParts(in.getenv, "TOOLCHAINS")...)
	add("arch", HostArch(), in.arch)
	add("platform", in.platform, "configuration", in.configuration)
	for _, part := range strings.Split(in.destination, ",") {
		part = strings.TrimSpace(part)
		if name, _, _ := strings.Cut(part, "="); name != "id" && name != "name" && name != "OS" {
			add("destination", part)
		}
	}
	all, _ := in.settings()
	for _, s := range all {
		add("setting", s.name, s.value)
	}
	for _, name := range g.EnvNames {
		add(envParts(in.getenv, name)...)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// decide returns the sharing state. The key is empty unless the state is shared.
func (in hostToolInputs) decide(g packageGraph) (model.HostToolsInfo, string) {
	if g.Empty {
		return model.HostToolsInfo{State: model.HostToolsUnused, Reason: "the target uses no Swift packages"}, ""
	}
	if g.Unproven != "" {
		return isolated(g.Unproven), ""
	}
	return model.HostToolsInfo{State: model.HostToolsShared, Reason: "all macros and plugins come from pinned remote packages"}, in.key(g)
}

func isolated(reason string) model.HostToolsInfo {
	return model.HostToolsInfo{State: model.HostToolsIsolated, Reason: reason}
}
