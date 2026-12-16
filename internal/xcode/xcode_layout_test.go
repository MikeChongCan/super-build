package xcode

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MikeChongCan/super-build/internal/config"
)

func TestXcodeCacheLayout(t *testing.T) {
	for _, tc := range []struct{ platform, suffix string }{{config.PlatformMacOS, ""}, {config.PlatformIOSSimulator, "-ios"}, {config.PlatformIOSDevice, "-ios"}} {
		t.Run(tc.platform, func(t *testing.T) {
			f := newFixture(t, "exit 0")
			f.env.Settings.XcodeCacheRoot = filepath.Join(f.tmp, "xcode-cache")
			env, err := Load(f.env.Settings, f.env.RepoRoot)
			if err != nil {
				t.Fatal(err)
			}
			f.env = env
			r := f.run(RunRequest{Action: "build", TargetRequest: TargetRequest{Platform: tc.platform}, DryRun: true})
			want := filepath.Join(f.env.Settings.XcodeCacheRoot, "wt-repo"+tc.suffix)
			if !r.OK || r.Paths.DerivedData != want || r.Paths.CASPath != filepath.Join(f.env.Settings.XcodeCacheRoot, "CompilationCache.noindex") {
				t.Fatalf("got %+v, paths %+v", r, r.Paths)
			}
		})
	}
}

func TestXcodeLayoutSeparatesProjects(t *testing.T) {
	f := newFixture(t, "exit 0")
	f.env.Settings.XcodeCacheRoot = filepath.Join(f.tmp, "xcode-cache")
	env, err := Load(f.env.Settings, f.env.RepoRoot)
	if err != nil {
		t.Fatal(err)
	}
	f.env = env
	makeProject(t, filepath.Join(env.RepoRoot, "Other.xcodeproj"), "App")
	build := func(project string) string {
		r := f.run(RunRequest{Action: "build", TargetRequest: TargetRequest{Scheme: "App", Project: project}})
		if !r.OK {
			t.Fatal(r)
		}
		return r.Paths.DerivedData
	}
	a, b := build("App.xcodeproj"), build("Other.xcodeproj")
	if a == b || build("App.xcodeproj") != a || build("Other.xcodeproj") != b {
		t.Fatal(a, b)
	}
}

func TestPlatformProbeCountsAsDerivedData(t *testing.T) {
	f := newFixture(t, "exit 0")
	f.env.Settings.XcodeCacheRoot = filepath.Join(f.tmp, "xcode-cache")
	env, err := Load(f.env.Settings, f.env.RepoRoot)
	if err != nil {
		t.Fatal(err)
	}
	sel, err := SelectXcode(env)
	if err != nil {
		t.Fatal(err)
	}
	target, err := ResolveTarget(env, TargetRequest{Scheme: "App"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = DetectPlatform(t.Context(), env, sel, target); err != nil {
		t.Fatal(err)
	}
	dd := env.Store.Status(time.Now()).DerivedData
	if len(dd) != 1 || !strings.HasPrefix(dd[0].Name, "probe-") || !dd[0].Owned {
		t.Fatal(dd)
	}
}
