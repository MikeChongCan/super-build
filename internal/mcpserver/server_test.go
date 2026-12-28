package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sys/unix"

	"github.com/MikeChongCan/super-build/internal/cli"
	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/proc"
	"github.com/MikeChongCan/super-build/internal/version"
)

var realCLI string

func TestMain(m *testing.M) {
	os.Exit(func() int {
		dir, err := os.MkdirTemp("", "super-build-test-bin-")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer os.RemoveAll(dir)
		// Never the slots of this Mac: a test that fails would block its real builds.
		if err := os.Setenv("SUPER_BUILD_SLOTS_DIR", filepath.Join(dir, "slots")); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		realCLI = filepath.Join(dir, "super-build")
		if out, err := exec.Command("go", "build", "-o", realCLI, "../../cmd/super-build").CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "build the CLI: %v\n%s", err, out)
			return 1
		}
		return m.Run()
	}())
}

func writeScript(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+text), 0o755); err != nil {
		t.Fatal(err)
	}
}

// fakeCLI is a child that answers by the name of the scheme.
func fakeCLI(t *testing.T) string {
	bin := filepath.Join(t.TempDir(), "super-build")
	writeScript(t, bin, `case "$*" in
*SLOW*) exec sleep 30 ;;
*PROGRESS*) sleep 0.4 ;;
*WAIT*) echo "super-build: waiting for a build slot: place 1" >&2; echo "other text" >&2; exec sleep 30 ;;
*CRASH*) echo "panic: broken" >&2; exit 3 ;;
*TURN_LIMIT*) echo '{"schema_version":1,"ok":false,"exit_code":76,"error_code":"turn_limit","message":"turn_limit: stopped after 30m0s. The command did not finish."}'; exit 76 ;;
*FAIL*) echo '{"schema_version":1,"ok":false,"exit_code":65,"error_code":"build_failed","message":"no","operation":"xcode_build"}'; exit 65 ;;
esac
echo '{"schema_version":1,"ok":true,"exit_code":0,"operation":"xcode_build"}'
`)
	return bin
}

type connection struct {
	t       *testing.T
	host    *Host
	session *mcp.ClientSession
	stop    func()
}

func connect(t *testing.T, opts Options, clientOpts *mcp.ClientOptions) *connection {
	t.Helper()
	host, err := NewHost(opts)
	if err != nil {
		t.Fatal(err)
	}
	serverEnd, clientEnd := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = host.Server().Run(ctx, serverEnd) }()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, clientOpts).Connect(ctx, clientEnd, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := &connection{t: t, host: host, session: session}
	c.stop = func() { _ = session.Close(); cancel(); host.Close(); <-done }
	t.Cleanup(c.stop)
	return c
}

// call runs a tool and decodes its JSON into `into`.
func (c *connection) call(name string, args any, into any) (isError bool) {
	c.t.Helper()
	res, err := c.session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		c.t.Fatalf("%s: %v", name, err)
	}
	if len(res.Content) != 1 {
		c.t.Fatalf("%s: %d content blocks", name, len(res.Content))
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if structured, _ := json.Marshal(res.StructuredContent); len(structured) < 3 {
		c.t.Errorf("%s has no structured content", name)
	}
	if err := json.Unmarshal([]byte(text), into); err != nil {
		c.t.Fatalf("%s: %v in %s", name, err, text)
	}
	return res.IsError
}

func scheme(name string) map[string]any { return map[string]any{"scheme": name} }

func TestToolList(t *testing.T) {
	c := connect(t, Options{ExecPath: fakeCLI(t)}, nil)
	list, err := c.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, tool := range list.Tools {
		got = append(got, tool.Name)
		if tool.Description == "" || tool.InputSchema == nil {
			t.Errorf("%s has no description or schema", tool.Name)
		}
	}
	slices.Sort(got)
	want := []string{
		"app_stop", "cache_clean", "cache_status", "doctor", "job_cancel", "job_start", "job_status", "spm_build", "spm_test",
		"targets_list", "xcode_app_path", "xcode_build", "xcode_build_for_testing", "xcode_clean", "xcode_run", "xcode_test",
		"xcode_test_without_building", "xtool_build",
	}
	if !slices.Equal(got, want) {
		t.Errorf("tools = %v", got)
	}
	if info := c.session.InitializeResult().ServerInfo; info.Name != "super-build" || info.Version != version.String() {
		t.Errorf("server info: %+v", info)
	}
}

// Every flag that a tool can send must be a flag of the CLI command. --help makes the CLI parse
// all flags and then stop.
func TestToolArgumentsAreCLIFlags(t *testing.T) {
	target := map[string]any{
		"repo_root": "/r", "scheme": "App", "project": "A.xcodeproj", "workspace": "A.xcworkspace", "platform": "macos",
		"configuration": "Debug", "arch": "arm64", "destination": "d", "device": "x", "skip_macro_validation": true,
		"skip_plugin_validation": true, "extra_args": []string{"-quiet"},
	}
	with := func(base map[string]any, more map[string]any) map[string]any {
		out := map[string]any{}
		for _, m := range []map[string]any{base, more} {
			for k, v := range m {
				out[k] = v
			}
		}
		return out
	}
	build := with(target, map[string]any{"dry_run": true, "cache_remarks": true, "timeout_sec": 5, "reason": "large test run"})
	test := with(build, map[string]any{"only_testing": []string{"A/B"}, "skip_testing": []string{"A/C"}})
	spm := map[string]any{
		"repo_root": "/r", "package": "P", "package_path": "p", "triple": "t", "build_system": "native", "jobs": 2,
		"dry_run": true, "extra_args": []string{"-v"}, "timeout_sec": 5, "reason": "large test run",
	}
	args := map[string]map[string]any{
		"xcode_build": build, "xcode_clean": build, "xcode_test": test, "xcode_build_for_testing": test,
		"xcode_test_without_building": test, "xcode_app_path": target,
		"xcode_run": with(build, map[string]any{
			"app_path": "/a", "args": []string{"--x"}, "env": map[string]string{"B": "2", "A": "1"}, "log_duration_sec": 0,
			"launch_timeout_sec": 5, "log_predicate": "p", "stop_after": true,
		}),
		"spm_build": with(spm, map[string]any{"target": "T"}),
		"spm_test":  with(spm, map[string]any{"filter": "F", "skip": "S"}),
		"xtool_build": {
			"repo_root": "/r", "package": "P", "package_path": "p", "configuration": "release", "triple": "t", "ipa": true, "sign": true,
			"dry_run": true, "extra_args": []string{"-v"}, "timeout_sec": 5, "reason": "large test run",
		},
		"targets_list": {"repo_root": "/r"}, "doctor": {"repo_root": "/r"}, "cache_status": {},
		"app_stop":    {"pid": 1, "bundle_id": "com.example.App"},
		"cache_clean": {"dry_run": true, "min_free_gb": 0, "max_total_gb": 1, "max_idle_days": 2, "cas_max_gb": 3, "host_tools_max_gb": 4},
	}
	for _, tool := range childTools {
		raw, err := json.Marshal(args[tool.name])
		if err != nil || args[tool.name] == nil {
			t.Fatalf("no arguments for %s", tool.name)
		}
		argv, err := tool.parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		words := len(argv)
		if i := slices.Index(argv, "--"); i >= 0 {
			words = i
		}
		for _, a := range argv[:words] {
			if strings.HasSuffix(a, "=") {
				t.Errorf("%s: empty value in %q", tool.name, argv)
			}
		}
		var out strings.Builder
		line := slices.Insert(slices.Clone(argv), words, "--help")
		if code := cli.Execute(context.Background(), line, &out, io.Discard, cli.Options{}); code != 0 {
			t.Errorf("%s: the CLI refuses %q: %s", tool.name, argv, out.String())
		}
		if _, hasReason := args[tool.name]["reason"]; hasReason && !slices.Contains(argv, "--reason=large test run") {
			t.Errorf("%s did not pass reason: %q", tool.name, argv)
		}
		if want := min(len(args[tool.name]), 1); words < 2+want {
			t.Errorf("%s: %q", tool.name, argv)
		}
	}
	runArgs, _ := childTools[6].parse([]byte(`{"log_duration_sec":0,"env":{"B":"2","A":"1"}}`))
	if got := strings.Join(runArgs, " "); got != "xcode run --format=json --log-seconds=0 --env=A=1 --env=B=2" {
		t.Errorf("xcode_run: %s", got)
	}
}

// False is a choice of the caller, and it must not look like "not given".
func TestFalseIsPassedOn(t *testing.T) {
	argv, err := childTools[0].parse([]byte(`{"skip_macro_validation":false,"skip_plugin_validation":true,"cache_remarks":false}`))
	if got := strings.Join(argv, " "); err != nil || got != "xcode build --format=json --skip-macro-validation=false --skip-plugin-validation=true --cache-remarks=false" {
		t.Errorf("%s, %v", got, err)
	}
}

// The child needs time to stop its build. Everybody who cancels must wait for it.
func TestEveryCancelWaits(t *testing.T) {
	for name, second := range map[string]func(jm *JobManager, id string){
		"second cancel": func(jm *JobManager, id string) { jm.Cancel(id) },
		"shutdown":      func(jm *JobManager, _ string) { jm.CancelAll() },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "child")
			writeScript(t, bin, `trap 'touch "$1/stopping"; sleep 0.7; exit 1' TERM
touch "$1/ready"
while :; do sleep 0.02; done
`)
			waitFor := func(file string) {
				for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
					if _, err := os.Stat(filepath.Join(dir, file)); err == nil {
						return
					}
				}
				t.Fatalf("no %s", file)
			}
			jm := NewJobManager()
			job, err := jm.Start("xcode_build", bin, []string{dir}, nil)
			if err != nil {
				t.Fatal(err)
			}
			waitFor("ready")
			first := make(chan struct{})
			go func() { defer close(first); jm.Cancel(job.JobID) }()
			waitFor("stopping")
			if now, _ := jm.Status(job.JobID); now.State != "cancelling" || now.Result != nil || now.FinishedAt != "" {
				t.Errorf("while the child stops: %+v", now)
			}
			second(jm, job.JobID)
			if now, _ := jm.Status(job.JobID); now.FinishedAt == "" || now.State != model.JobCancelled || now.Result == nil {
				t.Errorf("the child still runs: %+v", now)
			}
			<-first
		})
	}
	jm := NewJobManager()
	jm.CancelAll()
	if job, err := jm.Start("xcode_build", "/usr/bin/true", nil, nil); err == nil {
		t.Errorf("a job started after the shutdown: %+v", job)
	}
}

func TestJobArgumentsAreStrict(t *testing.T) {
	c := connect(t, Options{ExecPath: fakeCLI(t)}, nil)
	for _, in := range []jobStartInput{
		{Tool: "spm_test", Args: map[string]any{"target": "X"}}, // only spm_build has it
		{Tool: "xcode_build", Args: map[string]any{"schema": "App"}},
		{Tool: "doctor"}, // fast, so not a job
		{Tool: "rm"},
	} {
		var r model.Result
		if !c.call("job_start", in, &r) || r.ErrorCode != model.CodeUsage || r.ExitCode != model.ExitUsage || len(r.NextSteps) == 0 {
			t.Errorf("%+v: %+v", in, r)
		}
	}
	var r model.Result
	if !c.call("job_status", jobIDInput{"job-none"}, &r) || r.ErrorCode != model.CodeJobNotFound {
		t.Errorf("%+v", r)
	}
}

func TestSyncCalls(t *testing.T) {
	var progress atomic.Int32
	c := connect(t, Options{ExecPath: fakeCLI(t), ProgressInterval: 50 * time.Millisecond}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(context.Context, *mcp.ProgressNotificationClientRequest) { progress.Add(1) },
	})
	var r model.Result
	if c.call("xcode_build", scheme("App"), &r) || !r.OK {
		t.Errorf("success: %+v", r)
	}
	if !c.call("xcode_build", scheme("FAIL"), &r) || r.ErrorCode != model.CodeBuildFailed || r.ExitCode != 65 {
		t.Errorf("failure: %+v", r)
	}
	r = model.Result{}
	if !c.call("xcode_build", scheme("CRASH"), &r) || r.ErrorCode != model.CodeChild || r.ExitCode != 3 || !strings.Contains(r.Message, "panic: broken") {
		t.Errorf("crash: %+v", r)
	}
	params := &mcp.CallToolParams{Name: "xcode_build", Arguments: scheme("PROGRESS")}
	params.SetProgressToken("token")
	if _, err := c.session.CallTool(context.Background(), params); err != nil || progress.Load() == 0 {
		t.Errorf("%d progress messages, %v", progress.Load(), err)
	}
}

func TestJobs(t *testing.T) {
	c := connect(t, Options{ExecPath: fakeCLI(t)}, nil)
	for name, want := range map[string]model.JobState{"App": model.JobCompleted, "FAIL": model.JobFailed} {
		var job model.JobSnapshot
		c.call("job_start", jobStartInput{Tool: "xcode_build", Args: scheme(name)}, &job)
		for deadline := time.Now().Add(10 * time.Second); (job.State == model.JobRunning || job.State == "") && time.Now().Before(deadline); {
			time.Sleep(20 * time.Millisecond)
			c.call("job_status", jobIDInput{job.JobID}, &job)
		}
		if job.State != want || job.Result == nil || job.Result.OK != (want == model.JobCompleted) {
			t.Errorf("%s: %+v", name, job)
		}
	}
	var job model.JobSnapshot
	c.call("job_start", jobStartInput{Tool: "xcode_build", Args: scheme("SLOW")}, &job)
	if c.call("job_cancel", jobIDInput{job.JobID}, &job) || job.State != model.JobCancelled {
		t.Errorf("cancel: %+v", job)
	}
}

func TestTurnLimitResultIsPreserved(t *testing.T) {
	c := connect(t, Options{ExecPath: fakeCLI(t)}, nil)
	var r model.Result
	if !c.call("xcode_build", scheme("TURN_LIMIT"), &r) || r.ErrorCode != model.CodeTurnLimit || r.ExitCode != model.ExitTurnLimit {
		t.Errorf("sync result: %+v", r)
	}

	var job model.JobSnapshot
	c.call("job_start", jobStartInput{Tool: "xcode_build", Args: scheme("TURN_LIMIT")}, &job)
	for deadline := time.Now().Add(10 * time.Second); (job.State == model.JobRunning || job.State == "") && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
		c.call("job_status", jobIDInput{job.JobID}, &job)
	}
	if job.State != model.JobFailed || job.Result == nil || job.Result.ErrorCode != model.CodeTurnLimit || job.Result.ExitCode != model.ExitTurnLimit {
		t.Errorf("job result: %+v", job)
	}
}

// After an upgrade the new binary can have other flags or another result format than this server.
func TestChangedBinary(t *testing.T) {
	bin := fakeCLI(t)
	c := connect(t, Options{ExecPath: bin}, nil)
	var r model.Result
	if c.call("xcode_build", scheme("App"), &r) {
		t.Fatalf("before the change: %+v", r)
	}
	refused := func(when string) {
		t.Helper()
		for tool, args := range map[string]any{"xcode_build": scheme("App"), "job_start": jobStartInput{Tool: "xcode_build", Args: scheme("App")}} {
			r := model.Result{}
			if !c.call(tool, args, &r) || r.ErrorCode != model.CodeBinaryChanged || len(r.NextSteps) == 0 {
				t.Errorf("%s, %s: %+v", when, tool, r)
			}
		}
	}
	data, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin+".new", data, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(bin+".new", bin); err != nil {
		t.Fatal(err)
	}
	refused("replaced")
	if err := os.Remove(bin); err != nil {
		t.Fatal(err)
	}
	refused("removed")
}

func TestStdioHasOnlyTheProtocolOnStdout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).
		Connect(ctx, &mcp.CommandTransport{Command: exec.Command(realCLI, "mcp")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if tools, err := session.ListTools(ctx, nil); err != nil || len(tools.Tools) != 18 {
		t.Errorf("%+v, %v", tools, err)
	}
}

// slowBuild is a repository with a fake xcodebuild. It starts a second process, and both ignore
// SIGTERM, so the CLI needs SIGKILL to stop them.
type slowBuild struct {
	t         *testing.T
	repo, tmp string
	env       []string
}

// It ends by itself when the folder of the test is gone, so a failed test leaves no process behind.
func newSlowBuild(t *testing.T) *slowBuild {
	tmp := t.TempDir()
	b := &slowBuild{t: t, tmp: tmp, repo: filepath.Join(tmp, "repo")}
	dev := filepath.Join(tmp, "Xcode.app", "Contents", "Developer")
	writeScript(t, filepath.Join(dev, "usr", "bin", "xcodebuild"), `case "$*" in *-resolvePackageDependencies*) exit 0 ;; esac
trap '' TERM
sh -c 'trap "" TERM; exec >/dev/null 2>&1; echo $$ > "$1"; while [ -d "$PIDS" ]; do sleep 0.2; done' _ "$PIDS/child" &
echo $$ > "$PIDS/xcodebuild"
while [ -d "$PIDS" ]; do sleep 0.2; done
`)
	for path, text := range map[string]string{
		".git": "gitdir: elsewhere", "App.xcodeproj/project.pbxproj": "{ objects = {}; }",
		"App.xcodeproj/xcshareddata/xcschemes/App.xcscheme": "<Scheme/>",
	} {
		writeScript(t, filepath.Join(b.repo, path), text)
	}
	b.env = append(os.Environ(), "DEVELOPER_DIR="+dev, "PIDS="+tmp, "SUPER_BUILD_CACHE_ROOT="+filepath.Join(tmp, "cache"),
		"XDG_CONFIG_HOME="+tmp, "SUPER_BUILD_SLOTS_DIR="+filepath.Join(tmp, "slots"), "SUPER_BUILD_AUTOCLEAN=false", "SUPER_BUILD_KILL_GRACE_MS=300")
	return b
}

func (b *slowBuild) args() map[string]any {
	return map[string]any{"repo_root": b.repo, "platform": "macos"}
}

// wait returns the process ids when both processes run.
func (b *slowBuild) wait() (pids []int) {
	b.t.Helper()
	for _, name := range []string{"xcodebuild", "child"} {
		pid := 0
		for deadline := time.Now().Add(15 * time.Second); pid == 0; time.Sleep(20 * time.Millisecond) {
			data, _ := os.ReadFile(filepath.Join(b.tmp, name))
			pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
			if time.Now().After(deadline) {
				b.t.Fatalf("%s did not start", name)
			}
		}
		pids = append(pids, pid)
	}
	return pids
}

// locked reports whether another process holds the lock on DerivedData.
func (b *slowBuild) locked() bool {
	files, _ := filepath.Glob(filepath.Join(b.tmp, "cache", "locks", "dd-wt-*.lock"))
	if len(files) != 1 {
		b.t.Errorf("lock files: %v", files)
		return false
	}
	f, err := os.OpenFile(files[0], os.O_RDWR, 0)
	if err != nil {
		b.t.Error(err)
		return false
	}
	defer f.Close()
	lock := unix.Flock_t{Type: unix.F_WRLCK}
	if err := unix.FcntlFlock(f.Fd(), unix.F_GETLK, &lock); err != nil {
		b.t.Error(err)
	}
	return lock.Type != unix.F_UNLCK
}

// A cancelled build must stop all its processes before it releases the worktree. So the server
// sends only SIGTERM to the CLI and waits.
func TestCancelStopsTheBuildBeforeItReleasesTheLock(t *testing.T) {
	for name, cancelBuild := range map[string]func(c *connection, b *slowBuild, started chan<- struct{}) (*model.Result, syscall.Signal){
		"job_cancel": func(c *connection, b *slowBuild, started chan<- struct{}) (*model.Result, syscall.Signal) {
			var job model.JobSnapshot
			c.call("job_start", jobStartInput{Tool: "xcode_build", Args: b.args()}, &job)
			b.wait()
			close(started)
			c.call("job_cancel", jobIDInput{job.JobID}, &job)
			m := c.host.jobs.jobs[job.JobID]
			return job.Result, m.childSignal
		},
		"cancelled call": func(c *connection, b *slowBuild, started chan<- struct{}) (*model.Result, syscall.Signal) {
			ctx, cancel := context.WithCancel(context.Background())
			go func() { b.wait(); close(started); cancel() }()
			_, _ = c.session.CallTool(ctx, &mcp.CallToolParams{Name: "xcode_build", Arguments: b.args()})
			c.host.waitForSyncIdle()
			return c.host.lastSyncResult, c.host.lastSyncSignal
		},
		"server stops": func(c *connection, b *slowBuild, started chan<- struct{}) (*model.Result, syscall.Signal) {
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = c.session.CallTool(context.Background(), &mcp.CallToolParams{Name: "xcode_build", Arguments: b.args()})
			}()
			b.wait()
			close(started)
			c.host.Close()
			<-done
			return c.host.lastSyncResult, c.host.lastSyncSignal
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newSlowBuild(t)
			c := connect(t, Options{ExecPath: realCLI, ChildEnv: b.env}, nil)
			started, stopWatch, watched := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var early atomic.Bool
			go func() {
				defer close(watched)
				<-started
				pids := b.wait()
				alive := func() bool { return proc.PIDAlive(pids[0]) || proc.PIDAlive(pids[1]) }
				for {
					// The order matters: processes that live after the lock was free are the error.
					if !b.locked() && alive() {
						early.Store(true)
					}
					select {
					case <-stopWatch:
						return
					case <-time.After(10 * time.Millisecond):
					}
				}
			}()
			result, signal := cancelBuild(c, b, started)
			close(stopWatch)
			<-watched
			if early.Load() {
				t.Error("the worktree was free while the build still ran")
			}
			for _, pid := range b.wait() {
				if proc.PIDAlive(pid) {
					t.Errorf("process %d still runs", pid)
				}
			}
			if b.locked() {
				t.Error("the worktree is still locked")
			}
			if signal != 0 || result == nil || result.ErrorCode != model.CodeCancelled {
				t.Errorf("the CLI must end on its own: signal %v, result %+v", signal, result)
			}
		})
	}
}

func TestJobSaysThatItWaits(t *testing.T) {
	c := connect(t, Options{ExecPath: fakeCLI(t)}, nil)
	var job model.JobSnapshot
	c.call("job_start", map[string]any{"tool": "xcode_build", "args": scheme("WAIT")}, &job)
	for deadline := time.Now().Add(20 * time.Second); job.Progress == "" && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		c.call("job_status", map[string]any{"job_id": job.JobID}, &job)
	}
	if job.State != model.JobRunning || job.Progress != "waiting for a build slot: place 1" {
		t.Errorf("%+v", job)
	}
	id := job.JobID
	job = model.JobSnapshot{}
	c.call("job_cancel", map[string]any{"job_id": id}, &job)
	if job.State != model.JobCancelled || job.Progress != "" {
		t.Errorf("after the end: %+v", job)
	}
}
