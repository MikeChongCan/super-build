package xcode

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MikeChongCan/super-build/internal/cache"
	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/paths"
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

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// wantError checks the code and returns the error for more checks.
func wantError(t *testing.T, r *model.Result, code model.ErrorCode, exit int) {
	t.Helper()
	if r.OK || r.ErrorCode != code || r.ExitCode != exit || r.Message == "" || len(r.NextSteps)+len(r.RetryFlags)+len(r.Candidates) == 0 {
		t.Errorf("got ok=%v code=%s exit=%d message=%q steps=%q, want %s with exit %d", r.OK, r.ErrorCode, r.ExitCode, r.Message, r.NextSteps, code, exit)
	}
}

func makeProject(t *testing.T, path string, schemes ...string) {
	t.Helper()
	write(t, filepath.Join(path, "project.pbxproj"), "{ objects = {}; }")
	for _, s := range schemes {
		write(t, filepath.Join(path, "xcshareddata", "xcschemes", s+".xcscheme"), "<Scheme/>")
	}
}

func makeWorkspace(t *testing.T, path string, refs ...string) {
	t.Helper()
	xml := `<Workspace version="1.0">`
	for _, r := range refs {
		xml += `<FileRef location="` + r + `"></FileRef>`
	}
	write(t, filepath.Join(path, "contents.xcworkspacedata"), xml+`</Workspace>`)
}

// makeXcode writes a fake Xcode. Its xcodebuild records every call in $TRACE, answers the
// questions of super-build, and runs `build` for everything else.
func makeXcode(t *testing.T, app, version, build string) (developerDir string) {
	t.Helper()
	write(t, filepath.Join(app, "Contents", "version.plist"), fmt.Sprintf(`<?xml version="1.0"?><plist version="1.0"><dict>
<key>CFBundleShortVersionString</key><string>%s</string><key>ProductBuildVersion</key><string>%s</string></dict></plist>`, version, "T"+version))
	dir := filepath.Join(app, "Contents", "Developer")
	write(t, filepath.Join(dir, "usr", "bin", "xcodebuild"), `#!/bin/sh
echo "$*" >> "$TRACE"
dd=; prev=
for a in "$@"; do [ "$prev" = -derivedDataPath ] && dd=$a; prev=$a; done
case " $* " in
  *" -showBuildSettings "*) cat "$FAKE_SETTINGS"; exit 0 ;;
  *" -resolvePackageDependencies "*)
    if [ -f "$FAKE_STATE" ]; then
      mkdir -p "$dd/SourcePackages/checkouts/remote"
      cp "$FAKE_STATE" "$dd/SourcePackages/workspace-state.json"
      echo 'let package = Package(name: "remote")' > "$dd/SourcePackages/checkouts/remote/Package.swift"
    fi
    exit 0 ;;
esac
`+build+"\n")
	return dir
}

// fixture is a repository with App.xcodeproj, a fake Xcode and its own cache folder.
type fixture struct {
	t     *testing.T
	env   *Env
	trace string
	tmp   string
}

const macSettings = `[{"target":"App","buildSettings":{"PRODUCT_TYPE":"com.apple.product-type.application",
"SUPPORTED_PLATFORMS":"macosx","TARGET_BUILD_DIR":"%s","FULL_PRODUCT_NAME":"App.app"}}]`

func newFixture(t *testing.T, build string) *fixture {
	t.Helper()
	tmp := paths.AbsReal(t.TempDir())
	repo := filepath.Join(tmp, "repo")
	write(t, filepath.Join(repo, ".git"), "gitdir: elsewhere")
	makeProject(t, filepath.Join(repo, "App.xcodeproj"), "App")
	f := &fixture{t: t, tmp: tmp, trace: filepath.Join(tmp, "trace")}
	t.Setenv("TRACE", f.trace)
	t.Setenv("FAKE_STATE", filepath.Join(tmp, "state.json"))
	t.Setenv("FAKE_SETTINGS", filepath.Join(tmp, "settings.json"))
	t.Setenv("SUPER_BUILD_KILL_GRACE_MS", "200")
	write(t, filepath.Join(tmp, "settings.json"), fmt.Sprintf(macSettings, filepath.Join(tmp, "products")))
	settings := config.Settings{
		CacheRoot: filepath.Join(tmp, "cache"), Configuration: "Debug", TailLines: 40,
		DeveloperDir: makeXcode(t, filepath.Join(tmp, "Xcode.app"), "27.3", build),
	}
	env, err := Load(settings, repo)
	if err != nil {
		t.Fatal(err)
	}
	f.env = env
	return f
}

func (f *fixture) run(req RunRequest) *model.Result {
	f.t.Helper()
	if req.Platform == "" {
		req.Platform = config.PlatformMacOS
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return Execute(ctx, f.env, req, io.Discard)
}

// calls returns the recorded xcodebuild calls with this text.
func (f *fixture) calls(text string) (out []string) {
	data, _ := os.ReadFile(f.trace)
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.Contains(line, text) {
			out = append(out, line)
		}
	}
	return out
}

func (f *fixture) unit() string {
	t, err := ResolveTarget(f.env, TargetRequest{Platform: config.PlatformMacOS})
	if err != nil {
		f.t.Fatal(err)
	}
	return UnitName(f.env.RepoRoot, t)
}

func (f *fixture) lockDerivedData() {
	lock, err := f.env.Store.Lock(cache.DerivedData, f.unit(), 0)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(lock.Release)
}
