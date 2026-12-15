package xcode

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/model"
)

type dep struct {
	id, kind, location, state, revision, basedOn string
}

func stateJSON(version int, deps ...dep) string {
	var list []string
	for _, d := range deps {
		based := d.basedOn
		if based == "" {
			based = "null"
		}
		list = append(list, `{"basedOn":`+based+`,"packageRef":{"identity":"`+d.id+`","kind":"`+d.kind+`","location":"`+d.location+`"},
"state":{"name":"`+d.state+`","checkoutState":{"revision":"`+d.revision+`","version":"1.0.0"}},"subpath":"`+d.id+`"}`)
	}
	return `{"version":` + string(rune('0'+version)) + `,"object":{"dependencies":[` + strings.Join(list, ",") + `],"prebuilts":[]}}`
}

func pinsJSON(id, revision string) string {
	return `{"version":3,"pins":[{"identity":"` + id + `","state":{"revision":"` + revision + `"}}]}`
}

var remote = dep{id: "remote", kind: "remoteSourceControl", location: "https://example.com/remote", state: "sourceControlCheckout", revision: "abc"}

// graphFixture is a project with one remote package and one local package in its DerivedData.
type graphFixture struct {
	t        *testing.T
	target   Target
	dd       string
	local    dep
	manifest string // output of dump-package
	dumpErr  error
}

func newGraphFixture(t *testing.T) *graphFixture {
	dir := t.TempDir()
	f := &graphFixture{
		t: t, dd: filepath.Join(dir, "dd"),
		target:   Target{Container: Container{Path: filepath.Join(dir, "App.xcodeproj"), Rel: "App.xcodeproj"}, Scheme: "App"},
		local:    dep{id: "core", kind: "fileSystem", location: filepath.Join(dir, "Core"), state: "fileSystem"},
		manifest: `{"targets":[{"name":"Core","type":"regular"},{"name":"CoreTests","type":"test"}],"dependencies":[]}`,
	}
	makeProject(t, f.target.Path, "App")
	write(t, filepath.Join(f.local.location, "Package.swift"), "// local")
	write(t, filepath.Join(f.dd, "SourcePackages", "checkouts", "remote", "Package.swift"), `Context.environment["REMOTE_FLAG"]`)
	write(t, resolvedPath(f.target.Container), pinsJSON("remote", "abc"))
	f.state(remote, f.local)
	return f
}

func (f *graphFixture) state(deps ...dep) { write(f.t, statePath(f.dd), stateJSON(7, deps...)) }

func (f *graphFixture) read() packageGraph {
	return readGraph(context.Background(), f.target, f.dd, func(context.Context, string) ([]byte, error) {
		return []byte(f.manifest), f.dumpErr
	})
}

func TestGraphIsProven(t *testing.T) {
	f := newGraphFixture(t)
	g := f.read()
	if g.Unproven != "" || g.Empty || g.Identity == "" {
		t.Fatalf("%+v", g)
	}
	if len(g.EnvNames) != 1 || g.EnvNames[0] != "REMOTE_FLAG" {
		t.Errorf("EnvNames = %v", g.EnvNames)
	}
	if other := newGraphFixture(t).read(); other.Identity != g.Identity {
		t.Error("another worktree with the same packages must get the same identity")
	}
	moved := remote
	moved.revision = "def"
	f.state(moved, f.local)
	write(t, resolvedPath(f.target.Container), pinsJSON("remote", "def"))
	if other := f.read(); other.Unproven != "" || other.Identity == g.Identity {
		t.Errorf("another revision must change the identity: %+v", other)
	}
}

func TestGraphIsUnproven(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(f *graphFixture)
		reason string
	}{
		"local macro":      {func(f *graphFixture) { f.manifest = `{"targets":[{"name":"M","type":"macro"}]}` }, "has the macro target M"},
		"local plugin":     {func(f *graphFixture) { f.manifest = `{"targets":[{"name":"P","type":"plugin"}]}` }, "has the plugin target P"},
		"local tool":       {func(f *graphFixture) { f.manifest = `{"targets":[{"name":"T","type":"executable"}]}` }, "executable target"},
		"new target type":  {func(f *graphFixture) { f.manifest = `{"targets":[{"name":"T","type":"future"}]}` }, "future target"},
		"bad manifest":     {func(f *graphFixture) { f.manifest = `{}` }, "cannot be read"},
		"dump fails":       {func(f *graphFixture) { f.dumpErr = errors.New("boom") }, "boom"},
		"edited package":   {func(f *graphFixture) { d := remote; d.basedOn = `{"x":1}`; f.state(d) }, "edited"},
		"unpinned package": {func(f *graphFixture) { d := remote; d.revision = ""; f.state(d) }, "unsupported source"},
		"registry package": {func(f *graphFixture) { d := remote; d.kind = "registry"; f.state(d) }, "unsupported source"},
		"local override":   {func(f *graphFixture) { d := f.local; d.id = "remote_flag"; f.state(remote, d) }, "can replace"},
		"no manifest": {func(f *graphFixture) {
			_ = os.RemoveAll(filepath.Join(f.dd, "SourcePackages", "checkouts"))
		}, "manifest"},
		"no Package.resolved": {func(f *graphFixture) { _ = os.Remove(resolvedPath(f.target.Container)) }, "no Package.resolved"},
		"other pin":           {func(f *graphFixture) { write(f.t, resolvedPath(f.target.Container), pinsJSON("remote", "zzz")) }, "does not match"},
		"new state version":   {func(f *graphFixture) { write(f.t, statePath(f.dd), stateJSON(8, remote)) }, "unknown version 8"},
		"broken state":        {func(f *graphFixture) { write(f.t, statePath(f.dd), "{") }, "cannot be read"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newGraphFixture(t)
			tc.change(f)
			g := f.read()
			if !strings.Contains(g.Unproven, tc.reason) || g.Identity != "" {
				t.Errorf("got %+v, want a reason with %q", g, tc.reason)
			}
			info, key := hostToolInputs{}.decide(g)
			if info.State != model.HostToolsIsolated || key != "" || info.Reason != g.Unproven {
				t.Errorf("decision: %+v, key %q", info, key)
			}
		})
	}
}

func TestGraphWithoutPackages(t *testing.T) {
	f := newGraphFixture(t)
	f.state()
	if g := f.read(); !g.Empty {
		t.Errorf("no dependencies: %+v", g)
	}
	_ = os.Remove(statePath(f.dd))
	g := f.read()
	if info, key := (hostToolInputs{}).decide(g); !g.Empty || info.State != model.HostToolsUnused || key != "" {
		t.Errorf("no state file: %+v %+v", g, info)
	}
}

func TestFingerprint(t *testing.T) {
	f := newGraphFixture(t)
	write(t, filepath.Join(f.local.location, "Package.swift"), `Context.environment["LOCAL_FLAG"]`)
	vars := map[string]string{}
	print := func() string {
		return fingerprint(f.target, Selection{Build: "1"}, f.dd, func(name string) string { return vars[name] })
	}
	last := print()
	if last == "" || last != print() {
		t.Fatal("the fingerprint is not stable")
	}
	for name, change := range map[string]func(){
		"environment": func() { vars["LOCAL_FLAG"] = "1" },
		"manifest":    func() { write(t, filepath.Join(f.local.location, "Package@swift-6.swift"), "// new") },
		"project":     func() { write(t, filepath.Join(f.target.Path, "project.pbxproj"), "{ objects = { }; }") },
		"resolved":    func() { write(t, resolvedPath(f.target.Container), pinsJSON("remote", "new")) },
	} {
		change()
		if next := print(); next == last {
			t.Errorf("a change of the %s did not change the fingerprint", name)
		} else {
			last = next
		}
	}
	write(t, filepath.Join(f.target.Path, "project.pbxproj"), `{ lastKnownFileType = "wrapper.pb-project"; }`)
	if print() != "" {
		t.Error("a nested project must force a new resolve step")
	}
}

func inputs() hostToolInputs {
	return hostToolInputs{
		sel: Selection{Build: "27C47"}, platform: "macos", configuration: "Debug",
		getenv: func(string) string { return "" },
	}
}

func TestBlockedBy(t *testing.T) {
	off := false
	settings := func(m map[string]string) func(*hostToolInputs) {
		return func(in *hostToolInputs) { in.scheme.BuildSettings = m }
	}
	extra := func(a ...string) func(*hostToolInputs) { return func(in *hostToolInputs) { in.extraArgs = a } }
	for name, tc := range map[string]struct {
		change func(*hostToolInputs)
		reason string // empty: not blocked
	}{
		"default":           {func(*hostToolInputs) {}, ""},
		"shared_host_tools": {func(in *hostToolInputs) { in.scheme.SharedHostTools = &off }, "shared_host_tools"},
		"prefix_mapping":    {func(in *hostToolInputs) { in.scheme.PrefixMapping = &off }, "prefix_mapping"},
		"unknown Xcode":     {func(in *hostToolInputs) { in.sel.Build = "" }, "Xcode build number"},
		"xcconfig variable": {func(in *hostToolInputs) {
			in.getenv = func(n string) string { return map[string]string{"XCODE_XCCONFIG_FILE": "x"}[n] }
		}, "XCODE_XCCONFIG_FILE"},
		"xcconfig argument":     {extra("-xcconfig", "x"), "-xcconfig"},
		"package path":          {extra("-clonedSourcePackagesDirPath", "x"), "-clonedSourcePackagesDirPath"},
		"resolved file only":    {extra("-onlyUsePackageVersionsFromResolvedFile"), "-onlyUsePackageVersionsFromResolvedFile"},
		"unknown flag":          {extra("-enableAddressSanitizer", "YES"), "-enableAddressSanitizer"},
		"second action":         {extra("clean"), "clean"},
		"flag as a value":       {extra("-jobs", "-xcconfig"), "-jobs"},
		"missing value":         {extra("-resultBundlePath"), "-resultBundlePath"},
		"harmless flags":        {extra("-quiet", "-jobs", "4", "-resultBundlePath", "/tmp/r.xcresult", "-parallelizeTargets", "-hideShellScriptEnvironment", "-only-testing:A/B", "-parallel-testing-enabled", "NO"), ""},
		"plain argument":        {extra("SWIFT_VERSION=6", "GCC_OPTIMIZATION_LEVEL[arch=arm64]=0"), ""},
		"argument with a path":  {extra("OTHER_CFLAGS[arch=arm64]=-I/x"), "OTHER_CFLAGS"},
		"argument with a macro": {extra("OTHER_CFLAGS=$(X)"), "OTHER_CFLAGS"},
		"response file":         {extra("OTHER_SWIFT_FLAGS=@flags"), "OTHER_SWIFT_FLAGS"},
		"linker argument":       {extra("ALTERNATE_LINKER_PATH=x"), "ALTERNATE_LINKER_PATH"},
		"own argument":          {extra("SWIFT_ENABLE_PREFIX_MAPPING=NO"), "SWIFT_ENABLE_PREFIX_MAPPING"},
		"search path setting":   {settings(map[string]string{"SWIFT_INCLUDE_PATHS": "x"}), "SWIFT_INCLUDE_PATHS"},
		"conditional setting":   {settings(map[string]string{"SWIFT_INCLUDE_PATHS[sdk=macosx*]": "x"}), "SWIFT_INCLUDE_PATHS"},
		"worktree path":         {settings(map[string]string{"MY_PROJECT_PRIVATE_ROOT": "{{worktree}}"}), "$(SUPER_BUILD_WORKTREE)"},
		"other template":        {settings(map[string]string{"MY_PROJECT_PRIVATE_ROOT": "{{derived_data}}"}), "MY_PROJECT_PRIVATE_ROOT"},
		"absolute path":         {settings(map[string]string{"HEADER_SEARCH_PATHS": "/opt/include"}), "HEADER_SEARCH_PATHS"},
		"other setting":         {settings(map[string]string{"MY_FLAGS": "$(OTHER)"}), "MY_FLAGS"},
		"plain setting":         {settings(map[string]string{"OTHER_SWIFT_FLAGS": "-DX"}), ""},
	} {
		t.Run(name, func(t *testing.T) {
			in := inputs()
			tc.change(&in)
			got := in.blockedBy()
			if (got == "") != (tc.reason == "") || !strings.Contains(got, tc.reason) {
				t.Errorf("blockedBy = %q, want %q", got, tc.reason)
			}
		})
	}
}

func TestHostToolsKey(t *testing.T) {
	g := packageGraph{Identity: "id", EnvNames: []string{"FLAG"}}
	info, base := inputs().decide(g)
	if info.State != model.HostToolsShared || len(base) != 16 {
		t.Fatalf("%+v %q", info, base)
	}
	seen := map[string]string{base: "base"}
	for name, change := range map[string]func(*hostToolInputs, *packageGraph){
		"packages":      func(_ *hostToolInputs, g *packageGraph) { g.Identity = "other" },
		"Xcode":         func(in *hostToolInputs, _ *packageGraph) { in.sel.Build = "27C48" },
		"platform":      func(in *hostToolInputs, _ *packageGraph) { in.platform = config.PlatformIOSSimulator },
		"configuration": func(in *hostToolInputs, _ *packageGraph) { in.configuration = "Release" },
		"setting":       func(in *hostToolInputs, _ *packageGraph) { in.scheme.BuildSettings = map[string]string{"A": "1"} },
		"argument":      func(in *hostToolInputs, _ *packageGraph) { in.extraArgs = []string{"A=2"} },
		"variable": func(in *hostToolInputs, _ *packageGraph) {
			in.getenv = func(n string) string { return map[string]string{"FLAG": "1"}[n] }
		},
		"destination": func(in *hostToolInputs, _ *packageGraph) { in.destination = "platform=macOS,arch=x86_64" },
		"toolchain": func(in *hostToolInputs, _ *packageGraph) {
			in.getenv = func(n string) string { return map[string]string{"TOOLCHAINS": "swift"}[n] }
		},
	} {
		in, graph := inputs(), g
		change(&in, &graph)
		key := in.key(graph)
		if seen[key] != "" {
			t.Errorf("%s and %s have the same key", name, seen[key])
		}
		seen[key] = name
	}
	in := inputs()
	in.getenv = func(n string) string { return map[string]string{"UNRELATED": "1"}[n] }
	if in.key(g) != base {
		t.Error("an unrelated variable changed the key")
	}
	in = inputs()
	in.extraArgs = []string{"-quiet", "-jobs", "4"}
	if in.key(g) != base {
		t.Error("an argument that changes no compile result changed the key")
	}
	keyOf := func(destination string) string {
		in := inputs()
		in.destination = destination
		return in.key(g)
	}
	if keyOf("platform=iOS Simulator,id=A") != keyOf("platform=iOS Simulator, name=iPhone 17,OS=26.0") {
		t.Error("another device of the same platform changed the key")
	}
}

// A manifest can change the package in ways that the key does not see.
func TestManifestsThatReadTheMac(t *testing.T) {
	for name, text := range map[string]string{
		"variable name":   `let k = "FLAG"; let v = Context.environment[k]`,
		"environment map": `let env = ProcessInfo.processInfo.environment; env["FLAG"]`,
		"getenv":          `getenv("FLAG")`,
		"file check":      `FileManager.default.fileExists(atPath: "x")`,
		"file content":    `try String(contentsOfFile: "x")`,
		"process":         `let p = Process()`,
		"C library":       "import Darwin\n",
		"C library 2":     "import  Glibc\n",
	} {
		t.Run(name, func(t *testing.T) {
			f := newGraphFixture(t)
			write(t, filepath.Join(f.dd, "SourcePackages", "checkouts", "remote", "Package@swift-6.swift"), text)
			if g := f.read(); !strings.Contains(g.Unproven, "remote") || g.Identity != "" {
				t.Errorf("remote package: %+v", g)
			}
			f = newGraphFixture(t)
			write(t, filepath.Join(f.local.location, "Package.swift"), text)
			if got := fingerprint(f.target, Selection{Build: "1"}, f.dd, func(string) string { return "" }); got != "" {
				t.Errorf("local package: fingerprint %q", got)
			}
		})
	}
	f := newGraphFixture(t)
	write(t, filepath.Join(f.dd, "SourcePackages", "checkouts", "remote", "Package.swift"),
		"import Foundation\nlet a = Context.environment[\"A\"] ?? \"B\"; let c = ProcessInfo.processInfo.environment[\"C\"]")
	if g := f.read(); g.Unproven != "" || strings.Join(g.EnvNames, " ") != "A C" {
		t.Errorf("exact form: %+v", g)
	}
}

func TestManifestInputs(t *testing.T) {
	const helper = "func has(_ name: String) -> Bool {\n  return ProcessInfo.processInfo.environment[name] != nil\n}\n"
	for name, tc := range map[string]struct{ text, names, unknown string }{
		"swift-syntax":            {helper + `var a: Bool { has("B") }; var c: Bool { has("A") }`, "A B", ""},
		"helper with a variable":  {helper + `has("A"); has(x)`, "", "has"},
		"helper as a value":       {helper + `["A"].filter(has)`, "", "has"},
		"helper with another key": {strings.Replace(helper, "[name]", "[other]", 1), "", "has"},
		"comment":                 {"  // the CI environment\n/// getenv", "", ""},
		"comment ends":            {"/*\n// */ getenv(x)", "", "getenv"},
		"comment after code":      {`let url = "https://x"; getenv(x)`, "", "getenv"},
		"array":                   {"a.append(contentsOf: [1])", "", ""},
		"array from a file":       {"a.append(contentsOf: try String(contentsOf: x))", "", "contentsOf"},
	} {
		names, unknown := manifestInputs(tc.text)
		if strings.Join(names, " ") != tc.names || unknown != tc.unknown {
			t.Errorf("%s: %q, unknown %q", name, names, unknown)
		}
	}
}

// The wrapper must remove everything from the link command that is different in each worktree.
func TestLinkerWrapper(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "bin", "xcrun"), "#!/bin/sh\necho \"$*\" > \"$TRACE\"\nwhile [ $# -gt 0 ]; do [ \"$1\" = -o ] && echo linked > \"$2\"; shift; done\n")
	linker, err := installLinker(filepath.Join(dir, "tools"))
	if err != nil {
		t.Fatal(err)
	}
	if again, err := installLinker(filepath.Join(dir, "tools")); err != nil || again != linker {
		t.Errorf("second install: %s, %v", again, err)
	}
	trace, out := filepath.Join(dir, "trace"), filepath.Join(dir, "MyMacro")
	cmd := exec.Command(linker, "-rpath", "/dd/Build/Products/Debug/PackageFrameworks", "-rpath", "/usr/lib/swift", "-o", out, "a.o")
	cmd.Env = []string{"PATH=" + filepath.Join(dir, "bin") + ":/usr/bin:/bin", "TRACE=" + trace}
	if text, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	data, _ := os.ReadFile(trace)
	got := string(data)
	if strings.Contains(got, "/dd/") || !strings.HasPrefix(got, "ld -S -no_uuid -rpath @loader_path/PackageFrameworks -rpath /usr/lib/swift -o ") || !strings.Contains(got, "/MyMacro a.o") {
		t.Errorf("ld got: %s", got)
	}
	if _, err := os.Stat(out); err != nil {
		t.Error(err)
	}
}
