package config

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/paths"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func project(t *testing.T, text string) (*Project, error) {
	t.Helper()
	dir := t.TempDir()
	write(t, filepath.Join(dir, ProjectFile), text)
	return LoadProject(dir)
}

func wantCode(t *testing.T, err error, code model.ErrorCode, text string) {
	t.Helper()
	var e *model.Error
	if !errors.As(err, &e) || e.Code != code || !strings.Contains(e.Message, text) {
		t.Errorf("error = %v, want %s with %q", err, code, text)
	}
}

func TestLoadProject(t *testing.T) {
	p, err := project(t, `
version = 1
default_scheme = "App"
[schemes.App]
project = "App.xcodeproj"
platform = "macos"
prefix_mapping = false
[schemes.App.build_settings]
ROOT = "{{worktree}}/x:{{derived_data}}"
[spm]
packages_dir = "Packages"
default_timeout = "10m"
[spm.timeouts]
Slow = "90"
`)
	if err != nil {
		t.Fatal(err)
	}
	s := p.Schemes["App"]
	if s.UsesPrefixMapping() || !s.SharesHostTools() {
		t.Errorf("defaults: mapping %v, shared %v", s.UsesPrefixMapping(), s.SharesHostTools())
	}
	if got := Expand(s.BuildSettings, "/wt", "/dd")["ROOT"]; got != "/wt/x:/dd" {
		t.Errorf("Expand = %q", got)
	}
	if p.SPM.Timeout("Slow") != 90*time.Second || p.SPM.Timeout("Other") != 10*time.Minute {
		t.Errorf("timeouts: %v %v", p.SPM.Timeout("Slow"), p.SPM.Timeout("Other"))
	}
	if p, err := LoadProject(t.TempDir()); err != nil || p.Version != 1 {
		t.Errorf("missing file: %+v, %v", p, err)
	}
}

func TestProjectRejects(t *testing.T) {
	for name, tc := range map[string]struct{ text, message string }{
		"trust":            {"version = 1\n[trust]\nskip_macro_validation = true", "[trust] is not allowed"},
		"cache":            {"version = 1\n[cache]\nmin_free_gb = 0", "[cache] is not allowed"},
		"spm build_dir":    {"version = 1\n[spm]\nbuild_dir = 'cache'", "[spm] build_dir is not allowed"},
		"unknown key":      {"version = 1\nschema = 'x'", "unknown key: schema"},
		"unknown sub key":  {"version = 1\n[schemes.A]\ntrust = true", "unknown key: schemes.A.trust"},
		"no version":       {"default_scheme = 'A'", "version must be 1"},
		"new version":      {"version = 2", "version must be 1"},
		"syntax":           {"version = ", ProjectFile},
		"two containers":   {"version = 1\n[schemes.A]\nproject = 'A.xcodeproj'\nworkspace = 'A.xcworkspace'", "not both"},
		"platform":         {"version = 1\n[schemes.A]\nplatform = 'tvos'", "platform \"tvos\""},
		"default scheme":   {"version = 1\ndefault_scheme = 'B'\n[schemes.A]\nplatform = 'macos'", "default_scheme"},
		"option as name":   {"version = 1\n[schemes.A.build_settings]\n-skipMacroValidation = '1'", "not a valid name"},
		"simulator option": {"version = 1\n[simulator]\nkeep = ['--except']", "is not a valid name"},
		"cache setting":    {"version = 1\n[schemes.A.build_settings]\nCOMPILATION_CACHE_CAS_PATH = '/x'", "super-build sets COMPILATION_CACHE_CAS_PATH"},
		"mapping setting":  {"version = 1\n[schemes.A.build_settings]\n\"SWIFT_OTHER_PREFIX_MAPPINGS[sdk=macosx*]\" = '/x'", "super-build sets SWIFT_OTHER_PREFIX_MAPPINGS"},
		"own setting":      {"version = 1\n[schemes.A.build_settings]\nSUPER_BUILD_WORKTREE = '/x'", "super-build sets SUPER_BUILD_WORKTREE"},
		"env name":         {"version = 1\n[schemes.A.build_env]\n'A B' = '1'", "not a valid name"},
		"build slots":      {"version = 1\n[builds]\nmax_parallel = 9", "builds"},
		"timeout":          {"version = 1\n[spm]\ndefault_timeout = 'soon'", "default_timeout"},
		"two xcode values": {"version = 1\n[xcode]\nversion = '27'\nversion_file = 'x'", "not both"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := project(t, tc.text)
			wantCode(t, err, model.CodeConfig, tc.message)
		})
	}
}

func TestNewProjectFileCanBeRead(t *testing.T) {
	data, err := NewProjectFile("My App", Scheme{Workspace: "a b/App.xcworkspace", Platform: PlatformIOSSimulator})
	if err != nil {
		t.Fatal(err)
	}
	p, err := project(t, string(data))
	if err != nil {
		t.Fatalf("%v\n%s", err, data)
	}
	if s := p.Schemes["My App"]; p.DefaultScheme != "My App" || s.Workspace != "a b/App.xcworkspace" || s.Platform != PlatformIOSSimulator {
		t.Errorf("%+v", p)
	}
}

// environment returns a getenv for a new home folder with the user config `text`.
func environment(t *testing.T, text string, vars map[string]string) func(string) string {
	t.Helper()
	home := t.TempDir()
	if text != "" {
		write(t, filepath.Join(home, ".config", "super-build", "config.toml"), text)
	}
	return func(name string) string {
		if name == "HOME" {
			return home
		}
		return vars[name]
	}
}

func TestSettingsPrecedence(t *testing.T) {
	user := "[cache]\nmin_free_gb = 7\nmax_idle_days = 0\n[trust]\nskip_macro_validation = true\n"

	s, err := LoadSettings(environment(t, "", nil))
	if err != nil {
		t.Fatal(err)
	}
	if want := (Limits{60, 100, 10, 200, 40, 14}); s.Limits != want || s.SkipMacroValidation || s.SkipPluginValidation || !s.AutoClean {
		t.Errorf("defaults: %+v", s)
	}
	if want, _ := defaultFolders(runtime.GOOS, func(string) string { return "" }); !strings.HasSuffix(s.CacheRoot, want) {
		t.Errorf("cache root: %s", s.CacheRoot)
	}

	if s, err = LoadSettings(environment(t, user, nil)); err != nil {
		t.Fatal(err)
	}
	if s.Limits.MinFreeGB != 7 || s.Limits.MaxIdleDays != 0 || s.Limits.CASMaxGB != 100 || !s.SkipMacroValidation {
		t.Errorf("user file: %+v", s)
	}

	if s, err = LoadSettings(environment(t, user, map[string]string{
		"SUPER_BUILD_MIN_FREE_GB": "9", "SUPER_BUILD_SKIP_MACRO_VALIDATION": "false", "CI": "true",
		"SUPER_BUILD_XCODE_DEVELOPER_DIR": "/one", "DEVELOPER_DIR": "/two", "SUPER_BUILD_LOCK_WAIT_SEC": "0",
	})); err != nil {
		t.Fatal(err)
	}
	if s.Limits.MinFreeGB != 9 || s.SkipMacroValidation || s.AutoClean || s.DeveloperDir != "/two" || s.LockWait != 0 {
		t.Errorf("environment: %+v", s)
	}
}

func TestSettingsReject(t *testing.T) {
	for _, text := range []string{
		"[builds]\nmax_parallel = -1",
		"[builds]\nextra_builds = -1",
		"[builds]\nmax_per_project = -1",
		"[cache]\nmin_free_gb = -1",
		"[cache]\nmin_free_gb = 'ten'",
		"[cache\nmin_free_gb = 1",
	} {
		_, err := LoadSettings(environment(t, text, nil))
		wantCode(t, err, model.CodeConfig, "config.toml")
	}
	for name, value := range map[string]string{"SUPER_BUILD_CAS_MAX_GB": "-1", "SUPER_BUILD_AUTOCLEAN": "maybe", "SUPER_BUILD_EXTRA_BUILDS": "-1", "SUPER_BUILD_MAX_PER_PROJECT": "bad"} {
		_, err := LoadSettings(environment(t, "", map[string]string{name: value}))
		wantCode(t, err, model.CodeUsage, name)
	}
}

func TestAdditionalBuildLimits(t *testing.T) {
	for _, tc := range []struct {
		name, user        string
		vars              map[string]string
		extra, perProject int
	}{
		{name: "defaults"},
		{name: "user", user: "[builds]\nextra_builds = 2\nmax_per_project = 3", extra: 2, perProject: 3},
		{name: "environment overrides user", user: "[builds]\nextra_builds = 2\nmax_per_project = 3", vars: map[string]string{"SUPER_BUILD_EXTRA_BUILDS": "0", "SUPER_BUILD_MAX_PER_PROJECT": "4"}, perProject: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := LoadSettings(environment(t, tc.user, tc.vars))
			if err != nil || s.ExtraBuilds != tc.extra || s.MaxPerProject != tc.perProject {
				t.Fatalf("settings: %+v, error: %v", s, err)
			}
		})
	}
}

func TestSettingsUnknownKeysWarn(t *testing.T) {
	for name, tc := range map[string]struct {
		text     string
		wantKeys []string
	}{
		"unknown table": {
			text:     "[cache]\nmin_free_gb = 7\n[future]\nmode = 'fast'\n",
			wantKeys: []string{"future", "future.mode"},
		},
		"unknown sub key": {
			text:     "[cache]\nmin_free_gb = 7\nmin_free = 1\n",
			wantKeys: []string{"cache.min_free"},
		},
		"both next to valid key": {
			text:     "[cache]\nmin_free_gb = 7\nmin_free = 1\n[schemes.App]\nplatform = 'macos'\n",
			wantKeys: []string{"cache.min_free", "schemes", "schemes.App.platform"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			getenv := environment(t, tc.text, nil)
			s, err := LoadSettings(getenv)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if s.Limits.MinFreeGB != 7 {
				t.Errorf("MinFreeGB = %d, want 7", s.Limits.MinFreeGB)
			}
			if len(s.Warnings) != 1 {
				t.Fatalf("Warnings = %q, want 1 warning", s.Warnings)
			}
			w := s.Warnings[0]
			for _, want := range append([]string{UserFile(getenv), "typing mistake", "newer super-build"}, tc.wantKeys...) {
				if !strings.Contains(w, want) {
					t.Errorf("warning %q does not contain %q", w, want)
				}
			}
		})
	}
	s, err := LoadSettings(environment(t, "[cache]\nmin_free_gb = 7\n", nil))
	if err != nil || len(s.Warnings) != 0 {
		t.Errorf("valid config warnings = %q, err = %v", s.Warnings, err)
	}
}

func TestSPMBuildDir(t *testing.T) {
	for _, tc := range []struct {
		name string
		user string
		vars map[string]string
		want string
	}{
		{"default", "", nil, SPMBuildDirPackage},
		{"user package", "[spm]\nbuild_dir = \"package\"", nil, SPMBuildDirPackage},
		{"user cache", "[spm]\nbuild_dir = \"cache\"", nil, SPMBuildDirCache},
		{"env cache overrides file package", "[spm]\nbuild_dir = \"package\"", map[string]string{"SUPER_BUILD_SPM_BUILD_DIR": "cache"}, SPMBuildDirCache},
		{"env package overrides file cache", "[spm]\nbuild_dir = \"cache\"", map[string]string{"SUPER_BUILD_SPM_BUILD_DIR": "package"}, SPMBuildDirPackage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := LoadSettings(environment(t, tc.user, tc.vars))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if s.SPMBuildDir != tc.want {
				t.Errorf("SPMBuildDir = %q, want %q", s.SPMBuildDir, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		name string
		user string
	}{
		{"user other", "[spm]\nbuild_dir = \"other\""},
		{"user empty", "[spm]\nbuild_dir = \"\""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadSettings(environment(t, tc.user, nil))
			wantCode(t, err, model.CodeConfig, "config.toml")
		})
	}
	t.Run("env other", func(t *testing.T) {
		_, err := LoadSettings(environment(t, "", map[string]string{"SUPER_BUILD_SPM_BUILD_DIR": "other"}))
		wantCode(t, err, model.CodeUsage, "SUPER_BUILD_SPM_BUILD_DIR")
	})
}

func TestUserFileUsesXDG(t *testing.T) {
	got := UserFile(func(name string) string {
		return map[string]string{"HOME": "/h", "XDG_CONFIG_HOME": "/x"}[name]
	})
	if got != "/x/super-build/config.toml" {
		t.Error(got)
	}
}

func TestAbsoluteEnv(t *testing.T) {
	dir := paths.AbsReal(t.TempDir())
	t.Chdir(dir)
	got := AbsoluteEnv([]string{"SUPER_BUILD_CACHE_ROOT=cache", "SUPER_BUILD_XCODE_CACHE_ROOT=", "XDG_CONFIG_HOME=/x", "SUPER_BUILD_CONFIGURATION=Debug", "OTHER=a"})
	want := []string{"SUPER_BUILD_CACHE_ROOT=" + filepath.Join(dir, "cache"), "SUPER_BUILD_XCODE_CACHE_ROOT=", "XDG_CONFIG_HOME=/x", "SUPER_BUILD_CONFIGURATION=Debug", "OTHER=a"}
	if !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}

func TestMaxParallel(t *testing.T) {
	for _, tc := range []struct{ cores, gb, want int }{{4, 8, 1}, {8, 16, 1}, {10, 64, 1}, {18, 128, 2}, {20, 24, 1}, {32, 512, 4}, {16, 0, 2}} {
		if got := defaultMaxBuilds(tc.cores, uint64(tc.gb)<<30); got != tc.want {
			t.Errorf("%d cores, %d GB: %d, want %d", tc.cores, tc.gb, got, tc.want)
		}
	}
	user := "[builds]\nmax_parallel = 5"
	for _, tc := range []struct {
		vars map[string]string
		want int
	}{{nil, 5}, {map[string]string{"SUPER_BUILD_MAX_PARALLEL": "0"}, 0}} {
		s, err := LoadSettings(environment(t, user, tc.vars))
		if err != nil || s.MaxBuilds != tc.want {
			t.Errorf("%v: %d, %v", tc.vars, s.MaxBuilds, err)
		}
	}
	if s, err := LoadSettings(environment(t, "", nil)); err != nil || s.MaxBuilds < 1 {
		t.Errorf("default: %d, %v", s.MaxBuilds, err)
	}
}

func TestMaxTurn(t *testing.T) {
	for _, tc := range []struct {
		name string
		user string
		vars map[string]string
		want time.Duration
	}{
		{name: "default"},
		{name: "user file", user: "[builds]\nmax_turn = '30m'", want: 30 * time.Minute},
		{name: "environment overrides file", user: "[builds]\nmax_turn = '30m'", vars: map[string]string{"SUPER_BUILD_MAX_TURN": "45m"}, want: 45 * time.Minute},
		{name: "zero disables limit", user: "[builds]\nmax_turn = '0'"},
		{name: "integer seconds", user: "[builds]\nmax_turn = 1800", want: 30 * time.Minute},
		{name: "integer zero disables limit", user: "[builds]\nmax_turn = 0"},
		{name: "integer environment override", user: "[builds]\nmax_turn = 1800", vars: map[string]string{"SUPER_BUILD_MAX_TURN": "45m"}, want: 45 * time.Minute},
		{name: "environment disables limit", user: "[builds]\nmax_turn = '30m'", vars: map[string]string{"SUPER_BUILD_MAX_TURN": "0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := LoadSettings(environment(t, tc.user, tc.vars))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if s.MaxTurn != tc.want {
				t.Errorf("MaxTurn = %s, want %s", s.MaxTurn, tc.want)
			}
		})
	}

	for _, value := range []string{"-1m", "soon"} {
		t.Run("bad file "+value, func(t *testing.T) {
			_, err := LoadSettings(environment(t, "[builds]\nmax_turn = '"+value+"'", nil))
			wantCode(t, err, model.CodeConfig, "[builds] max_turn")
		})
		t.Run("bad environment "+value, func(t *testing.T) {
			_, err := LoadSettings(environment(t, "", map[string]string{"SUPER_BUILD_MAX_TURN": value}))
			wantCode(t, err, model.CodeUsage, "SUPER_BUILD_MAX_TURN")
		})
	}
	for _, value := range []string{"-1", "1.5", "true", "[1]", "9223372037"} {
		t.Run("invalid file value "+value, func(t *testing.T) {
			_, err := LoadSettings(environment(t, "[builds]\nmax_turn = "+value, nil))
			want := "a duration string or a whole number of seconds"
			if value == "-1" || value == "9223372037" {
				want = "between 0 and 9223372036 seconds"
			}
			wantCode(t, err, model.CodeConfig, "[builds] max_turn must be "+want)
		})
	}
}

func TestMaxTurnReload(t *testing.T) {
	getenv := environment(t, "[builds]\nmax_parallel = 3\nmax_turn = '20m'", nil)
	first, err := LoadSettings(getenv)
	if err != nil {
		t.Fatal(err)
	}
	write(t, UserFile(getenv), "[builds]\nmax_parallel = 4\nmax_turn = '25m'")
	second, err := LoadSettings(getenv)
	if err != nil {
		t.Fatal(err)
	}
	if first.MaxTurn != 20*time.Minute || second.MaxTurn != 25*time.Minute || second.MaxBuilds != 4 {
		t.Errorf("before reload: %+v; after reload: %+v", first, second)
	}
}

// The line is the same for every cache folder.
func TestSlotsDir(t *testing.T) {
	getenv := environment(t, "", map[string]string{"SUPER_BUILD_XCODE_CACHE_ROOT": "/x", "SUPER_BUILD_CACHE_ROOT": "/y"})
	s, err := LoadSettings(getenv)
	if _, want := defaultFolders(runtime.GOOS, getenv); err != nil || s.SlotsDir != want {
		t.Errorf("%s, %v", s.SlotsDir, err)
	}
}

func TestIsCI(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		want        bool
	}{{"CI", "true", true}, {"CI", "1", true}, {"CI", "false", false}, {"CI", "0", false}, {"GITLAB_CI", "true", true}, {"GITHUB_ACTIONS", "true", true}, {"OTHER", "true", false}} {
		if s, err := LoadSettings(environment(t, "", map[string]string{tc.name: tc.value})); err != nil || s.CI != tc.want {
			t.Errorf("%s=%s: %v, %v", tc.name, tc.value, s.CI, err)
		}
	}
}

func TestBuildOptOuts(t *testing.T) {
	for _, value := range []string{"", "false", "true", "invalid"} {
		vars := map[string]string{"SUPER_BUILD_NO_EXTRA": value, "SUPER_BUILD_NO_PROJECT_LIMIT": value}
		s, err := LoadSettings(environment(t, "", vars))
		if value == "invalid" {
			wantCode(t, err, model.CodeUsage, "SUPER_BUILD_NO_")
			continue
		}
		want := value == "true"
		if err != nil || s.NoExtra != want || s.NoProjectLimit != want {
			t.Errorf("opt-outs %q got %t %t, %v", value, s.NoExtra, s.NoProjectLimit, err)
		}
	}
}

func TestSlimSimulators(t *testing.T) {
	const off = "[simulator]\nslim = false\n"
	for _, tc := range []struct {
		file, env string
		want      bool
	}{{"", "", true}, {off, "", false}, {off, "true", true}, {"", "false", false}} {
		s, err := LoadSettings(environment(t, tc.file, map[string]string{"SUPER_BUILD_SLIM_SIMULATORS": tc.env}))
		if err != nil || s.SlimSimulators != tc.want {
			t.Errorf("file %q, variable %q: %v, %v", tc.file, tc.env, s.SlimSimulators, err)
		}
	}
}

func TestDefaultFolders(t *testing.T) {
	for _, tc := range []struct {
		goos, xdgCache, xdgState, cache, slots string
	}{
		{"darwin", "/x", "/y", "/h/Library/Caches/super-build", "/h/Library/Application Support/super-build/slots"},
		{"linux", "", "", "/h/.cache/super-build", "/h/.local/state/super-build/slots"},
		{"linux", "/x", "/y", "/x/super-build", "/y/super-build/slots"},
		{"linux", "x", "y", "/h/.cache/super-build", "/h/.local/state/super-build/slots"},
	} {
		vars := map[string]string{"HOME": "/h", "XDG_CACHE_HOME": tc.xdgCache, "XDG_STATE_HOME": tc.xdgState}
		if c, s := defaultFolders(tc.goos, func(name string) string { return vars[name] }); c != tc.cache || s != tc.slots {
			t.Errorf("%+v: %s, %s", tc, c, s)
		}
	}
}
