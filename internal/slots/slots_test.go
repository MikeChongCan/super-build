package slots

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/paths"
)

// The tests run the real CLI, because the locks belong to processes. Only `xcrun` or, on Linux, `swift` is a script.
var cli string

func TestMain(m *testing.M) {
	os.Exit(func() int {
		dir, err := os.MkdirTemp("", "super-build-slots-")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer os.RemoveAll(dir)
		cli = filepath.Join(dir, "super-build")
		if out, err := exec.Command("go", "build", "-o", cli, "../../cmd/super-build").CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "build the CLI: %v\n%s", err, out)
			return 1
		}
		return m.Run()
	}())
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
}

// mac is one user with one line for builds.
type mac struct {
	t    *testing.T
	tmp  string
	dir  string
	vars []string
}

func newMac(t *testing.T) *mac {
	t.Helper()
	t.Parallel()
	m := &mac{t: t, tmp: paths.AbsReal(t.TempDir())}
	m.dir = filepath.Join(m.tmp, "slots")
	write(t, filepath.Join(m.tmp, "dev", "usr", "bin", "xcodebuild"), "")
	// A build writes its pid, and ends when its project has the file "go", or when the test is over.
	write(t, filepath.Join(m.tmp, "bin", "xcrun"), `#!/bin/sh
name=$(basename "$PWD")
echo "$name" >> "$TMP_ROOT/order"
[ ! -f before ] || . ./before
echo $$ > pid.new && mv pid.new pid
while [ ! -e go ] && [ -d "$TMP_ROOT" ]; do sleep 0.05; done
`)
	write(t, filepath.Join(m.tmp, "bin", "swift"), "#!/bin/sh\nexec xcrun swift \"$@\"\n")
	m.vars = []string{
		"HOME=" + m.tmp, "PATH=" + filepath.Join(m.tmp, "bin") + ":/usr/bin:/bin", "TMP_ROOT=" + m.tmp, "CLI=" + cli,
		"DEVELOPER_DIR=" + filepath.Join(m.tmp, "dev"), "SUPER_BUILD_SLOTS_DIR=" + m.dir, "SUPER_BUILD_MAX_PARALLEL=1",
		"SUPER_BUILD_KILL_GRACE_MS=500",
	}
	return m
}

func (m *mac) path(name, file string) string { return filepath.Join(m.tmp, name, file) }

// let ends the build of a project, also before it starts.
func (m *mac) let(name string) { write(m.t, m.path(name, "go"), "") }

type output struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}

type build struct {
	m              *mac
	name           string
	cmd            *exec.Cmd
	stdout, stderr output
}

// start runs `spm build` in the project name. Words with "=" are variables, the others are flags.
func (m *mac) start(name string, words ...string) *build {
	m.t.Helper()
	write(m.t, m.path(name, "Package.swift"), "")
	if _, err := os.Stat(m.path(name, ".git")); os.IsNotExist(err) {
		write(m.t, m.path(name, ".git"), "")
	}
	b := &build{m: m, name: name, cmd: exec.Command(cli, "spm", "build", "--json")}
	b.cmd.Dir, b.cmd.Env = filepath.Join(m.tmp, name), slices.Clone(m.vars)
	for _, w := range words {
		if strings.HasPrefix(w, "-") {
			b.cmd.Args = append(b.cmd.Args, w)
		} else {
			b.cmd.Env = append(b.cmd.Env, w)
		}
	}
	b.cmd.Stdout, b.cmd.Stderr = &b.stdout, &b.stderr
	b.cmd.WaitDelay = time.Second // a build that lives on keeps the pipes
	if err := b.cmd.Start(); err != nil {
		m.t.Fatal(err)
	}
	m.t.Cleanup(func() {
		_ = b.cmd.Process.Kill()
		m.let(name) // the build may live on
	})
	return b
}

func (m *mac) until(what string, f func() bool) {
	m.t.Helper()
	for deadline := time.Now().Add(40 * time.Second); !f(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			order, _ := os.ReadFile(filepath.Join(m.tmp, "order"))
			m.t.Fatalf("never happened: %s; order %q, status %+v", what, order, m.status())
		}
	}
}

// builds waits until the build itself runs, and returns its pid.
func (b *build) builds() (pid int) {
	b.m.t.Helper()
	b.m.until(b.name+" builds", func() bool {
		data, _ := os.ReadFile(b.m.path(b.name, "pid"))
		_, err := fmt.Sscan(string(data), &pid)
		return err == nil
	})
	return pid
}

func (b *build) waits() {
	b.m.t.Helper()
	b.m.until(b.name+" waits", func() bool { return strings.Contains(b.stderr.String(), "waiting for a build slot") })
}

func (b *build) kill() {
	b.m.t.Helper()
	if err := b.cmd.Process.Kill(); err != nil {
		b.m.t.Fatal(err)
	}
	_ = b.cmd.Wait()
}

func (b *build) result() *model.Result {
	b.m.t.Helper()
	_ = b.cmd.Wait()
	var r model.Result
	if err := json.Unmarshal([]byte(b.stdout.String()), &r); err != nil {
		b.m.t.Fatalf("%s: %v in %q, stderr %s", b.name, err, b.stdout.String(), b.stderr.String())
	}
	return &r
}

func (b *build) succeeds() *model.Result {
	b.m.t.Helper()
	r := b.result()
	if !r.OK {
		b.m.t.Errorf("%s: %+v\n%s", b.name, r, b.stderr.String())
	}
	return r
}

func (m *mac) status() *model.SlotsReport {
	m.t.Helper()
	cmd := exec.Command(cli, "doctor", "--json")
	cmd.Dir, cmd.Env = m.tmp, m.vars
	out, _ := cmd.Output()
	var r model.Result
	if err := json.Unmarshal(out, &r); err != nil || r.Doctor == nil || r.Doctor.Slots == nil {
		m.t.Fatalf("doctor: %v in %s", err, out)
	}
	return r.Doctor.Slots
}

func (m *mac) order() string {
	data, _ := os.ReadFile(filepath.Join(m.tmp, "order"))
	return strings.Join(strings.Fields(string(data)), " ")
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func TestSecondBuildWaits(t *testing.T) {
	m := newMac(t)
	a := m.start("a")
	pid := a.builds()
	b := m.start("b", "SUPER_BUILD_CACHE_ROOT="+filepath.Join(m.tmp, "other-cache"), "--timeout=90m", "--reason=  full\nrun  ")
	b.waits()
	if s := b.stderr.String(); !strings.Contains(s, "place 1 of 1 in line") || !strings.Contains(s, "running: spm build in a since ") {
		t.Errorf("stderr: %s", s)
	}
	s := m.status()
	if s.Limit != 1 || len(s.Running) != 1 || len(s.Waiting) != 1 || s.Running[0].Project != "a" || s.Running[0].PID != a.cmd.Process.Pid ||
		s.Waiting[0].Project != "b" || s.Waiting[0].PID != b.cmd.Process.Pid || s.Waiting[0].Command != "spm build" ||
		s.Waiting[0].LimitSec != 5400 || s.Waiting[0].Reason != "full run" {
		t.Errorf("status: %+v", s)
	}
	m.let("b")
	if !alive(pid) || m.order() != "a" {
		t.Errorf("b did not wait: %s", m.order())
	}
	m.let("a")
	if r := a.succeeds(); r.Timing.WaitedMS != 0 || a.stderr.String() == "" || strings.Contains(a.stderr.String(), "slot") {
		t.Errorf("a did not wait: %+v, %s", r.Timing, a.stderr.String())
	}
	if r := b.succeeds(); r.Timing.WaitedMS <= 0 || r.Timing.WaitedMS > r.Timing.DurationMS || !strings.Contains(b.stderr.String(), "got a build slot after") {
		t.Errorf("b: %+v, %s", r.Timing, b.stderr.String())
	}
	if s := m.status(); len(s.Running)+len(s.Waiting) != 0 {
		t.Errorf("after the builds: %+v", s)
	}
}

func TestLimitOfTwo(t *testing.T) {
	m := newMac(t)
	m.vars = append(m.vars, "SUPER_BUILD_MAX_PARALLEL=2")
	a, b := m.start("a"), m.start("b")
	a.builds()
	b.builds()
	c := m.start("c")
	c.waits()
	m.start("d", "SUPER_BUILD_MAX_PARALLEL=0").builds() // no limit
	m.let("b")
	c.builds()
}

// The slot belongs to the build and not to super-build, and not to the helpers of the build.
// The owner changes max_parallel while builds wait.
func TestLimitChanges(t *testing.T) {
	m := newMac(t)
	m.vars = slices.DeleteFunc(m.vars, func(v string) bool { return strings.HasPrefix(v, "SUPER_BUILD_MAX_PARALLEL=") })
	home := filepath.Join(m.tmp, "home")
	m.vars = append(m.vars, "HOME="+home, "XDG_CONFIG_HOME=")
	limit := func(text string) { write(t, filepath.Join(home, ".config", "super-build", "config.toml"), text) }
	limit("[builds]\nmax_parallel = 1\n")
	m.start("a").builds()
	b, c, d := m.start("b"), m.start("c"), m.start("d")
	for _, w := range []*build{b, c, d} {
		w.waits()
	}
	limit("[builds\n") // somebody is editing the file
	time.Sleep(3 * pollInterval)
	if order, _ := os.ReadFile(filepath.Join(m.tmp, "order")); string(order) != "a\n" {
		t.Errorf("a build started with an invalid config: %q", order)
	}
	limit("[builds]\nmax_parallel = 2\n")
	m.until("two builds run", func() bool { s := m.status(); return len(s.Running) == 2 && len(s.Waiting) == 2 })
	timed := m.slotCommand([]string{"--timeout=5s", "--wait-timeout=10s"}, "timed", "echo started")
	timed.waits()
	limit("[builds]\nmax_parallel = 0\n")
	if err := timed.cmd.Wait(); err != nil || timed.stdout.String() != "started\n" {
		t.Fatalf("disabled limit: %v, stdout %q, stderr %q", err, timed.stdout.String(), timed.stderr.String())
	}
	for _, w := range []*build{b, c, d} {
		w.builds()
		m.let(w.name)
		w.succeeds()
	}
}

func TestKilledHolder(t *testing.T) {
	m := newMac(t)
	write(t, m.path("a", "before"), "sleep 60 & echo $! > helper\n") // it has all open files of the build
	a := m.start("a")
	pid := a.builds()
	b := m.start("b")
	b.waits()
	a.kill()
	time.Sleep(3 * pollInterval)
	if s := m.status(); !alive(pid) || m.order() != "a" || len(s.Running) != 1 || s.Running[0].PID != pid || s.Running[0].Project != "a" {
		t.Fatalf("the build of the killed super-build has no slot: alive %v, order %s, %+v", alive(pid), m.order(), s)
	}
	m.let("a")
	b.builds()
	var helper int
	data, _ := os.ReadFile(m.path("a", "helper"))
	if _, err := fmt.Sscan(string(data), &helper); err != nil || !alive(helper) {
		t.Errorf("the helper %d does not run, so this test proves nothing: %v", helper, err)
	}
	_ = syscall.Kill(helper, syscall.SIGKILL)
	m.let("b")
	b.succeeds()
}

func TestKilledBuildAndHolder(t *testing.T) {
	m := newMac(t)
	a := m.start("a")
	pid := a.builds()
	b := m.start("b")
	b.waits()
	a.kill()
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	b.builds()
}

func TestKilledWaiter(t *testing.T) {
	m := newMac(t)
	a := m.start("a")
	a.builds()
	b := m.start("b")
	b.waits()
	c := m.start("c")
	c.waits()
	if s := c.stderr.String(); !strings.Contains(s, "place 2 of 2") {
		t.Errorf("c: %s", s)
	}
	b.kill()
	if s := m.status(); len(s.Waiting) != 1 || s.Waiting[0].Project != "c" {
		t.Errorf("status: %+v", s)
	}
	m.let("a")
	c.builds()
	if m.order() != "a c" {
		t.Errorf("order: %s", m.order())
	}
}

func TestCIFirst(t *testing.T) {
	m := newMac(t)
	m.start("a").builds()
	var all []*build
	for _, name := range []string{"b", "c"} {
		m.let(name)
		b := m.start(name)
		b.waits()
		all = append(all, b)
	}
	m.let("ci")
	ci := m.start("ci", "GITLAB_CI=true")
	ci.waits()
	if s := m.status(); len(s.Waiting) != 3 || s.Waiting[0].Project != "ci" || !s.Waiting[0].CI || s.Waiting[1].CI {
		t.Errorf("status: %+v", s)
	}
	m.let("a")
	for _, b := range append(all, ci) {
		b.succeeds()
	}
	if m.order() != "a ci b c" {
		t.Errorf("order: %s", m.order())
	}
}

func TestOrder(t *testing.T) {
	at := func(minute int, headStart time.Duration) record {
		return record{Since: time.Unix(0, 0).Add(time.Duration(minute) * time.Minute), CI: headStart > 0, HeadStart: headStart}
	}
	line := []record{at(61, time.Hour), at(3, 0), at(59, time.Hour), at(0, 0)}
	inOrder(line)
	// The build of minute 0 is behind the CI job of minute 59, but not behind the one of minute 61.
	if want := []record{at(59, time.Hour), at(0, 0), at(61, time.Hour), at(3, 0)}; !slices.Equal(line, want) {
		t.Errorf("%v", line)
	}
	old := at(9, 0) // a CI job of an old version does not say its head start
	old.CI = true
	line = []record{at(0, 0), old}
	if inOrder(line); line[0] != old {
		t.Errorf("CI job of an old version: %v", line)
	}
	old.Since = old.Since.Add(2 * time.Minute)
	line = []record{old, at(0, 0)}
	if inOrder(line); line[1] != old {
		t.Errorf("CI job of an old version after 11 minutes: %v", line)
	}
}

// Every process sorts the line itself. 0.5.1 and older give each CI job 10 minutes. In a line with
// both versions, at least one build must see itself at the front, or all of them wait forever.
func TestOrderWithOldVersions(t *testing.T) {
	// The rule of the old versions, written again here: it must not change with inOrder.
	oldOrder := func(line []record) {
		turn := func(r record) time.Time {
			if r.CI {
				return r.Since.Add(-10 * time.Minute)
			}
			return r.Since
		}
		slices.SortFunc(line, func(a, b record) int { return cmp.Or(turn(a).Compare(turn(b)), a.pid-b.pid) })
	}
	rnd := rand.New(rand.NewPCG(1, 2))
	for range 20000 {
		line, isOld := make([]record, 1+rnd.IntN(6)), map[int]bool{}
		for i := range line {
			r := record{Since: time.Unix(int64(rnd.IntN(7200)), 0), CI: rnd.IntN(2) == 0, pid: i + 1}
			if isOld[r.pid] = rnd.IntN(2) == 0; r.CI && !isOld[r.pid] {
				r.HeadStart = ciHeadStart
			}
			line[i] = r
		}
		oldView, newView := slices.Clone(line), slices.Clone(line)
		oldOrder(oldView)
		inOrder(newView)
		if !isOld[newView[0].pid] || isOld[oldView[0].pid] {
			continue
		}
		t.Fatalf("nobody goes: %+v, old %v", line, isOld)
	}
}

// A build in a build must not wait for its parent, also in another project.
func TestNestedBuild(t *testing.T) {
	m := newMac(t)
	write(t, m.path("inner", "Package.swift"), "")
	write(t, m.path("inner", ".git"), "")
	m.let("inner")
	write(t, m.path("a", "before"), `"$CLI" spm build --json --repo ../inner --wait-timeout 20s > inner.json 2> inner.log || exit 9`+"\n")
	a := m.start("a")
	a.builds()
	b := m.start("b")
	b.waits()
	m.let("a")
	a.succeeds()
	m.let("b")
	b.succeeds()
	if m.order() != "a inner b" {
		t.Errorf("order: %s", m.order())
	}
	// The variable alone gives no slot: the build that set it is gone.
	c := m.start("c")
	c.builds()
	m.start("d", "SUPER_BUILD_SLOT="+filepath.Join(m.tmp, "a")).waits()
}

// slot starts `super-build slot -- sh -c script` in the project name.
func (m *mac) slot(name, script string, vars ...string) *build {
	m.t.Helper()
	return m.slotCommand(nil, name, script, vars...)
}

func (m *mac) slotCommand(flags []string, name, script string, vars ...string) *build {
	m.t.Helper()
	write(m.t, m.path(name, ".git"), "")
	args := append([]string{"slot"}, flags...)
	b := &build{m: m, name: name, cmd: exec.Command(cli, append(args, "--", "sh", "-c", script)...)}
	b.cmd.Dir, b.cmd.Env = filepath.Join(m.tmp, name), append(slices.Clone(m.vars), vars...)
	b.cmd.Stdout, b.cmd.Stderr = &b.stdout, &b.stderr
	b.cmd.WaitDelay = time.Second
	if err := b.cmd.Start(); err != nil {
		m.t.Fatal(err)
	}
	m.t.Cleanup(func() {
		_ = b.cmd.Process.Kill()
		m.let(name)
	})
	return b
}

const untilGo = `echo $$ > pid.new && mv pid.new pid; while [ ! -e go ]; do sleep 0.05; done; `

func TestSlotCommand(t *testing.T) {
	m := newMac(t)
	write(t, m.path("inner", "Package.swift"), "")
	write(t, m.path("inner", ".git"), "")
	m.let("inner")
	// The script starts another program first: a process that ends must not free the slot of its parent.
	a := m.slot("a", `/bin/ls / >/dev/null; `+untilGo+`"$CLI" spm build --json --repo ../inner --wait-timeout 20s > inner.json 2> inner.log || exit 9; echo done; exit 7`)
	pid := a.builds()
	if pid != a.cmd.Process.Pid {
		t.Errorf("the command is pid %d and not %d: it did not replace super-build", pid, a.cmd.Process.Pid)
	}
	if s := m.status(); len(s.Running) != 1 || s.Running[0].PID != pid || s.Running[0].Command != "slot sh" {
		t.Errorf("status: %+v", s)
	}
	b := m.start("b")
	b.waits()
	c := m.slot("c", untilGo)
	c.waits()
	m.let("a")
	_ = a.cmd.Wait()
	if a.stdout.String() != "done\n" || a.cmd.ProcessState.ExitCode() != 7 {
		t.Errorf("exit %d, stdout %q, stderr %s", a.cmd.ProcessState.ExitCode(), a.stdout.String(), a.stderr.String())
	}
	b.builds()
	m.let("b")
	b.succeeds()
	c.builds()
	c.kill()
	m.until("the slot of a killed command is free", func() bool { return len(m.status().Running) == 0 })
	if m.order() != "inner b" {
		t.Errorf("order: %s", m.order())
	}
}

// Without a limit the command still runs. A slot inside a slot does not wait for itself.
func TestSlotCommandNestedAndUnlimited(t *testing.T) {
	m := newMac(t)
	for _, limit := range []string{"0", "1"} {
		b := m.slot("a", `"$CLI" slot --wait-timeout 5s -- echo nested`, "SUPER_BUILD_MAX_PARALLEL="+limit)
		if err := b.cmd.Wait(); err != nil || b.stdout.String() != "nested\n" {
			t.Errorf("limit %s: %v, stdout %q, stderr %s", limit, err, b.stdout.String(), b.stderr.String())
		}
	}
}

func TestTimeouts(t *testing.T) {
	m := newMac(t)
	m.start("a").builds()
	b := m.start("b", "--timeout=3s")
	b.waits()
	r := m.start("c", "--wait-timeout=1s").result()
	if r.ErrorCode != model.CodeSlotTimeout || r.ExitCode != model.ExitLockBusy || r.Timing.WaitedMS < 1000 || !strings.Contains(r.Message, "spm build in a") {
		t.Errorf("wait timeout: %+v", r)
	}
	time.Sleep(3 * time.Second)
	m.let("a")
	b.builds() // it waited longer than its --timeout
	if r := b.result(); r.ErrorCode != model.CodeTimeout || r.Timing.WaitedMS < 3000 {
		t.Errorf("the timeout does not count after the wait: %+v %+v", r, r.Timing)
	}
}

func TestCancelledWaiter(t *testing.T) {
	m := newMac(t)
	m.start("a").builds()
	b := m.start("b")
	b.waits()
	_ = b.cmd.Process.Signal(syscall.SIGTERM)
	if r := b.result(); r.ErrorCode != model.CodeCancelled || r.ExitCode != 130 {
		t.Errorf("%+v", r)
	}
}

func TestFolderCannotBeUsed(t *testing.T) {
	m := newMac(t)
	write(t, m.dir, "a file")
	m.let("a")
	a := m.start("a")
	a.succeeds()
	if s := a.stderr.String(); strings.Count(s, "warning: this build runs without a limit") != 1 {
		t.Errorf("stderr: %s", s)
	}
}

func TestReportsAgain(t *testing.T) {
	m := newMac(t)
	m.start("a").builds()
	defer func(d time.Duration) { reportInterval = d }(reportInterval)
	reportInterval = 600 * time.Millisecond
	var lines []string
	_, err := Acquire(context.Background(), Options{Dir: m.dir, Limits: Limits{Max: 1}, WaitLimit: 3 * time.Second, Say: func(format string, args ...any) {
		lines = append(lines, fmt.Sprintf(format, args...))
	}}, "spm build", "/x/b")
	var e *model.Error
	if !errors.As(err, &e) || e.Code != model.CodeSlotTimeout || len(lines) < 2 || !strings.Contains(lines[0], "waited 0s") {
		t.Errorf("%v, %q", err, lines)
	}
}

func TestAlone(t *testing.T) {
	m := newMac(t)
	m.vars = append(m.vars, "SUPER_BUILD_MAX_PARALLEL=3")
	a, b := m.start("a"), m.start("b")
	a.builds()
	b.builds()
	alone := m.start("alone", "--alone")
	alone.waits()
	c := m.start("c")
	c.waits() // one slot is free, but it is for the build that is first in line
	m.let("a")
	a.succeeds()
	time.Sleep(3 * pollInterval)
	if got := m.order(); got != "a b" && got != "b a" {
		t.Errorf("a build started before the one that wants to be alone: %q", got)
	}
	if s := m.status(); len(s.Running) != 1 || s.Running[0].Project != "b" || len(s.Waiting) != 2 || s.Waiting[0].Project != "alone" {
		t.Errorf("status while it waits: %+v", s)
	}
	m.let("b")
	b.succeeds()
	alone.builds()
	d := m.start("d")
	d.waits()
	time.Sleep(3 * pollInterval)
	if s := m.status(); len(s.Running) != 1 || s.Running[0].Project != "alone" || len(s.Waiting) != 2 {
		t.Errorf("status while it runs: %+v", s)
	}
	m.let("alone")
	if r := alone.succeeds(); r.Timing.WaitedMS == 0 {
		t.Error("waited_ms is 0")
	}
	c.builds()
	d.builds() // both at the same time: every slot is free again
	m.let("c")
	m.let("d")
	c.succeeds()
	d.succeeds()
}

// Without giving slots back, the first build and the CI job would wait for each other forever.
func TestTwoAlone(t *testing.T) {
	m := newMac(t)
	m.vars = append(m.vars, "SUPER_BUILD_MAX_PARALLEL=2")
	a := m.start("a")
	a.builds()
	local := m.start("local", "--alone")
	local.waits()
	ci := m.start("ci", "--alone", "CI=1")
	ci.waits()
	m.let("a")
	ci.builds()
	time.Sleep(3 * pollInterval)
	if got := m.order(); got != "a ci" {
		t.Errorf("order %q", got)
	}
	m.let("ci")
	local.builds()
	m.let("local")
	local.succeeds()
}

func TestAloneKilledAndTimedOut(t *testing.T) {
	m := newMac(t)
	m.vars = append(m.vars, "SUPER_BUILD_MAX_PARALLEL=3")
	a := m.start("a")
	a.builds()
	killed := m.start("killed", "--alone")
	killed.waits()
	late := m.start("late", "--alone", "--wait-timeout=2s")
	killed.kill()
	if r := late.result(); r.ErrorCode != model.CodeSlotTimeout {
		t.Errorf("error code %q", r.ErrorCode)
	}
	m.start("b").builds() // the slots that both had are free
	m.start("c").builds()
}

func TestSlotCommandAlone(t *testing.T) {
	m := newMac(t)
	m.vars = append(m.vars, "SUPER_BUILD_MAX_PARALLEL=2")
	// The supervised command and the build in it use the same slot.
	write(t, m.path("script", "Package.swift"), "")
	m.let("script")
	s := m.slotCommand([]string{"--alone"}, "script", `"$CLI" spm build --json && touch inner && while [ ! -e end ]; do sleep 0.05; done`)
	m.until("the inner build ends", func() bool { _, err := os.Stat(m.path("script", "inner")); return err == nil })
	b := m.start("b")
	b.waits()
	time.Sleep(3 * pollInterval)
	if got := m.status(); len(got.Running) != 1 || len(got.Waiting) != 1 {
		t.Errorf("status %+v", got)
	}
	write(t, m.path("script", "end"), "")
	_ = s.cmd.Wait()
	b.builds()
}

func TestExecRequiresSlot(t *testing.T) {
	cmd := exec.Command(cli, execCommand, filepath.Join(t.TempDir(), "missing"), "echo", "started")
	if out, err := cmd.Output(); err == nil || cmd.ProcessState.ExitCode() != model.ExitLockBusy || len(out) != 0 {
		t.Fatalf("expected refusal without a slot, got %v, stdout %q", err, out)
	}
}

func TestExecRejectsOrphan(t *testing.T) {
	path := filepath.Join(t.TempDir(), "slot-1")
	write(t, path, "")
	// A shared lock can succeed even after another build took the slot.
	// A helper whose original parent is gone must still refuse to start.
	cmd := exec.Command(cli, execAllCommand, strconv.Itoa(os.Getppid()), path, "--", "echo", "started")
	if out, err := cmd.Output(); err == nil || cmd.ProcessState.ExitCode() != model.ExitLockBusy || len(out) != 0 {
		t.Fatalf("orphaned helper: %v, stdout %q", err, out)
	}
}

func TestSlotTimeoutExcludesWait(t *testing.T) {
	m := newMac(t)
	m.start("a").builds()
	b := m.slotCommand([]string{"--timeout=1s", "--wait-timeout=10s"}, "b", "echo started")
	b.waits()
	time.Sleep(1100 * time.Millisecond)
	m.let("a")
	if err := b.cmd.Wait(); err != nil || b.stdout.String() != "started\n" {
		t.Fatalf("after waiting: %v, stdout %q, stderr %q", err, b.stdout.String(), b.stderr.String())
	}
}
