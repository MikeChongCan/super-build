package xcode

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/paths"
)

// Every worktree gets the same names for its source and DerivedData folder in the compiler's eyes.
const (
	mappedWorktree    = "/^wt"
	mappedDerivedData = "/^dd"
)

// checkSpaces refuses paths with spaces: the prefix map settings are lists that split at spaces.
func checkSpaces(worktree, derivedData string) error {
	for _, p := range []string{worktree, derivedData} {
		if strings.Contains(p, " ") {
			return model.Errorf(model.CodePathHasSpace, "the path %q has a space, and path mapping cannot work with it", p)
		}
	}
	return nil
}

type settingsParams struct {
	worktree      string
	derivedData   string
	casPath       string
	casLimitGB    int
	casLimitBytes *int
	prefixMapping bool
	linker        string // linker wrapper; empty: host tools stay in DerivedData
	hostToolsDir  string
	cacheRemarks  bool
	project       map[string]string // build_settings of the project config, expanded
}

func yesNo(b bool) string {
	if b {
		return "YES"
	}
	return "NO"
}

// buildSettings returns the NAME=VALUE arguments for xcodebuild.
func buildSettings(p settingsParams) []string {
	out := []string{
		config.WorktreeSetting + "=" + p.worktree,
		"COMPILATION_CACHE_ENABLE_CACHING=YES",
		"SWIFT_ENABLE_COMPILE_CACHE=YES",
		"CLANG_ENABLE_COMPILE_CACHE=YES",
		"COMPILATION_CACHE_CAS_PATH=" + p.casPath,
		"COMPILATION_CACHE_KEEP_CAS_DIRECTORY=YES",
		"SWIFT_ENABLE_PREFIX_MAPPING=" + yesNo(p.prefixMapping),
		"CLANG_ENABLE_PREFIX_MAPPING=" + yesNo(p.prefixMapping),
		// Off in both cases: the project mapping uses the folder of the project file, and ours
		// covers the whole worktree.
		"SWIFT_ENABLE_PROJECT_PREFIX_MAPPING=NO",
		"CLANG_ENABLE_PROJECT_PREFIX_MAPPING=NO",
		// The index store holds absolute paths, so it would be rebuilt in every worktree.
		"COMPILER_INDEX_STORE_ENABLE=NO",
		"INDEX_ENABLE_DATA_STORE=NO",
	}
	limit := int64(p.casLimitGB) << 30
	if p.casLimitBytes != nil {
		limit = int64(*p.casLimitBytes)
	}
	if limit > 0 {
		out = append(out, "COMPILATION_CACHE_LIMIT_SIZE="+strconv.FormatInt(limit, 10))
	}
	if p.prefixMapping {
		maps := "$(inherited)"
		// xcodebuild passes some paths without /private, so both names need a mapping.
		for _, s := range paths.Spellings(p.worktree) {
			maps += " " + s + "=" + mappedWorktree
		}
		for _, s := range paths.Spellings(p.derivedData) {
			maps += " " + s + "=" + mappedDerivedData
		}
		out = append(out, "SWIFT_OTHER_PREFIX_MAPPINGS="+maps, "CLANG_OTHER_PREFIX_MAPPINGS="+maps)
	}
	if p.linker != "" {
		// Macros and package plugins have the product type tool.host-build. These settings give
		// only that type another linker and another folder. For all others they keep the default.
		const products = "$(BUILD_DIR)/$(CONFIGURATION)$(EFFECTIVE_PLATFORM_NAME)"
		const hostType = "com_apple_product_type_tool_host_build"
		search := "$(inherited) $(SUPER_BUILD_HOST_SEARCH_$(PRODUCT_TYPE:identifier))"
		out = append(out,
			"SUPER_BUILD_HOST_LD_"+hostType+"="+p.linker,
			"ALTERNATE_LINKER_PATH=$(SUPER_BUILD_HOST_LD_$(PRODUCT_TYPE:identifier))",
			"SUPER_BUILD_HOST_DIR_"+hostType+"="+p.hostToolsDir,
			"CONFIGURATION_BUILD_DIR=$(SUPER_BUILD_HOST_DIR_$(PRODUCT_TYPE:identifier):default="+products+")",
			"SUPER_BUILD_HOST_SEARCH_"+hostType+"="+products,
			"SWIFT_INCLUDE_PATHS="+search,
			"LIBRARY_SEARCH_PATHS="+search,
			"FRAMEWORK_SEARCH_PATHS="+search,
		)
	}
	if p.cacheRemarks {
		out = append(out, "COMPILATION_CACHE_ENABLE_DIAGNOSTIC_REMARKS=YES")
	}
	for _, name := range slices.Sorted(maps.Keys(p.project)) {
		out = append(out, name+"="+p.project[name])
	}
	return out
}

type command struct {
	sel           Selection
	target        Target
	configuration string
	destination   string
	derivedData   string
	settings      []string
	trustMacros   bool
	trustPlugins  bool
	onlyResolved  bool // never change Package.resolved
	onlyTesting   []string
	skipTesting   []string
	extra         []string
	action        string
}

// baseArgs names the container, the scheme and the folder. Every xcodebuild call needs them:
// without a scheme and -derivedDataPath, xcodebuild writes into ~/Library/Developer.
func baseArgs(t Target, derivedData string) []string {
	flag := "-project"
	if t.Workspace {
		flag = "-workspace"
	}
	return []string{flag, t.Rel, "-scheme", t.Scheme, "-derivedDataPath", derivedData}
}

func (c command) argv() []string {
	out := append([]string{c.sel.Xcodebuild()}, baseArgs(c.target, c.derivedData)...)
	out = append(out, "-configuration", c.configuration, "-destination", c.destination)
	if c.trustMacros {
		out = append(out, "-skipMacroValidation")
	}
	if c.trustPlugins {
		out = append(out, "-skipPackagePluginValidation")
	}
	if c.onlyResolved {
		out = append(out, "-onlyUsePackageVersionsFromResolvedFile")
	}
	out = append(out, c.settings...)
	for _, id := range c.onlyTesting {
		out = append(out, "-only-testing:"+id)
	}
	for _, id := range c.skipTesting {
		out = append(out, "-skip-testing:"+id)
	}
	out = append(out, c.extra...)
	switch c.action {
	case "run":
		return append(out, "build")
	case "app-path":
		return append(out, "-showBuildSettings", "-json")
	}
	return append(out, c.action)
}

// destinationFor returns the -destination argument.
func destinationFor(platform, arch, device string) string {
	switch platform {
	case config.PlatformIOSSimulator:
		if device != "" {
			return "platform=iOS Simulator,id=" + device
		}
		return "generic/platform=iOS Simulator"
	case config.PlatformIOSDevice:
		if device != "" {
			return "platform=iOS," + deviceKey(device) + "=" + device
		}
		return "generic/platform=iOS"
	}
	if arch == "" {
		arch = HostArch()
	}
	return "platform=macOS,arch=" + arch
}

// deviceKey tells a device id (hexadecimal digits and dashes) from a device name.
func deviceKey(device string) string {
	if len(device) >= 24 && strings.Trim(device, "0123456789ABCDEFabcdef-") == "" {
		return "id"
	}
	return "name"
}

// platformOf reads the platform from a -destination argument. It returns "" for other platforms.
func platformOf(destination string) string {
	for _, part := range strings.Split(destination, ",") {
		key, value, _ := strings.Cut(strings.TrimSpace(part), "=")
		if key != "platform" && key != "generic/platform" {
			continue
		}
		switch value {
		case "macOS":
			return config.PlatformMacOS
		case "iOS Simulator":
			return config.PlatformIOSSimulator
		case "iOS":
			return config.PlatformIOSDevice
		}
	}
	return ""
}

// deviceOf reads the device id from a -destination argument.
func deviceOf(destination string) string {
	for _, part := range strings.Split(destination, ",") {
		if id, ok := strings.CutPrefix(strings.TrimSpace(part), "id="); ok {
			return id
		}
	}
	return ""
}

// productsDir returns the folder with the built products.
func productsDir(derivedData, configuration, platform string) string {
	suffix := map[string]string{config.PlatformIOSSimulator: "-iphonesimulator", config.PlatformIOSDevice: "-iphoneos"}[platform]
	return derivedData + "/Build/Products/" + configuration + suffix
}

// lldbSourceMap returns the lldb command that shows sources of a build with mapped paths.
func lldbSourceMap(worktree, derivedData string) string {
	return fmt.Sprintf("settings set target.source-map %s %s %s %s", mappedWorktree, worktree, mappedDerivedData, derivedData)
}
