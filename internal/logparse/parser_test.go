package logparse

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/MikeChongCan/super-build/internal/model"
)

var updateGoldens = flag.Bool("update", false, "regenerate golden json files in testdata/")

type goldenCase struct {
	name           string
	logFile        string
	exitCode       int
	remarksEnabled bool
}

func TestGoldenLogFixtures(t *testing.T) {
	cases := []goldenCase{
		{name: "swift_error_wt_path", logFile: "swift_error_wt_path.log", exitCode: 65, remarksEnabled: true},
		{name: "linker_codesign_error", logFile: "linker_codesign_error.log", exitCode: 65},
		{name: "xctest_failure", logFile: "xctest_failure.log", exitCode: 65},
		{name: "swift_testing_failure", logFile: "swift_testing_failure.log", exitCode: 1},
		{name: "mixed_frameworks", logFile: "mixed_frameworks.log", exitCode: 1},
		{name: "truncated_timeout", logFile: "truncated_timeout.log", exitCode: 124},
		// Output of super-build for examples/RemoteMacroApp. The user and temp paths are replaced and
		// lines are cut after 300 characters.
		{name: "real_build_cached", logFile: "real_build_cached.log", remarksEnabled: true},
		{name: "real_build_error", logFile: "real_build_error.log", exitCode: 65},
		{name: "real_test_file_path", logFile: "real_test_file_path.log", exitCode: 65},
		// Output of swift test for a small package: inputs, a raw name, a thrown error, skipped tests and
		// a known issue. Of 9 tests, 4 fail and 2 are skipped.
		{name: "real_swift_testing_inputs", logFile: "real_swift_testing_inputs.log", exitCode: 1},
		// The same on a Mac with the SF Symbols app: other symbols, and a warning. Of 8 tests, 3 pass, 3 fail
		// and 2 are skipped.
		{name: "real_swift_testing_sf_symbols", logFile: "real_swift_testing_sf_symbols.log", exitCode: 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("testdata", tc.logFile))
			if err != nil {
				t.Fatalf("read fixture: %v", err)
			}
			p := New(Options{
				RepoRoot:       "/Users/USER/repo",
				DerivedData:    "/Users/USER/Library/Caches/super-build/dd/wt-repo-0123abcd",
				RemarksEnabled: tc.remarksEnabled,
				TailLines:      40,
			})
			if err := p.ParseReader(bytes.NewReader(raw)); err != nil {
				t.Fatalf("ParseReader: %v", err)
			}
			res := model.NewResult("parse_fixture")
			res.ExitCode = tc.exitCode
			res.OK = tc.exitCode == 0
			p.ApplyToResult(res, tc.exitCode)

			gotBytes, err := json.MarshalIndent(res, "", "  ")
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			gotBytes = append(gotBytes, '\n')

			goldenPath := filepath.Join("testdata", tc.name+".golden.json")
			if *updateGoldens {
				if err := os.WriteFile(goldenPath, gotBytes, 0o644); err != nil {
					t.Fatalf("write golden: %v", err)
				}
				return
			}
			wantBytes, err := os.ReadFile(goldenPath)
			if err != nil {
				t.Fatalf("read golden %s (run go test -update to generate): %v", goldenPath, err)
			}
			if !bytes.Equal(gotBytes, wantBytes) {
				t.Fatalf("golden mismatch for %s:\ngot:\n%s\nwant:\n%s", tc.name, gotBytes, wantBytes)
			}
		})
	}
}

func TestListsAreCapped(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= 65; i++ {
		fmt.Fprintf(&b, "/^wt/App/File%d.swift:%d:1: error: failure number %d\n", i, i, i)
		fmt.Fprintf(&b, "/^wt/App/File%d.swift:%d:1: warning: warning number %d\n", i, i, i)
		fmt.Fprintf(&b, "Test Case '-[S test%d]' failed (0.1 seconds).\n", i)
	}
	fmt.Fprintf(&b, "/^wt/App/Long.swift:1:1: error: %s\n", strings.Repeat("é", 100_000))
	p := New(Options{RepoRoot: "/repo", DerivedData: "/dd", TailLines: 40})
	if err := p.ParseReader(strings.NewReader(b.String())); err != nil {
		t.Fatal(err)
	}
	res := model.NewResult("xcode_build")
	p.ApplyToResult(res, 65)
	s := res.Summary
	if s.ErrorCount != 66 || len(res.Errors) != MaxErrors || s.ErrorsOmitted != 66-MaxErrors {
		t.Errorf("errors: %d shown, %+v", len(res.Errors), s)
	}
	if len(res.Warnings) != MaxWarnings || s.WarningsOmitted != 65-MaxWarnings {
		t.Errorf("warnings: %d shown, %+v", len(res.Warnings), s)
	}
	if len(res.FailingTests) != MaxFailingTests || s.FailingTestsOmitted != 65-MaxFailingTests {
		t.Errorf("tests: %d shown, %+v", len(res.FailingTests), s)
	}
	if msg := p.errors[65].Message; len(msg) > maxMessage+5 {
		t.Errorf("message has %d bytes", len(msg))
	}
}

func TestNotTrusted(t *testing.T) {
	p := New(Options{})
	p.FeedLine(`/dd/SourcePackages/checkouts/foo/Package.swift:PACKAGE-TARGET:FooMacros: error: Macro “FooMacros” from package “foo” must be enabled before it can be used`)
	res := model.NewResult("xcode_build")
	p.ApplyToResult(res, 65)
	if !p.NotTrusted() || len(res.Errors) != 1 || !strings.HasPrefix(res.Errors[0].Message, "Macro “FooMacros”") {
		t.Errorf("%v %+v", p.NotTrusted(), res.Errors)
	}
}

func TestUnmapPath(t *testing.T) {
	for raw, want := range map[string]string{
		"/^wt/App/A.swift":                "App/A.swift",
		"/^dd/Build/B.swift":              "/dd/Build/B.swift",
		"/private/var/x/repo/App/A.swift": "App/A.swift",
		"/var/x/repo/App/A.swift":         "App/A.swift",
		"/var/x/repository/A.swift":       "/var/x/repository/A.swift",
		"":                                "",
	} {
		if got, rawOut := UnmapPath(raw, "/private/var/x/repo", "/dd"); got != want || rawOut != raw {
			t.Errorf("UnmapPath(%q) = %q, %q, want %q", raw, got, rawOut, want)
		}
	}
}

func TestOrphanXCTestAssertionCountsAsFailureAndError(t *testing.T) {
	// An XCTest assertion line without a closing "Test Case ... failed"
	// line (e.g. crash/timeout) must count as both a test failure and an error.
	log := strings.Join([]string{
		"Test Case '-[AppTests.CrashTests testAborts]' started.",
		"/^wt/AppTests/CrashTests.swift:42: error: -[AppTests.CrashTests testAborts] : XCTAssertNotNil failed",
		"Fatal error: unexpectedly found nil",
	}, "\n")

	p := New(Options{RepoRoot: "/Users/USER/repo", DerivedData: "/dd", TailLines: 40})
	if err := p.ParseReader(strings.NewReader(log)); err != nil {
		t.Fatal(err)
	}
	res := model.NewResult("xcode_test")
	res.ExitCode = 65
	p.ApplyToResult(res, 65)

	if res.Summary.TestsTotal != 1 || res.Summary.TestsFailed != 1 || res.Summary.TestsPassed != 0 {
		t.Fatalf("unexpected test summary: %+v", res.Summary)
	}
	if res.Summary.ErrorCount != 1 || len(res.Errors) != 1 {
		t.Fatalf("expected 1 error from orphan XCTest assertion, got count=%d errors=%+v", res.Summary.ErrorCount, res.Errors)
	}
	if len(res.FailingTests) != 1 {
		t.Fatalf("expected 1 failing test, got %+v", res.FailingTests)
	}
	tf := res.FailingTests[0]
	if tf.Framework != "xctest" || tf.Suite != "AppTests.CrashTests" || tf.Name != "testAborts" || tf.Line != 42 || tf.File != "AppTests/CrashTests.swift" {
		t.Fatalf("unexpected orphan test failure: %+v", tf)
	}
	if res.Errors[0].File != "AppTests/CrashTests.swift" || res.Errors[0].Line != 42 {
		t.Fatalf("unexpected orphan error diagnostic: %+v", res.Errors[0])
	}
}

// The lines follow the templates in Event.HumanReadableOutputRecorder of swift-testing.
func TestSwiftTestingLines(t *testing.T) {
	cases := []struct {
		name, log               string
		passed, failed, skipped int
		failing                 []string // name file:line message
	}{
		{"several inputs", `✘ Test uses(provider:) recorded an issue with 1 argument provider → "at B.swift:1:2: x" at A.swift:87:9: Expectation failed: state == false
✘ Test uses(provider:) recorded an issue with 1 argument provider → nil at A.swift:92:9: Expectation failed: all
✘ Test uses(provider:) with 2 test cases failed after 622.035 seconds with 8 issues.
✔ Test adds(a:b:) with 1 test case passed after 0.001 seconds.
✘ Test run with 2 tests in 1 suite failed after 622.660 seconds with 8 issues.`, 1, 1, 0, []string{"uses(provider:) A.swift:87 Expectation failed: state == false"}},
		{"no location", `✘ Test throws() recorded an issue: Caught error: Failure()
✘ Test throws() failed after 0.001 seconds with 1 issue.`, 0, 1, 0, []string{"throws() :0 Caught error: Failure()"}},
		{"names", "✘ Test \"says \"hi\" twice\" failed after 0.001 seconds with 1 issue.\n✘ Test `raw name`() failed after 0.001 seconds with 1 issue.", 0, 2, 0, []string{"says \"hi\" twice :0 ", "`raw name`() :0 "}},
		{"skipped, cancelled, known issue", `➜ Test a() skipped: "not ready"
➜ Test b() skipped.
➜ Test c() was cancelled after 0.001 seconds: "enough"
━ Test d() recorded a known issue at A.swift:1:2: Expectation failed: false
━ Test d() passed after 0.001 seconds with 1 known issue.
✔ Test run with 4 tests in 0 suites passed after 0.002 seconds with 1 known issue.`, 1, 0, 3, nil},
		{"SF Symbols of xcodebuild", "\U001007c8 Test run started.\n\U001007c8 Test a() started.\n\U0010105b Test a() passed after 0.001 seconds.\n" +
			"\U0010105b Test run with 1 test in 0 suites passed after 0.001 seconds.", 1, 0, 0, nil},
		{"other lines", `✘ Suite S failed after 0.1 seconds with 1 issue.
◇ Test case passing 1 argument x → 1 to a(x:) started.
✘ Test case passing 1 argument x → 1 to a(x:) failed after 0.1 seconds with 1 issue.
✔ Test run with 0 tests in 0 suites passed after 0.001 seconds.`, 0, 0, 0, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := New(Options{})
			if err := p.ParseReader(strings.NewReader(tc.log)); err != nil {
				t.Fatal(err)
			}
			var res model.Result
			p.ApplyToResult(&res, 1)
			s := res.Summary
			if s.TestsPassed != tc.passed || s.TestsFailed != tc.failed || s.TestsSkipped != tc.skipped || s.TestsTotal != tc.passed+tc.failed+tc.skipped {
				t.Errorf("counts: %+v", s)
			}
			var failing []string
			for _, f := range res.FailingTests {
				failing = append(failing, fmt.Sprintf("%s %s:%d %s", f.Name, f.File, f.Line, f.Message))
			}
			if !slices.Equal(failing, tc.failing) {
				t.Errorf("failing tests: %q", failing)
			}
		})
	}
}

func TestUnfinishedTestRuns(t *testing.T) {
	const (
		swiftStart, swiftEnd = "◇ Test run started.\n", "✔ Test run with 3 tests in 1 suite passed after 0.1 seconds.\n"
		xcStart, xcEnd       = "Test Suite 'All tests' started at 2026-12-25 18:02:28.575.\n", "Test Suite 'All tests' passed at 2026-12-25 18:02:28.577.\n"
	)
	for name, tc := range map[string]struct {
		log  string
		want int
	}{
		"both ended":             {xcStart + xcEnd + swiftStart + swiftEnd, 0},
		"no tests":               {"Build complete!\n", 0},
		"swift testing":          {xcStart + xcEnd + swiftStart, 1},
		"xctest":                 {xcStart + "Test Suite 'A' started at 2026-12-25 18:02:28.575.\n", 1},
		"xctest, then the other": {xcStart + swiftStart + swiftEnd, 1},
		"known issues":           {swiftStart + "━ Test run with 1 test in 0 suites passed after 0.1 seconds with 1 known issue.\n", 0},
		"text before the end":    {swiftStart + "50 %" + swiftEnd, 0},
		"selected, failed":       {strings.ReplaceAll(xcStart+strings.Replace(xcEnd, "passed", "failed", 1), "All", "Selected"), 0},
	} {
		p := New(Options{})
		if err := p.ParseReader(strings.NewReader(tc.log)); err != nil || p.Unfinished() != tc.want {
			t.Errorf("%s: %d, %v", name, p.Unfinished(), err)
		}
	}
	// Output of swift test for a package with a test that calls exit(0), the second one on a Mac with the
	// SF Symbols app. The exit code was 0.
	for _, log := range []string{"real_swift_testing_exit.log", "real_swift_testing_sf_symbols_exit.log"} {
		data, err := os.ReadFile(filepath.Join("testdata", log))
		if err != nil {
			t.Fatal(err)
		}
		p := New(Options{})
		if err := p.ParseReader(bytes.NewReader(data)); err != nil || p.Unfinished() != 1 {
			t.Errorf("%s: %d, %v", log, p.Unfinished(), err)
		}
	}
	for _, log := range []string{"real_swift_testing_inputs.log", "real_swift_testing_sf_symbols.log", "real_test_file_path.log", "swift_testing_failure.log"} {
		data, err := os.ReadFile(filepath.Join("testdata", log))
		if err != nil {
			t.Fatal(err)
		}
		p := New(Options{})
		if err := p.ParseReader(bytes.NewReader(data)); err != nil || p.Unfinished() != 0 {
			t.Errorf("%s: %d, %v", log, p.Unfinished(), err)
		}
	}
}

// XCTest on Linux writes Suite.test and not -[Module.Suite test].
func TestXCTestOnLinux(t *testing.T) {
	p := New(Options{RepoRoot: "/r"})
	for _, line := range []string{
		"Test Suite 'All tests' started at 2026-12-28 10:00:00.000",
		"Test Case 'OldTests.testOne' started at 2026-12-28 10:00:00.000",
		"Test Case 'OldTests.testOne' passed (0.25 seconds)",
		"/r/Tests/T.swift:4: error: OldTests.testTwo : XCTAssertEqual failed: (\"3\") is not equal to (\"2\") - ",
		"Test Case 'OldTests.testTwo' failed (0.5 seconds)",
		"/r/Tests/T.swift:9: error: OldTests.test登录 : XCTAssertTrue failed - ",
		"Test Case 'OldTests.test登录' failed (0.5 seconds)",
	} {
		p.FeedLine(line)
	}
	r := &model.Result{}
	p.ApplyToResult(r, 1)
	if s := r.Summary; s.TestsPassed != 1 || s.TestsFailed != 2 || len(r.FailingTests) != 2 {
		t.Fatalf("%+v, %+v", s, r.FailingTests)
	}
	if f := r.FailingTests[0]; f.Suite != "OldTests" || f.Name != "testTwo" || f.Line != 4 || !strings.Contains(f.Message, "is not equal") {
		t.Errorf("%+v", f)
	}
}

func TestDiagnosticIsNotALinuxTest(t *testing.T) {
	p := New(Options{RepoRoot: "/r"})
	p.FeedLine("/r/check.sh:3: error: Info.plist : missing key")
	r := &model.Result{}
	p.ApplyToResult(r, 65)
	if r.Summary.TestsFailed != 0 || len(r.FailingTests) != 0 || len(r.Errors) != 1 || r.Errors[0].Line != 3 {
		t.Errorf("%+v, %+v, %+v", r.Summary, r.FailingTests, r.Errors)
	}
}

// Output of swift build in Swift 6.4, whose default build system writes colors and links to a pipe.
func TestTerminalCodes(t *testing.T) {
	p := New(Options{RepoRoot: "/r", TailLines: 5})
	for _, line := range []string{
		"/r/Sources/Demo.swift:1:28: \x1b[1;31merror: \x1b[1;39mcannot convert\x1b[0;0m",
		"\x1b[0;36m1 |\x1b[0;0m public func two() -> Int { \x1b[4;39m\"x\"\x1b[0;0m }",
		"/r/Sources/Demo.swift:2:25: \x1b[1;33mwarning: \x1b[1;39mnever used\x1b[0;0m [#\x1b]8;;https://example.com/no-usage\x1b\\NoUsage\x1b]8;;\x1b\\]",
	} {
		p.FeedLine(line)
	}
	r := &model.Result{}
	p.ApplyToResult(r, 1)
	if len(r.Errors) != 1 || r.Errors[0].File != "Sources/Demo.swift" || r.Errors[0].Line != 1 || r.Errors[0].Message != "cannot convert" {
		t.Errorf("errors %+v", r.Errors)
	}
	if len(r.Warnings) != 1 || r.Warnings[0].Line != 2 || r.Warnings[0].Message != "never used [#NoUsage]" {
		t.Errorf("warnings %+v", r.Warnings)
	}
	if strings.Contains(strings.Join(r.Tail, ""), "\x1b") {
		t.Errorf("tail %q", r.Tail)
	}
}
