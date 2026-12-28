package xcode

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"howett.net/plist"

	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/model"
)

// MinXcodeMajor is the first Xcode with the complete set of compilation cache settings.
const MinXcodeMajor = 27

// Selection is the Xcode that a command uses.
type Selection struct {
	DeveloperDir string
	Version      string // 27.3
	Build        string // 27C47
	Pin          string // version from the project config, if any
}

// Xcodebuild returns the path of xcodebuild.
func (s Selection) Xcodebuild() string {
	return filepath.Join(s.DeveloperDir, "usr", "bin", "xcodebuild")
}

// Outdated reports whether the Xcode is too old for the full function.
func (s Selection) Outdated() bool {
	major, err := strconv.Atoi(strings.SplitN(s.Version, ".", 2)[0])
	return err == nil && major < MinXcodeMajor
}

// NeedXcode returns an error on a system that cannot have an Xcode. DEVELOPER_DIR wins, for tests.
func NeedXcode(env *Env) error {
	if config.HasXcode() || env.Settings.DeveloperDir != "" {
		return nil
	}
	return model.Errorf(model.CodePlatform, "xcodebuild runs only on macOS").
		Steps("For an iOS app in a Swift package: super-build xtool build", "For a Swift package: super-build spm build", "For an Xcode project: run the same command on a Mac")
}

// SelectXcode picks the Xcode: DEVELOPER_DIR or SUPER_BUILD_XCODE_DEVELOPER_DIR, then the version
// in the project config, then xcode-select.
func SelectXcode(env *Env) (Selection, error) {
	pin, err := pinnedVersion(env)
	if err != nil {
		return Selection{}, err
	}
	if dir := env.Settings.DeveloperDir; dir != "" {
		return readXcode(dir, pin, "unset DEVELOPER_DIR SUPER_BUILD_XCODE_DEVELOPER_DIR")
	}
	if pin != "" {
		return findPinned(env.Settings.XcodeSearchDir, pin)
	}
	out, err := exec.Command("xcode-select", "-p").Output()
	if err != nil {
		return Selection{}, model.Errorf(model.CodeXcodeNotFound, "xcode-select has no developer folder").Steps(selectSteps...)
	}
	return readXcode(strings.TrimSpace(string(out)), "", selectSteps...)
}

var selectSteps = []string{
	"sudo xcode-select -s /Applications/Xcode.app",
	"export DEVELOPER_DIR=/Applications/Xcode.app/Contents/Developer",
}

func pinnedVersion(env *Env) (string, error) {
	x := env.Project.Xcode
	if x.VersionFile == "" {
		return x.Version, nil
	}
	path := filepath.Join(env.RepoRoot, x.VersionFile)
	data, err := os.ReadFile(path)
	if err != nil {
		return "", model.Errorf(model.CodeConfig, "[xcode] version_file: %v", err)
	}
	pin := strings.TrimSpace(string(data))
	if pin == "" {
		return "", model.Errorf(model.CodeConfig, "[xcode] version_file: %s is empty", path)
	}
	return pin, nil
}

func readXcode(dir, pin string, steps ...string) (Selection, error) {
	sel := Selection{DeveloperDir: dir, Pin: pin}
	if info, err := os.Stat(sel.Xcodebuild()); err != nil || info.IsDir() {
		msg := "%s has no xcodebuild"
		if strings.Contains(dir, "CommandLineTools") {
			msg = "%s is the Command Line Tools, which have no xcodebuild"
		}
		return sel, model.Errorf(model.CodeXcodeNotFound, msg, dir).Steps(steps...)
	}
	sel.Version, sel.Build = readVersion(dir)
	return sel, nil
}

func readVersion(developerDir string) (version, build string) {
	data, err := os.ReadFile(filepath.Join(developerDir, "..", "version.plist"))
	if err != nil {
		return "", ""
	}
	var v struct {
		Version string `plist:"CFBundleShortVersionString"`
		Build   string `plist:"ProductBuildVersion"`
	}
	if _, err := plist.Unmarshal(data, &v); err != nil {
		return "", ""
	}
	return strings.TrimSpace(v.Version), strings.TrimSpace(v.Build)
}

// matchesPin reports whether version is the pin or a more exact form of it: 27.3 matches 27.
func matchesPin(version, pin string) bool {
	return version == pin || strings.HasPrefix(version, pin+".")
}

func findPinned(searchDir, pin string) (Selection, error) {
	apps, _ := filepath.Glob(filepath.Join(escapeGlob(searchDir), "Xcode*.app"))
	var found []string
	for _, app := range apps { // sorted by name
		dir := filepath.Join(app, "Contents", "Developer")
		version, _ := readVersion(dir)
		if matchesPin(version, pin) {
			return readXcode(dir, pin, "Install Xcode "+pin+" again")
		}
		found = append(found, filepath.Base(app)+" ("+version+")")
	}
	have := "none"
	if len(found) > 0 {
		have = strings.Join(found, ", ")
	}
	return Selection{}, model.Errorf(model.CodeXcodeNotFound, "the project needs Xcode %s, but %s has: %s", pin, searchDir, have).
		Steps("Install Xcode "+pin+" in "+searchDir, "export SUPER_BUILD_XCODE_DEVELOPER_DIR=/path/to/Xcode.app/Contents/Developer")
}
