package xcode

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"io/fs"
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
	getenv        func(string) string // environment of xcodebuild
	// knownSetting reports whether Xcode itself uses a build setting with this name.
	knownSetting func(name string) bool
}

// redirected are the settings that super-build sets to share host tools.
var redirected = []string{
	"ALTERNATE_LINKER_PATH", "CONFIGURATION_BUILD_DIR", "SWIFT_INCLUDE_PATHS", "LIBRARY_SEARCH_PATHS", "FRAMEWORK_SEARCH_PATHS",
}

// packageOptions change where packages come from, so the resolve step would see other packages.
var packageOptions = []string{
	"-clonedSourcePackagesDirPath", "-packageCachePath", "-packageAuthorizationProvider", "-packageDependencySCMToRegistryTransformation",
	"-defaultPackageRegistryURL", "-skipPackageUpdates", "-disableAutomaticPackageResolution", "-disablePackageRepositoryCache",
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
	case in.getenv("XCODE_XCCONFIG_FILE") != "":
		return "XCODE_XCCONFIG_FILE is set"
	}
	for _, name := range redirected {
		if _, ok := in.scheme.BuildSettings[name]; ok {
			return "build_settings sets " + name
		}
		for _, a := range in.extraArgs {
			if strings.HasPrefix(a, name+"=") || strings.HasPrefix(a, name+"[") {
				return "an xcodebuild argument sets " + name
			}
		}
	}
	for _, a := range in.extraArgs {
		if a == "-xcconfig" || slices.Contains(packageOptions, a) {
			return "the xcodebuild argument " + a + " can change the packages or their settings"
		}
	}
	for _, name := range slices.Sorted(maps.Keys(in.scheme.BuildSettings)) {
		if strings.Contains(in.scheme.BuildSettings[name], "{{") && !in.private(name) {
			return "the build setting " + name + " has a path that is different in each worktree"
		}
	}
	return ""
}

// private reports whether only the project uses a build setting. Then its value cannot change how
// a remote package builds, and it may hold a worktree path.
func (in hostToolInputs) private(name string) bool {
	for other, v := range in.scheme.BuildSettings {
		if other != name && strings.Contains(v, name) {
			return false
		}
	}
	for _, a := range in.extraArgs {
		if strings.Contains(a, name) {
			return false
		}
	}
	return !in.knownSetting(name)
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
	add("xcode", in.sel.Build, in.getenv("TOOLCHAINS"))
	add("arch", HostArch(), in.arch)
	add("platform", in.platform, "configuration", in.configuration)
	for _, name := range slices.Sorted(maps.Keys(in.scheme.BuildSettings)) {
		add("setting", name, in.scheme.BuildSettings[name]) // with {{worktree}}, not the real path
	}
	for _, a := range in.extraArgs {
		add("arg", a)
	}
	for _, name := range g.EnvNames {
		if v := in.getenv(name); v != "" {
			add("env", name, v)
		}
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

var settingChar = regexp.MustCompile(`^[A-Za-z0-9_]$`)

// knownSettingIn searches the build system of Xcode for the name of a build setting. Names of up
// to 15 bytes are stored inside Swift code and cannot be found, so they count as known. When a
// setting that must be there is not found, the search does not work and every name counts as known.
func knownSettingIn(sel Selection) func(string) bool {
	return func(name string) bool {
		if len(name) <= 15 {
			return true
		}
		const control = "SWIFT_ACTIVE_COMPILATION_CONDITIONS"
		foundControl, foundName := false, false
		dir := filepath.Join(sel.DeveloperDir, "..", "SharedFrameworks", "SwiftBuild.framework")
		_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() || foundName {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return nil
			}
			foundControl = foundControl || containsWord(data, control)
			foundName = containsWord(data, name)
			return nil
		})
		return foundName || !foundControl
	}
}

// containsWord finds name as a whole word.
func containsWord(data []byte, name string) bool {
	for i := 0; ; {
		at := bytes.Index(data[i:], []byte(name))
		if at < 0 {
			return false
		}
		start, end := i+at, i+at+len(name)
		if (start == 0 || !settingChar.Match(data[start-1:start])) && (end == len(data) || !settingChar.Match(data[end:end+1])) {
			return true
		}
		i = end
	}
}
