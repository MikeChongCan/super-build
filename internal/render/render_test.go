package render

import (
	"strings"
	"testing"

	"github.com/MikeChongCan/super-build/internal/model"
)

func TestFailedBuild(t *testing.T) {
	r := model.NewResult("xcode_build")
	r.Errors = []model.Diagnostic{{File: "App/A.swift", Line: 3, Column: 4, Message: "broken", Count: 2}}
	r.Summary = &model.SummaryInfo{ErrorCount: 9, ErrorsOmitted: 7}
	r.Paths = &model.PathsInfo{RawLogPath: "/log"}
	r.ExitCode = 65
	r.Fail(model.Errorf(model.CodeBuildFailed, "the build failed").Steps("fix it", "less /log"))
	want := `✖ App/A.swift:3:4: broken (x2)
… and 7 more errors in the raw log
log: /log
error: the build failed (build_failed, exit 65)
  next: fix it
  next: less /log
`
	if got := Text(r); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestSuccessfulBuild(t *testing.T) {
	rate := 97.5
	r := model.NewResult("xcode_test")
	r.OK = true
	r.Summary = &model.SummaryInfo{TestsTotal: 3, TestsPassed: 2, TestsSkipped: 1}
	r.Cache = &model.CacheMetrics{Hits: 39, Misses: 1, HitRatePct: &rate}
	r.HostTools = &model.HostToolsInfo{State: model.HostToolsShared, Reason: "pinned"}
	r.Paths = &model.PathsInfo{RawLogPath: "/log"}
	r.Timing = &model.TimingInfo{DurationMS: 1500}
	want := `ok: xcode_test
tests: 2 passed, 0 failed, 1 skipped
cache: 97.5 % hits (39 of 40 tasks)
host tools: shared (pinned)
log: /log
time: 1.5 s
`
	if got := Text(r); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestOneValueOutputs(t *testing.T) {
	for want, r := range map[string]*model.Result{
		"/x/App.app\n": {OK: true, Operation: "xcode_app_path", Paths: &model.PathsInfo{AppPath: "/x/App.app"}},
		"1.2.3\n":      {OK: true, Operation: "version", Version: "1.2.3"},
	} {
		if got := Text(r); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestReports(t *testing.T) {
	for name, tc := range map[string]struct {
		r    model.Result
		want []string
	}{
		"clean": {model.Result{OK: true, CleanReport: &model.CleanReport{
			DryRun: true, Actions: []model.CleanAction{{Path: "/a", Bytes: 2 << 30, Reason: "idle"}}, Skipped: []model.CleanSkip{{Path: "/b", Reason: "in use"}},
		}}, []string{"would delete /a (2.0 GB", "kept /b (in use)"}},
		"status": {model.Result{OK: true, CacheStatus: &model.CacheStatusReport{
			Root: "/c", DerivedData: []model.CacheEntry{{Name: "wt-a", Owned: false, Locked: true}}, DerivedDataOmitted: 2,
		}}, []string{"root: /c", "DerivedData: 3 folders", "in use, not managed", "2 more folders"}},
		"doctor":  {model.Result{OK: true, Doctor: &model.DoctorReport{Checks: []model.DoctorCheck{{Name: "xcode", Status: "error", Message: "none", Fix: "install"}}}}, []string{"[error] xcode: none", "fix: install"}},
		"targets": {model.Result{OK: true, Targets: &model.TargetsReport{DefaultScheme: "App", Schemes: []model.SchemeInfo{{Name: "App", Project: "A.xcodeproj", Exists: true}}}}, []string{"App  A.xcodeproj  default"}},
		"dry run": {model.Result{OK: true, DryRun: &model.DryRunInfo{Command: []string{"xcodebuild", "build"}}}, []string{"xcodebuild\nbuild\n"}},
		"stop":    {model.Result{OK: true, Stop: &model.StopReport{Stopped: 1}}, []string{"stopped 1"}},
		"run":     {model.Result{OK: true, Run: &model.RunInfo{PID: 7, LogTail: []string{"hello"}}}, []string{"pid: 7", "hello"}},
	} {
		got := Text(&tc.r)
		for _, w := range tc.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %q is missing in\n%s", name, w, got)
			}
		}
	}
}

func TestDoctorSlotOptOuts(t *testing.T) {
	r := model.NewResult("doctor")
	r.OK = true
	r.Doctor = &model.DoctorReport{Slots: &model.SlotsReport{
		Running: []model.SlotUse{{Command: "test", NoExtra: true}},
		Waiting: []model.SlotUse{{Command: "release", NoProjectLimit: true}},
	}}
	got := Text(r)
	if !strings.Contains(got, "no extra builds") || !strings.Contains(got, "no project limit") {
		t.Fatal(got)
	}
}
