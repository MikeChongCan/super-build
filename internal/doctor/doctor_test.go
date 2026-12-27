package doctor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/xcode"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestBuildLimitsReported(t *testing.T) {
	repo, home := t.TempDir(), t.TempDir()
	write(t, filepath.Join(repo, ".git"), "x")
	vars := map[string]string{"HOME": home, "DEVELOPER_DIR": fakeXcode(t, "27.3"), "SUPER_BUILD_MAX_PARALLEL": "0", "SUPER_BUILD_EXTRA_BUILDS": "2", "SUPER_BUILD_MAX_PER_PROJECT": "3"}
	r := Run(repo, func(name string) string { return vars[name] })
	b, err := json.Marshal(r.Doctor)
	if err != nil || !strings.Contains(string(b), `"extra_builds":2`) || !strings.Contains(string(b), `"max_per_project":3`) {
		t.Fatalf("doctor JSON: %s, %v", b, err)
	}
	for _, c := range r.Doctor.Checks {
		if c.Name == "build_slots" && strings.Contains(c.Message, "extra builds: 2, max per project: 3 (ignored without a parallel limit)") {
			return
		}
	}
	t.Fatalf("build_slots check: %+v", r.Doctor.Checks)
}

func fakeXcode(t *testing.T, version string) string {
	app := filepath.Join(t.TempDir(), "Xcode.app", "Contents")
	write(t, filepath.Join(app, "version.plist"), `<plist version="1.0"><dict><key>CFBundleShortVersionString</key><string>`+version+`</string></dict></plist>`)
	write(t, filepath.Join(app, "Developer", "usr", "bin", "xcodebuild"), "")
	return filepath.Join(app, "Developer")
}

func check(r *model.Result, name string) string {
	for _, c := range r.Doctor.Checks {
		if c.Name == name {
			return c.Status
		}
	}
	return ""
}

func TestRun(t *testing.T) {
	repo, home := t.TempDir(), t.TempDir()
	write(t, filepath.Join(repo, ".git"), "x")
	vars := map[string]string{"HOME": home, "DEVELOPER_DIR": fakeXcode(t, "27.3"), "SUPER_BUILD_MIN_FREE_GB": "0"}
	getenv := func(name string) string { return vars[name] }

	r := Run(repo, getenv)
	if !r.OK || check(r, "xcode") != "ok" || check(r, "project_config") != "ok" || check(r, "disk") != "ok" {
		t.Fatalf("%+v %+v", r, r.Doctor)
	}
	if entries, _ := os.ReadDir(home); len(entries) != 0 {
		t.Errorf("doctor wrote into the home folder: %v", entries)
	}

	// One call reports all problems.
	write(t, filepath.Join(repo, config.ProjectFile), "version = 9")
	vars["DEVELOPER_DIR"] = fakeXcode(t, "26.4")
	vars["SUPER_BUILD_MIN_FREE_GB"] = "999999999"
	r = Run(repo, getenv)
	if r.OK || r.ErrorCode != model.CodeDoctorFailed || len(r.NextSteps) == 0 ||
		check(r, "project_config") != "error" || check(r, "xcode_version") != "error" || check(r, "disk") != "warn" {
		t.Errorf("%+v %+v", r, r.Doctor)
	}

	// Outside a repository only the machine is checked.
	vars["DEVELOPER_DIR"] = fakeXcode(t, "27.0")
	if r := Run(t.TempDir(), getenv); !r.OK || check(r, "repository") != "warn" {
		t.Errorf("%+v %+v", r, r.Doctor)
	}
}

func TestRunUserConfigWarning(t *testing.T) {
	repo, home := t.TempDir(), t.TempDir()
	write(t, filepath.Join(repo, ".git"), "x")
	write(t, filepath.Join(home, ".config", "super-build", "config.toml"), "[cache]\nmin_free_gb = 0\n[future]\nflag = true\n")
	vars := map[string]string{"HOME": home, "DEVELOPER_DIR": fakeXcode(t, "27.3")}
	getenv := func(name string) string { return vars[name] }

	r := Run(repo, getenv)
	if !r.OK || r.ExitCode != 0 {
		t.Fatalf("doctor must succeed with unknown user config key: %+v %+v", r, r.Doctor)
	}
	var got *model.DoctorCheck
	for i := range r.Doctor.Checks {
		if r.Doctor.Checks[i].Name == "user_config" {
			got = &r.Doctor.Checks[i]
			break
		}
	}
	if got == nil || got.Status != "warn" || !strings.Contains(got.Message, "future.flag") || !strings.Contains(got.Message, "config.toml") {
		t.Fatalf("user_config check = %+v", got)
	}
}

func TestListTargets(t *testing.T) {
	repo := t.TempDir()
	write(t, filepath.Join(repo, ".git"), "x")
	write(t, filepath.Join(repo, "App.xcodeproj", "project.pbxproj"), "{}")
	for _, s := range []string{"App", "Demo"} {
		write(t, filepath.Join(repo, "App.xcodeproj", "xcshareddata", "xcschemes", s+".xcscheme"), "")
	}
	write(t, filepath.Join(repo, "Packages", "Core", "Package.swift"), "")
	write(t, filepath.Join(repo, config.ProjectFile), `version = 1
default_scheme = "App"
[schemes.App]
platform = "macos"
[schemes.Gone]
project = "Gone.xcodeproj"
[spm]
packages_dir = "Packages"
`)
	// Without an Xcode the lists of simulators and devices stay empty.
	env, err := xcode.Load(config.Settings{CacheRoot: t.TempDir(), DeveloperDir: "/missing"}, repo)
	if err != nil {
		t.Fatal(err)
	}
	rep := ListTargets(context.Background(), env)
	if rep.DefaultScheme != "App" || len(rep.Schemes) != 3 || len(rep.Packages) != 1 || len(rep.Simulators) != 0 {
		t.Fatalf("%+v", rep)
	}
	for _, s := range rep.Schemes {
		if s.Exists != (s.Name != "Gone") || s.Configured != (s.Name != "Demo") {
			t.Errorf("%+v", s)
		}
	}
}
