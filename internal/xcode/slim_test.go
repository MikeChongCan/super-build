package xcode

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MikeChongCan/super-build/internal/cache"
	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/model"
)

// slimFixture has one simulator. The fake simslim keeps its state in files: `state` like simctl
// prints it, and `off` with one category per line.
func slimFixture(t *testing.T, build, state, off string) *fixture {
	t.Helper()
	f := newFixture(t, build)
	f.env.Settings.SlimSimulators, f.env.Settings.SlotsDir = true, filepath.Join(f.tmp, "slots")
	t.Setenv("PATH", filepath.Join(f.tmp, "bin")+":/usr/bin:/bin") // not the real simslim
	t.Setenv("SIM", f.tmp)
	write(t, filepath.Join(f.tmp, "state"), state)
	write(t, filepath.Join(f.tmp, "off"), off)
	write(t, filepath.Join(f.tmp, "bin", "xcrun"), `#!/bin/sh
[ "$2" != shutdown ] || { echo "simctl $*" >> "$TRACE"; printf Shutdown > "$SIM/state"; exit 0; }
echo '{"devices":{"com.apple.CoreSimulator.SimRuntime.iOS-27-3":[{"udid":"SIM-1","name":"iPhone","state":"'"$(cat "$SIM/state")"'","isAvailable":true}]}}'
`)
	write(t, filepath.Join(f.tmp, "bin", "simslim"), `#!/bin/sh
echo "simslim $*" >> "$TRACE"
[ "$1" != "$SIMSLIM_HANGS" ] || { sleep 20 & wait; }
[ "$1" != "$SIMSLIM_FAILS" ] || { echo "it broke" >&2; exit 1; }
case $1 in
  boot) printf Booted > "$SIM/state" ;;
  on) printf 'widgets\nstore\n' > "$SIM/off" ;;
  enable) for id in $(echo "$3" | tr , ' '); do grep -vx "$id" "$SIM/off" > "$SIM/new"; mv "$SIM/new" "$SIM/off"; done ;;
  profiles) echo '[{"id":"widgets","labels":["com.apple.chronod"]},{"id":"store","labels":["com.apple.apsd"]}]' ;;
  status)
    list=; n=0
    for id in $(cat "$SIM/off"); do list="$list,{\"id\":\"$id\",\"labels\":[\"com.example.$id\"]}"; n=$((n+1)); done
    echo "{\"managedDisabled\":$n,\"persistent\":${PERSISTENT:-true},\"dropped\":[${list#,}]}" ;;
esac
`)
	return f
}

func (f *fixture) test() *model.Result {
	return f.run(RunRequest{Action: "test", TargetRequest: TargetRequest{Platform: config.PlatformIOSSimulator}})
}

func hinted(r *model.Result, text string) bool {
	return slices.ContainsFunc(r.Hints, func(h string) bool { return strings.Contains(h, text) })
}

func TestSlimSimulator(t *testing.T) {
	for _, tc := range []struct {
		name, state, off string
		keep             []string
		env              map[string]string
		wantState        model.SimulatorSlimState
		wantOff          []string
		wantCalls        []string // without status and profiles
		wantHint         string
	}{
		{name: "stopped and stock", state: "Shutdown", wantState: model.SimulatorSlim, wantOff: []string{"widgets", "store"}, wantCalls: []string{"boot SIM-1", "on SIM-1"}},
		{name: "stopped and slim", state: "Shutdown", off: "widgets", wantState: model.SimulatorSlim, wantOff: []string{"widgets"}, wantCalls: []string{"boot SIM-1"}},
		{name: "running and slim", state: "Booted", off: "widgets", wantState: model.SimulatorSlim, wantOff: []string{"widgets"}},
		{name: "running and stock is never restarted", state: "Booted", wantState: model.SimulatorStock, wantHint: "simslim on SIM-1"},
		{name: "keep a category", state: "Shutdown", keep: []string{"store"}, wantState: model.SimulatorSlim, wantOff: []string{"widgets"}, wantCalls: []string{"boot SIM-1", "on SIM-1", "enable SIM-1 store"}},
		{name: "keep what is on already", state: "Booted", off: "widgets", keep: []string{"store", "com.apple.apsd"}, wantState: model.SimulatorSlim, wantOff: []string{"widgets"}},
		{name: "keep an unknown name", state: "Booted", off: "widgets", keep: []string{"stroe"}, wantState: model.SimulatorStock, wantHint: `"stroe"`},
		{name: "keep everything", state: "Shutdown", keep: []string{"store", "widgets"}, wantState: model.SimulatorStock},
		{name: "old runtime", state: "Shutdown", env: map[string]string{"PERSISTENT": "false"}, wantState: model.SimulatorSlim, wantOff: []string{"widgets", "store"}, wantCalls: []string{"boot SIM-1", "on SIM-1 --no-reboot"}},
		{name: "simslim fails", state: "Shutdown", env: map[string]string{"SIMSLIM_FAILS": "on"}, wantState: model.SimulatorStock, wantCalls: []string{"boot SIM-1", "on SIM-1"}, wantHint: "it broke"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := slimFixture(t, "exit 0", tc.state, tc.off)
			f.env.Project.Simulator.Keep = tc.keep
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			r := f.test()
			s := r.SimulatorSlim
			if !r.OK || s == nil || s.State != tc.wantState || s.Reason == "" || !slices.Equal(s.Disabled, tc.wantOff) {
				t.Fatalf("ok=%v slim=%+v hints=%q", r.OK, s, r.Hints)
			}
			var calls []string
			for _, c := range f.calls("simslim ") {
				c = strings.TrimPrefix(c, "simslim ")
				if !strings.HasPrefix(c, "status ") && !strings.HasPrefix(c, "profiles ") {
					calls = append(calls, c)
				}
			}
			if !slices.Equal(calls, tc.wantCalls) {
				t.Errorf("calls %q, want %q", calls, tc.wantCalls)
			}
			if hinted(r, tc.wantHint) != (tc.wantHint != "") {
				t.Errorf("hints %q, want %q", r.Hints, tc.wantHint)
			}
		})
	}
}

func TestSlimSimulatorWithoutSimslim(t *testing.T) {
	f := slimFixture(t, "exit 0", "Shutdown", "")
	if err := os.Remove(filepath.Join(f.tmp, "bin", "simslim")); err != nil {
		t.Fatal(err)
	}
	if r := f.test(); !r.OK || r.SimulatorSlim.State != model.SimulatorStock || !hinted(r, "Ask the user") || !hinted(r, "brew install mobai-app/tap/simslim") {
		t.Errorf("%+v, hints %q", r.SimulatorSlim, r.Hints)
	}
	f.env.Settings.CI = true
	if r := f.test(); !r.OK || hinted(r, "Ask the user") {
		t.Errorf("a CI job cannot ask: %q", r.Hints)
	}
	f.env.Settings.CI, f.env.Settings.SlimSimulators = false, false
	if r := f.test(); !r.OK || r.SimulatorSlim != nil || len(r.Hints) > 0 {
		t.Errorf("slim = false still did something: %+v, hints %q", r.SimulatorSlim, r.Hints)
	}
}

func TestSlimOnlyBeforeASimulatorIsUsed(t *testing.T) {
	f := slimFixture(t, "exit 0", "Shutdown", "")
	for _, req := range []RunRequest{
		{Action: "build", TargetRequest: TargetRequest{Platform: config.PlatformIOSSimulator}},
		{Action: "build-for-testing", TargetRequest: TargetRequest{Platform: config.PlatformIOSSimulator}},
		{Action: "test", TargetRequest: TargetRequest{Platform: config.PlatformIOSSimulator}, DryRun: true},
		{Action: "test", TargetRequest: TargetRequest{Platform: config.PlatformMacOS}},
	} {
		if r := f.run(req); !r.OK || r.SimulatorSlim != nil {
			t.Errorf("%s: ok=%v %+v", req.Action, r.OK, r.SimulatorSlim)
		}
	}
	if calls := f.calls("simslim "); len(calls) > 0 {
		t.Errorf("calls %q", calls)
	}
}

func TestRunSlimsBeforeTheLaunch(t *testing.T) {
	f := slimFixture(t, "exit 0", "Shutdown", "")
	app := filepath.Join(f.tmp, "App.app")
	write(t, filepath.Join(app, "x"), "")
	var before int
	r := f.run(RunRequest{
		Action: "run", TargetRequest: TargetRequest{Platform: config.PlatformIOSSimulator}, AppPath: app,
		Launcher: func(context.Context, LaunchRequest) (*model.RunInfo, error) {
			before = len(f.calls("simslim on SIM-1"))
			return &model.RunInfo{}, nil
		},
	})
	if !r.OK || before != 1 || r.SimulatorSlim.State != model.SimulatorSlim {
		t.Errorf("ok=%v, slimmed %d times before the launch, %+v", r.OK, before, r.SimulatorSlim)
	}
}

func TestFailedTestNamesTheDisabledServices(t *testing.T) {
	f := slimFixture(t, "exit 65", "Shutdown", "")
	r := f.test()
	wantError(t, r, model.CodeTestFailed, 65)
	if !slices.ContainsFunc(r.NextSteps, func(s string) bool {
		return strings.Contains(s, "(widgets, store)") && strings.Contains(s, "[simulator]")
	}) {
		t.Errorf("next steps %q", r.NextSteps)
	}
}

// A running stock simulator is never restarted, so a failure must not leave one behind.
func TestFailedSlimStopsTheSimulator(t *testing.T) {
	for _, step := range []string{"boot", "status", "on"} {
		f := slimFixture(t, "exit 0", "Shutdown", "")
		t.Setenv("SIMSLIM_FAILS", step)
		if r := f.test(); !r.OK || !hinted(r, "it broke") || len(f.calls("simctl simctl shutdown SIM-1")) != 1 {
			t.Errorf("%s: ok=%v hints=%q calls=%q", step, r.OK, r.Hints, f.calls("sim"))
		}
	}
	f := slimFixture(t, "exit 0", "Booted", "")
	t.Setenv("SIMSLIM_FAILS", "status")
	if r := f.test(); !r.OK || len(f.calls("simctl simctl shutdown")) != 0 {
		t.Errorf("stopped a simulator that somebody else started: %q", f.calls("sim"))
	}
}

func TestSlimObeysTheTimeLimit(t *testing.T) {
	f := slimFixture(t, "exit 0", "Shutdown", "")
	t.Setenv("SIMSLIM_HANGS", "on")
	start := time.Now()
	r := f.run(RunRequest{Action: "test", TargetRequest: TargetRequest{Platform: config.PlatformIOSSimulator}, Timeout: 2 * time.Second, TimeoutSet: true})
	if r.OK || r.ErrorCode != model.CodeTimeout || time.Since(start) > 10*time.Second || len(f.calls("simctl simctl shutdown SIM-1")) != 1 {
		t.Errorf("%s after %v, calls %q", r.ErrorCode, time.Since(start), f.calls("sim"))
	}
}

// Two runs with different cache folders share the simulators of the Mac.
func TestSlimWaitsForAnotherRun(t *testing.T) {
	f := slimFixture(t, "exit 0", "Shutdown", "")
	lock, err := cache.LockSimulator(context.Background(), f.env.Settings.SlotsDir, "SIM-1")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	helper := exec.Command(os.Args[0], "-test.run=TestLockHelper")
	helper.Env = append(os.Environ(), "LOCK_DIR="+f.env.Settings.SlotsDir)
	if out, err := helper.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

// TestLockHelper is the other process: a file lock does not stop its own process.
func TestLockHelper(t *testing.T) {
	dir := os.Getenv("LOCK_DIR")
	if dir == "" {
		t.Skip("only runs as a child process")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	start := time.Now()
	if _, err := cache.LockSimulator(ctx, dir, "SIM-1"); err == nil || time.Since(start) < time.Second {
		t.Fatalf("got the lock or gave up early: %v after %v", err, time.Since(start))
	}
}
