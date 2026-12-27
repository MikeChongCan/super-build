// Package slots limits how many builds of one user run at the same time on one Mac. The others wait
// in line. There is no daemon: the state is in a folder with small files, and only the kernel says
// which of them are in use.
//
// A process uses a file while it holds an fcntl lock on it. The kernel drops the lock when the process
// ends, in every way that it can end. The files stay, and the next process uses them again.
//
//	lock        held for a moment by the process that reads or changes the line
//	slot-N      one running build
//	waiting-N   one build in the line
//
// A slot has two locked bytes, and it is free only when nobody holds either of them:
//
//   - superBuildByte belongs to super-build, for the whole command.
//   - buildByte belongs to xcodebuild or swift itself. See Exec. So the slot stays in use when somebody
//     kills super-build and the build goes on. An fcntl lock survives exec, but a child process does not
//     get it. So a helper that lives longer than the build, like SWBBuildService, never keeps the slot.
//
// A build that has to be alone (Options.Alone) takes every slot. As the first in line it keeps each slot
// that becomes free, and it starts when it has all of them. It gives them back when a CI job goes ahead
// of it. To the others these are normal slots in use,
// so this also works with versions that do not know it.
//
// fcntl locks belong to a process, so a process must not open the file of its own slot or place again:
// closing that would drop the lock.
package slots

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/MikeChongCan/super-build/internal/model"
)

const (
	superBuildByte = 0
	buildByte      = 1
	allBytes       = 2

	slotFiles    = "slot-"
	waitingFiles = "waiting-"

	pollInterval = 500 * time.Millisecond
	// mutexWait is long, because a process on a very busy Mac can stop for seconds.
	mutexWait = 30 * time.Second

	// ciHeadStart puts a CI job in front of every other build that came less than this time before it.
	// It is a fixed time and not "always first": a build can only be overtaken by the CI jobs of its
	// first hour, so a steady flow of CI jobs cannot keep it waiting forever. A CI job holds a place of
	// its runner while it waits and has a time limit, and one local run can take most of an hour.
	ciHeadStart = time.Hour
	// oldCIHeadStart is for a CI job of super-build 0.5.1 or older, which does not say its head start.
	oldCIHeadStart = 10 * time.Minute
)

// reportInterval is how often a waiting build says so. Callers take a long silence for a hang.
var reportInterval = 20 * time.Second

var DefaultAloneTimeout = 30 * time.Minute

// Options are the limit and the place of the line.
type Options struct {
	Dir string
	Limits
	CurrentLimits func() Limits
	CI            bool
	// Alone waits until no other build runs, and no other build starts until this one ends.
	Alone          bool
	NoExtra        bool
	NoProjectLimit bool
	// RequireLock refuses to run on a lock error. An explicit zero limit still disables slots.
	RequireLock bool
	// Inherited is the project of the super-build command that started this one, or empty.
	Inherited string
	// WaitLimit is the longest time in the line. 0: no limit.
	WaitLimit time.Duration
	Turn      Turn
	// Self is the super-build binary. Without it a slot ends with super-build and not with the build.
	Self string
	Say  func(format string, args ...any)
}

// record is the content of a file in use.
type record struct {
	Command        string        `json:"command"`
	Project        string        `json:"project"`              // path of the worktree
	Repository     string        `json:"repository,omitempty"` // absent on versions without line limits
	Alone          bool          `json:"alone"`
	NoExtra        bool          `json:"no_extra,omitempty"`
	NoProjectLimit bool          `json:"no_project_limit,omitempty"`
	Since          time.Time     `json:"since"`
	CI             bool          `json:"ci"`
	Limit          time.Duration `json:"limit,omitempty"`
	Reason         string        `json:"reason,omitempty"`
	// HeadStart is in the file because every process sorts the line itself, and versions with another
	// head start wait in the same line. If two of them used their own number for the same CI job, each
	// could wait for the other.
	HeadStart time.Duration `json:"head_start,omitempty"`

	pid              int    // from the kernel, not from the file
	legacyRepository string // inferred locally, never proof that the writer knows the limits
}

func (r record) String() string {
	return fmt.Sprintf("%s in %s since %s%s", r.Command, filepath.Base(r.Project), r.Since.Local().Format(time.TimeOnly), r.use().TurnText())
}

func (r record) use() model.SlotUse {
	return model.SlotUse{
		Command: r.Command, Project: filepath.Base(r.Project), PID: r.pid, Since: r.Since.Format(time.RFC3339),
		CI: r.CI, LimitSec: r.Limit.Seconds(), Reason: cleanReason(r.Reason),
		NoExtra: r.NoExtra, NoProjectLimit: r.NoProjectLimit,
	}
}

// inOrder sorts the line: first come, first served, with a head start for CI jobs.
func inOrder(waiting []record) {
	turn := func(r record) time.Time {
		if r.CI && r.HeadStart == 0 {
			return r.Since.Add(-oldCIHeadStart)
		}
		return r.Since.Add(-r.HeadStart)
	}
	slices.SortFunc(waiting, func(a, b record) int {
		if c := turn(a).Compare(turn(b)); c != 0 {
			return c
		}
		return a.pid - b.pid
	})
}

// Slot is the right to run one build. A nil Slot belongs to a build without a limit.
type Slot struct {
	file *os.File
	// others are the other slots of a build that runs alone.
	others  []*os.File
	project string
	self    string
	// Waited is the time in the line.
	Waited time.Duration
}

// Release gives the slot back. Calling it again does nothing.
func (s *Slot) Release() {
	if s != nil && s.file != nil {
		_ = s.file.Close()
		s.file = nil
		closeAll(s.others)
		s.others = nil
	}
}

func closeAll(files []*os.File) {
	for _, f := range files {
		_ = f.Close()
	}
}

// Env returns the variables for the build. A super-build command that the build starts sees them and
// uses this slot. In a line it would wait for its own parent. The value is the same for every build of
// a worktree, because a changing variable could make Xcode run script phases again.
func (s *Slot) Env() []string {
	if s == nil {
		return nil
	}
	// xcodebuild gives a test process only the variables with the prefix TEST_RUNNER_.
	return []string{"SUPER_BUILD_SLOT=" + s.project, "TEST_RUNNER_SUPER_BUILD_SLOT=" + s.project}
}

const (
	execCommand    = "exec-in-slot"
	execAllCommand = "exec-in-slots"
)

// Command returns the command that runs name with args and keeps the slot until name ends.
func (s *Slot) Command(name string, args []string) (string, []string) {
	if s == nil || s.self == "" {
		return name, args
	}
	argv := []string{execAllCommand, strconv.Itoa(os.Getpid()), s.file.Name()}
	for _, f := range s.others {
		argv = append(argv, f.Name())
	}
	return s.self, append(append(argv, "--", name), args...)
}

// Exec locks every assigned slot before replacing this process with the build.
func Exec(args []string) {
	if len(args) < 3 {
		return
	}
	var paths []string
	var parent int
	switch args[0] {
	case execCommand: // A previous version may still be running during an upgrade.
		paths, args = args[1:2], args[2:]
	case execAllCommand:
		end := slices.Index(args, "--")
		parent, _ = strconv.Atoi(args[1])
		if parent <= 0 || end < 3 || end+1 >= len(args) {
			os.Exit(model.ExitUsage)
		}
		paths, args = args[2:end], args[end+1:]
	default:
		return
	}
	fail := func(code int, err error) {
		fmt.Fprintf(os.Stderr, "super-build: start %s: %v\n", args[0], err)
		os.Exit(code)
	}
	// Keep every descriptor across exec so the command holds the locks itself.
	for _, path := range paths {
		fd, err := unix.Open(path, unix.O_RDONLY, 0)
		if err != nil {
			fail(model.ExitLockBusy, err)
		}
		if ok, err := lock(uintptr(fd), unix.F_RDLCK, buildByte, 1); err != nil {
			fail(model.ExitLockBusy, err)
		} else if !ok {
			fail(model.ExitLockBusy, errors.New("super-build ended, and another build has its slot"))
		}
	}
	// Once all locks are held, no other build can claim them even if the parent dies.
	if parent != 0 && os.Getppid() != parent {
		fail(model.ExitLockBusy, errors.New("super-build ended before the command could start"))
	}
	path, err := exec.LookPath(args[0])
	if err == nil {
		err = unix.Exec(path, args, os.Environ())
	}
	fail(model.ExitUsage, err)
}

// Become replaces this process with the command. The slot stays with it: a lock survives exec when its
// file stays open. The slot is free when the command itself ends, also when a process that it started
// lives on. It returns only when the command cannot start.
func (s *Slot) Become(argv []string) error {
	path, err := exec.LookPath(argv[0])
	if err != nil {
		return err
	}
	if s != nil {
		for _, f := range append([]*os.File{s.file}, s.others...) {
			if _, err := unix.FcntlInt(f.Fd(), unix.F_SETFD, 0); err != nil {
				return err
			}
		}
	}
	return unix.Exec(path, argv, append(os.Environ(), s.Env()...))
}

// Acquire waits for a slot. It returns nil without an error when there is no limit, and also when the
// folder cannot be used: a build without a limit is better than no build.
func Acquire(ctx context.Context, o Options, command, project string) (*Slot, error) {
	if o.Max == 0 {
		if o.Alone {
			o.Say("warning: this build does not run alone: there is no limit for parallel builds (max_parallel = 0)")
		}
		return nil, nil
	}
	start := time.Now()
	l := line{Options: o, own: record{
		Command: command, Project: project, Repository: repository(project),
		Alone: o.Alone, NoExtra: o.NoExtra, NoProjectLimit: o.NoProjectLimit,
		Since: start, CI: o.CI, Limit: o.Turn.Limit, Reason: o.Turn.Reason, pid: os.Getpid(),
	}}
	if o.CI {
		l.own.HeadStart = ciHeadStart
	}
	defer l.leave()
	var reported time.Time
	var previous decision
	for {
		if l.CurrentLimits != nil && l.ticket != nil {
			if l.Limits = l.CurrentLimits(); l.Max == 0 {
				return nil, nil
			}
		}
		idle := l.ExtraBuilds > 0 && !l.Alone && !l.NoExtra && machineIdle()
		slot, err := l.try(ctx, idle)
		waited := time.Since(start)
		switch {
		case ctx.Err() != nil:
			slot.Release()
			e := model.Errorf(model.CodeCancelled, "%s was cancelled before it started", command)
			e.ExitCode = 130
			return nil, e
		case err != nil:
			if o.RequireLock {
				return nil, model.Errorf(model.CodeBusy, "cannot acquire a build slot: %v", err)
			}
			o.Say("warning: this build runs without a limit for parallel builds: %v", err)
			return nil, nil
		case slot != nil:
			if !reported.IsZero() {
				slot.Waited = waited
				o.Say("got a build slot after %s", waited.Round(time.Second))
			}
			return slot, nil
		case o.WaitLimit > 0 && waited >= o.WaitLimit:
			return nil, model.Errorf(model.CodeSlotTimeout, "%s did not start: no build slot was free for %s; running: %s", command, o.WaitLimit, list(l.running))
		}
		if reported.IsZero() || time.Since(reported) >= reportInterval || (l.reason == waitProject && previous != waitProject) {
			previous = l.reason
			why := ""
			if l.reason == waitProject {
				why = ", " + string(waitProject)
			}
			reported = time.Now()
			o.Say("waiting for a build slot: place %d of %d in line%s, waited %s; running: %s", l.place+1, l.waiting, why, waited.Round(time.Second), list(l.running))
		}
		pause := pollInterval
		if o.WaitLimit > 0 {
			pause = min(pause, max(o.WaitLimit-waited, 0))
		}
		select {
		case <-ctx.Done():
		case <-time.After(pause):
		}
	}
}

func list(records []record) string {
	var out []string
	for _, r := range records {
		out = append(out, r.String())
	}
	return strings.Join(out, ", ")
}

// line is the state of one build that wants a slot.
type line struct {
	Options
	own    record
	ticket *os.File // the place in the line
	// kept are the slots that a build has so far that wants to run alone.
	kept []*os.File

	// What the last try saw.
	place, waiting int
	running        []record
	reason         decision
	room           observation
}

func (l *line) leave() {
	closeAll(l.kept)
	l.kept = nil
	if l.ticket != nil {
		_ = l.ticket.Close()
		l.ticket = nil
	}
}

// try takes a slot when it is the turn of this build. It returns nil when the build has to wait.
func (l *line) try(ctx context.Context, idle bool) (*Slot, error) {
	sampled := time.Now()
	unlock, err := mutex(ctx, l.Dir)
	if err != nil {
		return nil, err
	}
	defer unlock()

	inUse, err := read(l.Dir, slotFiles, l.kept...)
	if err != nil {
		return nil, err
	}
	l.running = builds(inUse, nil)
	if l.Inherited != "" {
		if slot, err := l.share(); slot != nil || err != nil {
			return slot, err
		}
	}
	if l.ticket == nil {
		if l.ticket, err = claim(l.Dir, waitingFiles, l.own); err != nil {
			return nil, err
		}
	}
	waiting, err := read(l.Dir, waitingFiles, l.ticket)
	if err != nil {
		return nil, err
	}
	l.running = builds(inUse, waiting)
	waiting = append(waiting, l.own)
	inOrder(waiting)
	l.waiting = len(waiting)
	l.place = slices.IndexFunc(waiting, func(r record) bool { return r.pid == l.own.pid })
	if l.MaxPerProject > 0 {
		identifyLegacy(inUse)
		identifyLegacy(waiting)
	}
	room := l.room.ready(sampled, idle && time.Since(sampled) <= pollInterval, inUse)
	l.reason = decide(inUse, waiting, l.Limits, room)[l.place]
	if l.reason != startNow && l.reason != reserve {
		// Give back reservations when CI takes the lead.
		closeAll(l.kept)
		l.kept = nil
		return nil, nil
	}
	want := 1
	if l.Alone {
		want = max(l.Max-len(inUse), 1)
	}
	for len(l.kept) < want {
		f, err := claim(l.Dir, slotFiles, l.own, l.kept...)
		if err != nil {
			return nil, err
		}
		l.kept = append(l.kept, f)
	}
	if l.reason == reserve {
		return nil, nil
	}
	taken := l.own
	taken.Since = time.Now()
	for _, f := range l.kept {
		if err := save(f, taken); err != nil {
			return nil, err
		}
	}
	for _, f := range l.kept {
		if _, err := lock(f.Fd(), unix.F_UNLCK, buildByte, 1); err != nil {
			return nil, err
		}
	}
	f := l.kept[0]
	slot := &Slot{file: f, others: l.kept[1:], project: l.own.Project, self: l.Self}
	l.kept = nil
	return slot, nil
}

// builds returns the builds that use the slots, each of them once. A build that still waits only keeps
// free slots, because it wants to run alone.
func builds(inUse, waiting []record) (out []record) {
	for _, r := range inUse {
		same := func(o record) bool { return o.pid == r.pid }
		if !slices.ContainsFunc(out, same) && !slices.ContainsFunc(waiting, same) {
			out = append(out, r)
		}
	}
	return out
}

// share returns the slot of the command that started this one, or nil when that build is gone. A
// program that a build left behind can still have the variable. The lock is on buildByte, so the slot
// stays in use while this command runs.
func (l *line) share() (*Slot, error) {
	for _, path := range files(l.Dir, slotFiles) {
		if holds(l.kept, path) {
			continue
		}
		f, r, err := open(path)
		if err != nil {
			return nil, err
		}
		if r.pid != 0 && r.Project == l.Inherited {
			ok, err := lock(f.Fd(), unix.F_RDLCK, buildByte, 1)
			if ok {
				return &Slot{file: f, project: l.Inherited, self: l.Self}, nil
			}
			if err != nil {
				_ = f.Close()
				return nil, err
			}
		}
		_ = f.Close()
	}
	return nil, nil
}

// Status returns who holds a slot and who waits, in the order of the line. It does not create the folder.
func Status(ctx context.Context, dir string, limit int) (*model.SlotsReport, error) {
	rep := &model.SlotsReport{Dir: dir, Limit: limit, Running: []model.SlotUse{}, Waiting: []model.SlotUse{}}
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return rep, nil // no build ran yet, and a question must not create the folder
	}
	unlock, err := mutex(ctx, dir)
	if err != nil {
		return rep, err
	}
	defer unlock()
	inUse, err := read(dir, slotFiles)
	if err != nil {
		return rep, err
	}
	waiting, err := read(dir, waitingFiles)
	if err != nil {
		return rep, err
	}
	inOrder(waiting)
	for _, r := range builds(inUse, waiting) {
		rep.Running = append(rep.Running, r.use())
	}
	for _, r := range waiting {
		rep.Waiting = append(rep.Waiting, r.use())
	}
	return rep, nil
}

// mutex lets only one process read or change the line. It creates the folder when needed.
func mutex(ctx context.Context, dir string) (unlock func(), err error) {
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("the folder for the slots %q is not an absolute path", dir)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for deadline := time.Now().Add(mutexWait); ; time.Sleep(10 * time.Millisecond) {
		ok, err := lock(f.Fd(), unix.F_WRLCK, 0, 1)
		if err == nil && !ok {
			if err = ctx.Err(); err == nil && time.Now().After(deadline) {
				err = fmt.Errorf("%s is locked for more than %s", f.Name(), mutexWait)
			}
		}
		if err != nil {
			_ = f.Close()
			return nil, err
		}
		if ok {
			return func() { _ = f.Close() }, nil
		}
	}
}

// files returns the existing files of one kind. They are never deleted, so the list has no gaps.
func files(dir, prefix string) (out []string) {
	for n := 1; ; n++ {
		path := fmt.Sprintf("%s%d", filepath.Join(dir, prefix), n)
		if _, err := os.Lstat(path); err != nil {
			return out
		}
		out = append(out, path)
	}
}

// holds says if one of own, files that this process holds, is the file at path.
func holds(own []*os.File, path string) bool {
	return slices.ContainsFunc(own, func(f *os.File) bool { return f != nil && f.Name() == path })
}

// save writes r into a file that this process holds.
func save(f *os.File, r record) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := f.Truncate(0); err != nil {
		return err
	}
	_, err = f.WriteAt(data, 0)
	return err
}

// claim locks the first file that nobody uses, or a new one, and writes r into it. It leaves out own: to
// the process that has the lock, its own file looks free.
func claim(dir, prefix string, r record, own ...*os.File) (*os.File, error) {
	for n := 1; ; n++ {
		path := fmt.Sprintf("%s%d", filepath.Join(dir, prefix), n)
		if holds(own, path) {
			continue
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, err
		}
		ok, err := lock(f.Fd(), unix.F_WRLCK, superBuildByte, allBytes)
		if ok {
			if err = save(f, r); err == nil {
				return f, nil
			}
		}
		_ = f.Close()
		if err != nil {
			return nil, err
		}
	}
}

// read returns the files in use. It leaves out own, the files that this process holds.
func read(dir, prefix string, own ...*os.File) (out []record, err error) {
	for _, path := range files(dir, prefix) {
		if holds(own, path) {
			continue
		}
		f, r, err := open(path)
		if err != nil {
			return nil, err
		}
		_ = f.Close()
		if r.pid != 0 {
			out = append(out, r)
		}
	}
	return out, nil
}

// open returns the content of a file. The pid is 0 when nobody uses the file.
func open(path string) (*os.File, record, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, record{}, err
	}
	q := unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart, Len: allBytes}
	if err := retry(func() error { return unix.FcntlFlock(f.Fd(), unix.F_GETLK, &q) }); err != nil {
		_ = f.Close()
		return nil, record{}, err
	}
	if q.Type == unix.F_UNLCK {
		return f, record{}, nil
	}
	r := record{}
	data, err := io.ReadAll(f)
	if err != nil {
		_ = f.Close()
		return nil, r, err
	}
	if json.Unmarshal(data, &r) != nil {
		r = record{Command: "unknown command", Project: "unknown"} // the lock counts, not the text
	}
	r.pid = int(q.Pid)
	return f, r, nil
}

// lock sets or drops an fcntl lock. ok is false when another process holds the bytes.
func lock(fd uintptr, kind int16, start, length int64) (ok bool, err error) {
	err = retry(func() error {
		return unix.FcntlFlock(fd, unix.F_SETLK, &unix.Flock_t{Type: kind, Whence: io.SeekStart, Start: start, Len: length})
	})
	if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EACCES) {
		return false, nil
	}
	return err == nil, err
}

func retry(f func() error) error {
	for {
		if err := f(); !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}
