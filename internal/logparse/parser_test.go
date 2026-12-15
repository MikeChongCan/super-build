package logparse

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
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
