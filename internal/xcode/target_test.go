package xcode

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/paths"
)

func testEnv(t *testing.T) *Env {
	t.Helper()
	repo := paths.AbsReal(t.TempDir())
	write(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/main")
	return &Env{RepoRoot: repo, Project: &config.Project{Version: 1}}
}

func rels(list []Container) (out []string) {
	for _, c := range list {
		out = append(out, c.Rel)
	}
	return out
}

func TestDiscover(t *testing.T) {
	env := testEnv(t)
	at := func(p string) string { return filepath.Join(env.RepoRoot, p) }
	makeProject(t, at("Tool.xcodeproj"), "Tool")
	makeProject(t, at("ios/App.xcodeproj"), "App") // same folder as a workspace
	makeWorkspace(t, at("ios/App.xcworkspace"), "group:App.xcodeproj", "group:../libs/Lib.xcodeproj")
	makeProject(t, at("libs/Lib.xcodeproj"), "Lib")                     // in the workspace
	makeWorkspace(t, at("Tool.xcodeproj/project.xcworkspace"), "self:") // part of a project
	for _, skipped := range []string{"Pods/Pods.xcodeproj", "Carthage/C.xcodeproj", "node_modules/n/N.xcodeproj", ".build/checkouts/B.xcodeproj", "sub/S.xcodeproj"} {
		makeProject(t, at(skipped), "Skipped")
	}
	write(t, at("sub/.git"), "gitdir: elsewhere") // another repository
	if err := os.MkdirAll(at("Empty.xcodeproj"), 0o755); err != nil {
		t.Fatal(err)
	}
	found := Discover(env.RepoRoot)
	if got, want := rels(found), []string{"Tool.xcodeproj", "ios/App.xcworkspace"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Discover = %v, want %v", got, want)
	}
	if got, want := found[1].Schemes(), []string{"App", "Lib"}; !reflect.DeepEqual(got, want) {
		t.Errorf("workspace schemes = %v, want %v", got, want)
	}
}

func TestSchemesWithoutSchemeFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "A.xcodeproj")
	write(t, filepath.Join(path, "project.pbxproj"), `{ objects = {
1 = { isa = PBXNativeTarget; name = App; productType = "com.apple.product-type.application"; };
2 = { isa = PBXNativeTarget; name = AppTests; productType = "com.apple.product-type.bundle.unit-test"; };
3 = { isa = PBXNativeTarget; name = AppUITests; productType = "com.apple.product-type.bundle.ui-testing"; };
4 = { isa = PBXGroup; name = Group; };
}; }`)
	got := newContainer("/", path).Schemes()
	if len(got) == 0 || got[0] != "App" {
		t.Errorf("Schemes = %v", got)
	}
	for _, s := range got {
		if strings.HasSuffix(s, "Tests") {
			t.Errorf("a test bundle has no own scheme: %v", got)
		}
	}
}

func TestResolveTarget(t *testing.T) {
	env := testEnv(t)
	makeProject(t, filepath.Join(env.RepoRoot, "a/A.xcodeproj"), "App", "Demo")
	makeProject(t, filepath.Join(env.RepoRoot, "b/B.xcodeproj"), "App")

	for name, tc := range map[string]struct {
		req        TargetRequest
		project    config.Project
		scheme     string
		rel        string
		platform   string
		code       model.ErrorCode
		candidates int
	}{
		"one match":          {req: TargetRequest{Scheme: "Demo"}, scheme: "Demo", rel: "a/A.xcodeproj"},
		"several schemes":    {code: model.CodeAmbiguous, candidates: 3},
		"several projects":   {req: TargetRequest{Scheme: "App"}, code: model.CodeAmbiguous, candidates: 2},
		"project flag":       {req: TargetRequest{Scheme: "App", Project: "b/B.xcodeproj"}, scheme: "App", rel: "b/B.xcodeproj"},
		"project only":       {req: TargetRequest{Project: "b/B.xcodeproj"}, scheme: "App", rel: "b/B.xcodeproj"},
		"unknown scheme":     {req: TargetRequest{Scheme: "No"}, code: model.CodeSchemeNotFound, candidates: 3},
		"missing project":    {req: TargetRequest{Project: "c/C.xcodeproj"}, code: model.CodeProjectNotFound},
		"wrong kind":         {req: TargetRequest{Workspace: "a/A.xcodeproj"}, code: model.CodeUsage},
		"two containers":     {req: TargetRequest{Workspace: "a", Project: "b"}, code: model.CodeUsage},
		"unknown platform":   {req: TargetRequest{Platform: "tvos"}, code: model.CodeUsage},
		"config":             {project: config.Project{DefaultScheme: "App", Schemes: map[string]config.Scheme{"App": {Project: "a/A.xcodeproj", Platform: "macos"}}}, scheme: "App", rel: "a/A.xcodeproj", platform: "macos"},
		"flag before config": {req: TargetRequest{Scheme: "Demo", Platform: "ios-device"}, project: config.Project{DefaultScheme: "App", Schemes: map[string]config.Scheme{"Demo": {Platform: "macos"}}}, scheme: "Demo", rel: "a/A.xcodeproj", platform: "ios-device"},
	} {
		t.Run(name, func(t *testing.T) {
			env.Project = &tc.project
			got, err := ResolveTarget(env, tc.req)
			if tc.code != "" {
				var e *model.Error
				if !errors.As(err, &e) || e.Code != tc.code || len(e.Candidates) != tc.candidates {
					t.Fatalf("error = %+v, want %s with %d candidates", err, tc.code, tc.candidates)
				}
				return
			}
			if err != nil || got.Scheme != tc.scheme || got.Rel != tc.rel || got.Platform != tc.platform {
				t.Errorf("got %+v, %v", got, err)
			}
		})
	}
}

func TestMissingHint(t *testing.T) {
	env := testEnv(t)
	env.Project.Schemes = map[string]config.Scheme{"App": {Project: "App.xcodeproj", MissingHint: "make project"}}
	_, err := ResolveTarget(env, TargetRequest{Scheme: "App"})
	var e *model.Error
	if !errors.As(err, &e) || e.Code != model.CodeProjectNotFound || !reflect.DeepEqual(e.NextSteps, []string{"make project"}) {
		t.Errorf("%+v", err)
	}
}

func TestUnitName(t *testing.T) {
	target := func(rel, platform string) Target { return Target{Container: Container{Rel: rel}, Platform: platform} }
	base := UnitName("/one/my app", target("A.xcodeproj", "macos"))
	if !strings.HasPrefix(base, "wt-my-app-") || base != UnitName("/one/my app", target("A.xcodeproj", "macos")) {
		t.Errorf("name = %s", base)
	}
	seen := map[string]bool{base: true}
	for _, other := range []string{
		UnitName("/two/my app", target("A.xcodeproj", "macos")), // same folder name
		UnitName("/one/my app", target("B.xcodeproj", "macos")),
		UnitName("/one/my app", target("A.xcodeproj", "ios-simulator")),
	} {
		if seen[other] {
			t.Errorf("%s is used twice", other)
		}
		seen[other] = true
	}
	if long := UnitName("/x/"+strings.Repeat("a", 200), target("A", "")); len(long) > 60 {
		t.Errorf("the name has %d characters", len(long))
	}
}

func TestResolveRepoRoot(t *testing.T) {
	env := testEnv(t)
	sub := filepath.Join(env.RepoRoot, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := ResolveRepoRoot(sub); err != nil || got != env.RepoRoot {
		t.Errorf("got %s, %v", got, err)
	}
	for _, dir := range []string{"/", filepath.Join(env.RepoRoot, "missing")} {
		var e *model.Error
		if _, err := ResolveRepoRoot(dir); !errors.As(err, &e) || e.Code != model.CodeProjectNotFound {
			t.Errorf("%s: %v", dir, err)
		}
	}
}

func TestSelectXcode(t *testing.T) {
	env := testEnv(t)
	apps := t.TempDir()
	old := makeXcode(t, filepath.Join(apps, "Xcode-26.app"), "26.4", "")
	current := makeXcode(t, filepath.Join(apps, "Xcode.app"), "27.3", "")
	env.Settings.XcodeSearchDir = apps

	for pin, want := range map[string]string{"27": current, "27.3": current, "26.4": old} {
		env.Project.Xcode = config.Xcode{Version: pin}
		if sel, err := SelectXcode(env); err != nil || sel.DeveloperDir != want {
			t.Errorf("pin %s: %+v, %v", pin, sel, err)
		}
	}
	env.Project.Xcode.Version = "2"
	if _, err := SelectXcode(env); err == nil || !strings.Contains(err.Error(), "27.3") {
		t.Errorf("an unknown version must list the installed ones: %v", err)
	}
	write(t, filepath.Join(env.RepoRoot, ".xcode-version"), "26.4\n")
	env.Project.Xcode = config.Xcode{VersionFile: ".xcode-version"}
	if sel, err := SelectXcode(env); err != nil || sel.DeveloperDir != old || !sel.Outdated() {
		t.Errorf("version_file: %+v, %v", sel, err)
	}
	env.Settings.DeveloperDir = current
	if sel, err := SelectXcode(env); err != nil || sel.DeveloperDir != current || sel.Build != "T27.3" || sel.Outdated() {
		t.Errorf("DEVELOPER_DIR: %+v, %v", sel, err)
	}
	env.Settings.DeveloperDir = "/Library/Developer/CommandLineTools-missing"
	var e *model.Error
	if _, err := SelectXcode(env); !errors.As(err, &e) || e.Code != model.CodeXcodeNotFound {
		t.Errorf("no xcodebuild: %v", err)
	}
}

func TestPlatforms(t *testing.T) {
	all, err := parseShowBuildSettings([]byte("note [x] text\n[ {\"target\":\"Lib\",\"buildSettings\":{\"SUPPORTED_PLATFORMS\":\"macosx\"}},\n" +
		`{"target":"App","buildSettings":{"PRODUCT_TYPE":"com.apple.product-type.application","SUPPORTED_PLATFORMS":"iphoneos iphonesimulator"}} ]`))
	if err != nil {
		t.Fatal(err)
	}
	platforms := platformsOf(all)
	if got, err := choosePlatform(Target{}, platforms); err != nil || got != config.PlatformIOSSimulator {
		t.Errorf("%v: %s, %v", platforms, got, err)
	}
	var e *model.Error
	if _, err := choosePlatform(Target{Scheme: "App"}, config.Platforms); !errors.As(err, &e) || e.Code != model.CodeAmbiguous || len(e.Candidates) != 3 {
		t.Errorf("macOS and iOS: %v", err)
	}
	if _, err := choosePlatform(Target{}, nil); !errors.As(err, &e) || e.Code != model.CodePlatform {
		t.Errorf("no platform: %v", err)
	}
}

func TestSimulators(t *testing.T) {
	sims, err := ParseSimctlDevices([]byte(`{"devices":{
"com.apple.CoreSimulator.SimRuntime.iOS-9-3":[{"udid":"OLD","name":"iPhone 6","state":"Shutdown","isAvailable":true}],
"com.apple.CoreSimulator.SimRuntime.iOS-26-0":[
 {"udid":"PAD","name":"iPad","state":"Booted","isAvailable":true},
 {"udid":"NEW","name":"iPhone 17","state":"Shutdown","isAvailable":true},
 {"udid":"BAD","name":"iPhone 15","state":"Shutdown","isAvailable":false}]}}`))
	if err != nil || len(sims) != 3 {
		t.Fatalf("%+v, %v", sims, err)
	}
	for device, want := range map[string]string{"": "NEW", "iPad": "PAD", "OLD": "OLD"} {
		if s, err := SelectSimulator(sims, device); err != nil || s.UDID != want {
			t.Errorf("SelectSimulator(%q) = %+v, %v", device, s, err)
		}
	}
	sims[len(sims)-1].State = "Booted"
	if s, _ := SelectSimulator(sims, ""); s.UDID != "OLD" {
		t.Errorf("a booted iPhone comes first, got %+v", s)
	}
	var e *model.Error
	if _, err := SelectSimulator(sims, "none"); !errors.As(err, &e) || e.Code != model.CodeSimulatorNotFound {
		t.Errorf("%v", err)
	}
}
