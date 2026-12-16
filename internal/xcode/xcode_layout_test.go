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

func TestXcodeLayoutUnicodeAndLogInsideCAS(t *testing.T) {
	f := newFixture(t, "exit 0")
	root := filepath.Join(f.tmp, "cache-root")
	f.env.Settings.XcodeCacheRoot = root
	var first string
	for i, name := range []string{"Caf\u00e9", "Cafe\u0301"} {
		repo := filepath.Join(f.tmp, []string{"one", "two"}[i], name)
		write(t, filepath.Join(repo, ".git"), "gitdir: elsewhere")
		makeProject(t, filepath.Join(repo, "App.xcodeproj"), "App")
		env, err := Load(f.env.Settings, repo)
		if err != nil {
			t.Fatal(err)
		}
		f.env = env
		r := f.run(RunRequest{Action: "build", LogPath: filepath.Join(root, "CompilationCache.noindex", "build.log")})
		if !r.OK || !env.Store.Status(time.Now()).CAS.Owned || unsafeName.MatchString(filepath.Base(r.Paths.DerivedData)) || first == r.Paths.DerivedData {
			t.Fatal(r)
		}
		first = r.Paths.DerivedData
	}
}

func TestXcodeLayoutBuildManagesNewHostTools(t *testing.T) {
	f := newFixture(t, "exit 0")
	root := filepath.Join(f.tmp, "xcode-cache")
	f.env.Settings.XcodeCacheRoot = root
	f.env.Settings.XcodeHostTools = true
	env, err := Load(f.env.Settings, f.env.RepoRoot)
	if err != nil {
		t.Fatal(err)
	}
	f.env = env
	f.useRemotePackage()
	r := f.run(RunRequest{Action: "build"})
	if !r.OK || r.HostTools == nil || filepath.Dir(r.HostTools.Dir) != filepath.Join(root, "sk-host-tools.noindex") {
		t.Fatalf("build: %s, host tools: %+v", r.Message, r.HostTools)
	}
	entries := env.Store.Status(time.Now()).HostTools
	if len(entries) != 1 || !entries[0].Owned || entries[0].Path != r.HostTools.Dir {
		t.Fatalf("host tool status: %+v", entries)
	}
}
