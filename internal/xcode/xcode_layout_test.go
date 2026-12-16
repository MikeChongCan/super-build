package xcode

import (
	"path/filepath"
	"testing"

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
