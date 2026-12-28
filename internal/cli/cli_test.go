package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/skill"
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

// newRepo makes a repository with one project, goes there, and isolates the settings.
func newRepo(t *testing.T, schemes ...string) string {
	t.Helper()
	home, repo := t.TempDir(), t.TempDir()
	for _, e := range config.EnvInfos {
		t.Setenv(e.Name, "")
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	dev := filepath.Join(home, "Xcode.app", "Contents", "Developer")
	write(t, filepath.Join(dev, "usr", "bin", "xcodebuild"), `#!/bin/sh
echo '[{"target":"App","buildSettings":{"PRODUCT_TYPE":"com.apple.product-type.application","SUPPORTED_PLATFORMS":"macosx"}}]'
`)
	t.Setenv("DEVELOPER_DIR", dev)
	write(t, filepath.Join(home, "bin", "swift"), "#!/bin/sh\n") // Linux needs one in PATH
	t.Setenv("PATH", filepath.Join(home, "bin")+":"+os.Getenv("PATH"))
	write(t, filepath.Join(repo, ".git"), "x")
	write(t, filepath.Join(repo, "App.xcodeproj", "project.pbxproj"), "{}")
	for _, s := range schemes {
		write(t, filepath.Join(repo, "App.xcodeproj", "xcshareddata", "xcschemes", s+".xcscheme"), "")
	}
	t.Chdir(repo)
	return repo
}

func execute(tty bool, args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = Execute(context.Background(), args, &out, &errOut, Options{StdoutIsTTY: tty})
	return code, out.String(), errOut.String()
}

func result(t *testing.T, args ...string) *model.Result {
	t.Helper()
	code, out, _ := execute(false, args...)
	var r model.Result
	dec := json.NewDecoder(strings.NewReader(out))
	if err := dec.Decode(&r); err != nil {
		t.Fatalf("%v: %v in %q", args, err, out)
	}
	if dec.More() {
		t.Errorf("%v: more than one JSON document", args)
	}
	if code != r.ExitCode || r.SchemaVersion != 1 || r.OK != (code == 0) {
		t.Errorf("%v: exit %d, result %+v", args, code, r)
	}
	if !r.OK && (r.ErrorCode == "" || r.Message == "" || len(r.NextSteps) == 0) {
		t.Errorf("%v: the failure is not complete: %+v", args, r)
	}
	return &r
}

// Nobody can answer a question in a pipe, so an unclear command ends with exact commands.
func TestAmbiguousWithoutATerminal(t *testing.T) {
	newRepo(t, "App", "My Demo")
	r := result(t, "xcode", "build", "--platform", "macos", "--", "-quiet")
	want := []string{
		"super-build xcode build --platform macos --scheme App --project App.xcodeproj -- -quiet",
		"super-build xcode build --platform macos --scheme 'My Demo' --project App.xcodeproj -- -quiet",
	}
	if r.ErrorCode != model.CodeAmbiguous || r.ExitCode != model.ExitUsage || len(r.Candidates) != 2 || !slices.Equal(r.NextSteps, want) {
		t.Errorf("%+v", r)
	}
	if r := result(t, "init"); r.ErrorCode != model.CodeAmbiguous || r.NextSteps[0] != "super-build init --scheme App --project App.xcodeproj" {
		t.Errorf("init: %+v", r)
	}
	// On a terminal it is the same answer as text, and still no question.
	code, out, errOut := execute(true, "xcode", "build")
	if code != model.ExitUsage || out != "" || !strings.Contains(errOut, "next: super-build xcode build --scheme App") {
		t.Errorf("exit %d, %q, %q", code, out, errOut)
	}
}

func TestInit(t *testing.T) {
	repo := newRepo(t, "App", "Demo")
	r := result(t, "init", "--scheme", "Demo")
	if !r.OK || r.Init == nil || r.Init.Project != "App.xcodeproj" || r.Init.Platform != config.PlatformMacOS {
		t.Fatalf("%+v %+v", r, r.Init)
	}
	p, err := config.LoadProject(repo)
	if err != nil || p.DefaultScheme != "Demo" || p.Schemes["Demo"].Platform != config.PlatformMacOS {
		t.Errorf("%+v, %v", p, err)
	}
	r = result(t, "init", "--scheme", "App")
	if r.ErrorCode != model.CodeConfigExists || !slices.Contains(r.NextSteps, "super-build init --scheme App --force") {
		t.Errorf("second init: %+v", r)
	}
	if r := result(t, "init", "--scheme", "App", "--force"); !r.OK {
		t.Errorf("force: %+v", r)
	}
	if p, _ := config.LoadProject(repo); p.DefaultScheme != "App" {
		t.Errorf("force did not replace the file: %+v", p)
	}
}

func TestInvalidCommands(t *testing.T) {
	newRepo(t, "App")
	for _, args := range [][]string{
		{"bogus"}, {"xcode", "build", "--bogus"}, {"xcode", "build", "Release"}, {"version", "--format", "xml", "--json"},
		{"xcode", "build", "--timeout", "soon"}, {"cache", "clean", "--min-free-gb", "-1"}, {"app", "stop"},
		{"xcode", "run", "--env", "NAME"}, {"xcode", "build", "--platform", "tvos"}, {"spm", "test", "--target", "X"},
		{"xcode"}, {"xcode", "biuld"}, {"xcode", "biuld", "--scheme", "App"}, {"spm"}, {"app", "--json"}, {"cache", "purge"}, {"targets"},
		{"xcode", "build", "--skip-macro-validation=maybe"},
		{"slot"}, {"slot", "--"}, {"slot", "true"}, {"slot", "true", "--", "x"},
		{"slot", "--", "no-such-command"},
	} {
		if r := result(t, args...); r.ErrorCode != model.CodeUsage || r.ExitCode != model.ExitUsage {
			t.Errorf("%v: %+v", args, r)
		}
	}
	write(t, config.ProjectFile, "version = 1\n[trust]\nskip_macro_validation = true")
	if r := result(t, "xcode", "build"); r.ErrorCode != model.CodeConfig {
		t.Errorf("%+v", r)
	}
}

func TestCommandGroups(t *testing.T) {
	for _, group := range []string{"xcode", "spm", "app", "cache", "targets"} {
		if code, out, _ := execute(false, group, "--help"); code != 0 || !strings.Contains(out, "Available Commands") {
			t.Errorf("%s --help: exit %d, %q", group, code, out)
		}
	}
	if r := result(t, "xcode", "biuld"); !strings.Contains(r.Message, `"biuld"`) || !strings.Contains(r.Message, "build-for-testing") {
		t.Errorf("message: %s", r.Message)
	}
}

// An explicit false wins over the environment and the user config.
func TestFlagsWithThreeStates(t *testing.T) {
	newRepo(t, "App")
	command := func(flags ...string) string {
		r := result(t, append([]string{"xcode", "build", "--platform", "macos", "--dry-run"}, flags...)...)
		if r.DryRun == nil {
			t.Fatalf("%+v", r)
		}
		return strings.Join(r.DryRun.Command, " ")
	}
	for _, tc := range []struct{ flag, variable, arg string }{
		{"--skip-macro-validation", "SUPER_BUILD_SKIP_MACRO_VALIDATION", "-skipMacroValidation"},
		{"--skip-plugin-validation", "SUPER_BUILD_SKIP_PLUGIN_VALIDATION", "-skipPackagePluginValidation"},
		{"--cache-remarks", "SUPER_BUILD_CACHE_REMARKS", "COMPILATION_CACHE_ENABLE_DIAGNOSTIC_REMARKS=YES"},
	} {
		if strings.Contains(command(), tc.arg) || !strings.Contains(command(tc.flag), tc.arg) {
			t.Errorf("%s: default or true is wrong", tc.flag)
		}
		t.Setenv(tc.variable, "true")
		if !strings.Contains(command(), tc.arg) || strings.Contains(command(tc.flag+"=false"), tc.arg) {
			t.Errorf("%s=false does not win over %s", tc.flag, tc.variable)
		}
	}
}

func TestOutputFormat(t *testing.T) {
	newRepo(t, "App")
	for _, tc := range []struct {
		tty  bool
		args []string
		json bool
	}{
		{false, nil, true}, {true, nil, false}, {true, []string{"--json"}, true},
		{true, []string{"--format", "json"}, true}, {false, []string{"--format", "text"}, false},
	} {
		_, out, _ := execute(tc.tty, append([]string{"version"}, tc.args...)...)
		if json.Valid([]byte(out)) != tc.json {
			t.Errorf("tty %v, %v: %q", tc.tty, tc.args, out)
		}
	}
}

func TestRetry(t *testing.T) {
	a := &app{args: []string{"xcode", "test", "--scheme", "Old", "--workspace=A.xcworkspace", "--json", "--", "--scheme", "it's"}}
	want := `super-build xcode test --json --scheme New --project B.xcodeproj -- --scheme 'it'\''s'`
	if got := a.retry([]string{"--scheme", "New", "--project", "B.xcodeproj"}); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	// `xcode app-path` has no --app-path, so the next step starts the app.
	a.args = []string{"xcode", "app-path", "--scheme", "App"}
	if got := a.retry([]string{"--app-path", "/x/One.app"}); got != "super-build xcode run --scheme App --app-path /x/One.app" {
		t.Errorf("app path: %s", got)
	}
}

func TestSkillCommand(t *testing.T) {
	newRepo(t, "App")
	if _, out, _ := execute(false, "skill"); out != string(skill.Text) {
		t.Error("skill in a pipe must print the Markdown")
	}
	if r := result(t, "skill", "--json"); r.Skill == nil || r.Skill.Text == "" {
		t.Errorf("%+v", r)
	}
	if r := result(t, "skill", "install"); !r.OK || !strings.HasSuffix(r.Skill.Path, "/.claude/skills/super-build/SKILL.md") {
		t.Errorf("%+v", r)
	}
	write(t, ".claude/skills/super-build/SKILL.md", "mine")
	if r := result(t, "skill", "install"); r.ErrorCode != model.CodeSkillExists || !slices.Contains(r.NextSteps, "super-build skill install --force") {
		t.Errorf("%+v", r)
	}
}

func TestMCPErrorsGoToStderr(t *testing.T) {
	var out, errOut bytes.Buffer
	code := Execute(context.Background(), []string{"mcp"}, &out, &errOut, Options{RunMCP: func(context.Context) error { return errors.New("broken") }})
	if code != model.ExitFailure || out.Len() != 0 || !strings.Contains(errOut.String(), "broken") {
		t.Errorf("exit %d, %q, %q", code, out.String(), errOut.String())
	}
}

// Every command in the documentation for agents and people must exist.
func TestDocumentedCommands(t *testing.T) {
	root := (&app{}).root()
	code := regexp.MustCompile("(?s)```sh\n.*?```|`[^`\n]+`")
	line := regexp.MustCompile("(?m)^`?super-build ([a-z][^`#\n|]*)")
	for _, path := range []string{"../../skills/super-build/SKILL.md", "../../README.md", "../../README.zh-CN.md", "../../AGENTS.md"} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		blocks := strings.Join(code.FindAllString(string(data), -1), "\n")
		for _, m := range line.FindAllStringSubmatch(blocks, -1) {
			words := strings.Fields(m[1])
			if i := slices.Index(words, "--"); i >= 0 {
				words = words[:i]
			}
			cmd, rest, err := root.Find(words)
			if err != nil || cmd == root {
				t.Errorf("%s: unknown command: super-build %s", path, m[1])
				continue
			}
			for _, w := range rest {
				name, _, _ := strings.Cut(strings.TrimLeft(w, "-"), "=")
				if strings.HasPrefix(w, "--") && cmd.Flags().Lookup(name) == nil && root.PersistentFlags().Lookup(name) == nil {
					t.Errorf("%s: unknown flag %s in: super-build %s", path, w, m[1])
				}
			}
		}
	}
}

func TestMaxTurnSchema(t *testing.T) {
	_, out, _ := execute(false, "schema")
	var d Description
	if err := json.Unmarshal([]byte(out), &d); err != nil {
		t.Fatal(err)
	}
	choices := d.UserConfig.Properties["builds"].Properties["max_turn"].OneOf
	if len(choices) != 2 || choices[0].Type != "string" || choices[1].Type != "integer" || choices[1].Minimum == nil || *choices[1].Minimum != 0 || choices[1].Maximum == nil || *choices[1].Maximum != 9223372036 {
		t.Errorf("max_turn schema choices = %+v", choices)
	}
}

// schema prints what the code really has.
func TestSchema(t *testing.T) {
	_, out, _ := execute(false, "schema")
	var d struct {
		Commands []struct {
			Usage string `json:"usage"`
		} `json:"commands"`
		ErrorCodes []struct {
			Code        string   `json:"code"`
			Description string   `json:"description"`
			NextSteps   []string `json:"default_next_steps"`
		} `json:"error_codes"`
		ExitCodes []model.ExitInfo `json:"exit_codes"`
		Result    struct {
			Properties map[string]any `json:"properties"`
		} `json:"result_schema"`
		Job struct {
			Properties map[string]any `json:"properties"`
		} `json:"job_schema"`
		Project struct {
			Properties map[string]any `json:"properties"`
		} `json:"project_config_schema"`
		User struct {
			Properties map[string]any `json:"properties"`
		} `json:"user_config_schema"`
	}
	if err := json.Unmarshal([]byte(out), &d); err != nil {
		t.Fatal(err)
	}
	var usages []string
	for _, c := range d.Commands {
		usages = append(usages, c.Usage)
	}
	for _, want := range []string{"super-build init", "super-build xcode test", "super-build cache clean", "super-build skill install", "super-build schema", "super-build mcp"} {
		if !slices.ContainsFunc(usages, func(u string) bool { return strings.HasPrefix(u, want) }) {
			t.Errorf("%s is missing in %v", want, usages)
		}
	}
	for key, properties := range map[string]map[string]any{"next_steps": d.Result.Properties, "state": d.Job.Properties, "default_scheme": d.Project.Properties, "trust": d.User.Properties} {
		if properties[key] == nil {
			t.Errorf("%s is missing in its schema", key)
		}
	}
	for _, key := range []string{`"--reason"`, `"max_turn"`, `"SUPER_BUILD_MAX_TURN"`, `"limit_sec"`, `"turn_limit"`, `"extra_builds"`, `"max_per_project"`, `"SUPER_BUILD_EXTRA_BUILDS"`, `"SUPER_BUILD_MAX_PER_PROJECT"`,
		`"SUPER_BUILD_NO_EXTRA"`, `"SUPER_BUILD_NO_PROJECT_LIMIT"`, `"no_extra"`, `"no_project_limit"`,
		`"SUPER_BUILD_SLIM_SIMULATORS"`, `"slim"`, `"keep"`, `"simulator_slim"`,
	} {
		if !strings.Contains(out, key) {
			t.Errorf("schema missing %s", key)
		}
	}
	if len(d.ExitCodes) != 6 || !slices.ContainsFunc(d.ExitCodes, func(info model.ExitInfo) bool { return info.Code == 76 }) {
		t.Errorf("exit codes: %+v", d.ExitCodes)
	}

	inSchema := map[string]bool{}
	for _, e := range d.ErrorCodes {
		inSchema[e.Code] = true
		if e.Description == "" {
			t.Errorf("%s has no description", e.Code)
		}
	}
	for name, value := range errorCodesInSource(t) {
		if !inSchema[value] {
			t.Errorf("the code uses %s (%q), but the schema does not have it: add it to model.ErrorInfos", name, value)
		}
	}
}

// errorCodesInSource returns every error code that non-test code uses, by its Go name.
func errorCodesInSource(t *testing.T) map[string]string {
	t.Helper()
	values := map[string]string{}
	source, err := os.ReadFile("../model/errors.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`(Code\w+)\s+ErrorCode = "(\w+)"`).FindAllStringSubmatch(string(source), -1) {
		values[m[1]] = m[2]
	}
	if len(values) < 20 {
		t.Fatalf("found only %d error codes", len(values))
	}
	used := map[string]string{}
	err = filepath.WalkDir("../..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range regexp.MustCompile(`model\.(Code[A-Z]\w+)`).FindAllStringSubmatch(string(text), -1) {
			value, ok := values[m[1]]
			if !ok {
				t.Errorf("%s: %s is not an ErrorCode in model/errors.go", path, m[1])
			}
			used[m[1]] = value
		}
		if m := regexp.MustCompile(`(ErrorCode:|ErrorCode =|Errorf\()\s*"`).FindString(string(text)); m != "" && strings.HasPrefix(m, "ErrorCode") && !strings.HasSuffix(path, "model/errors.go") {
			t.Errorf("%s: use a constant of model/errors.go and not a text as error code", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for name := range values {
		if used[name] == "" && name != "CodeInternal" {
			t.Errorf("%s is never used", name)
		}
	}
	return used
}

func TestEnsureCompilationCache(t *testing.T) {
	newRepo(t)
	root := t.TempDir()
	t.Setenv("SUPER_BUILD_XCODE_CACHE_ROOT", root)
	path := filepath.Join(root, "CompilationCache.noindex")
	if r := result(t, "cache", "clean", "--ensure-cas-dir", "--dry-run"); !r.OK {
		t.Fatal(r)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("dry run created compilation cache")
	}
	if r := result(t, "cache", "clean", "--ensure-cas-dir"); !r.OK {
		t.Fatal(r)
	}
	if r := result(t, "cache", "status"); !r.OK || !r.CacheStatus.CAS.Owned {
		t.Fatal(r)
	}
}

func TestFailedCacheSetupRetainsCleanupReport(t *testing.T) {
	newRepo(t)
	root := t.TempDir()
	t.Setenv("SUPER_BUILD_XCODE_CACHE_ROOT", root)
	write(t, filepath.Join(root, "CompilationCache.noindex"), "file")
	r := result(t, "cache", "clean", "--ensure-cas-dir")
	if r.OK || r.CleanReport == nil || len(r.CleanReport.Skipped) == 0 {
		t.Fatal(r)
	}
}

func TestUserConfigUnknownKeyWarnings(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "super-build")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/super-build").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	repo := newRepo(t, "App")
	write(t, filepath.Join(repo, "Package.swift"), "// swift-tools-version: 6.0\n")
	cfgPath := filepath.Join(os.Getenv("HOME"), ".config", "super-build", "config.toml")
	write(t, cfgPath, "[cache]\nmin_free_gb = 0\n[future]\nflag = true\n")

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"xcode", []string{"xcode", "build", "--platform", "macos", "--dry-run"}},
		{"spm", []string{"spm", "build", "--dry-run"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out, errOut := execute(false, tc.args...)
			if code != 0 {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
			}
			var r model.Result
			if err := json.Unmarshal([]byte(out), &r); err != nil || !r.OK {
				t.Fatalf("invalid json or not ok: %v, %q", err, out)
			}
			if strings.Count(errOut, "super-build: warning:") != 1 || !strings.Contains(errOut, "future.flag") {
				t.Errorf("stderr = %q, want one warning naming future.flag", errOut)
			}
			if !slices.ContainsFunc(r.Hints, func(h string) bool { return strings.Contains(h, "future.flag") }) {
				t.Errorf("hints = %q, want warning naming future.flag", r.Hints)
			}
		})
	}

	t.Run("doctor", func(t *testing.T) {
		r := result(t, "doctor")
		if !r.OK || r.Doctor == nil {
			t.Fatalf("%+v", r)
		}
		if !slices.ContainsFunc(r.Doctor.Checks, func(c model.DoctorCheck) bool {
			return c.Name == "user_config" && c.Status == "warn" && strings.Contains(c.Message, "future.flag")
		}) {
			t.Errorf("doctor checks = %+v", r.Doctor.Checks)
		}
	})

	t.Run("slot", func(t *testing.T) {
		cmd := exec.Command(bin, "slot", "--", "true")
		cmd.Dir = repo
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("slot -- true failed: %v, stdout %q, stderr %q", err, stdout.String(), stderr.String())
		}
		if stdout.Len() != 0 {
			t.Errorf("stdout = %q, want empty", stdout.String())
		}
		if errOut := stderr.String(); strings.Count(errOut, "super-build: warning:") != 1 || !strings.Contains(errOut, "future.flag") {
			t.Errorf("stderr = %q, want one warning naming future.flag", errOut)
		}
	})
}
