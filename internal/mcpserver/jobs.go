package mcpserver

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/proc"
)

type managedJob struct {
	mu          sync.Mutex
	id          string
	tool        string
	state       model.JobState
	startedAt   time.Time
	finishedAt  time.Time
	pid         int
	childSignal syscall.Signal
	cancel      context.CancelFunc
	result      *model.Result
	errMsg      string
	stderr      *childStderr
	done        chan struct{}
}

func (j *managedJob) snapshot() model.JobSnapshot {
	j.mu.Lock()
	defer j.mu.Unlock()
	snap := model.JobSnapshot{
		JobID:     j.id,
		Tool:      j.tool,
		State:     j.state,
		StartedAt: j.startedAt.Format(time.RFC3339),
		Result:    j.result,
		Error:     j.errMsg,
	}
	if !j.finishedAt.IsZero() {
		snap.FinishedAt = j.finishedAt.Format(time.RFC3339)
		snap.DurationMS = j.finishedAt.Sub(j.startedAt).Milliseconds()
	} else {
		snap.DurationMS = time.Since(j.startedAt).Milliseconds()
		snap.Progress = j.stderr.progress()
	}
	return snap
}

// childStderr keeps the stderr of a child, and can be read while the child runs.
type childStderr struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *childStderr) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Write(p)
}

func (c *childStderr) Bytes() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return bytes.Clone(c.buf.Bytes())
}

// progress returns the last complete progress line of the CLI.
func (c *childStderr) progress() string {
	lines := strings.Split(string(c.Bytes()), "\n")
	for _, line := range slices.Backward(lines[:len(lines)-1]) {
		if text, ok := strings.CutPrefix(line, "super-build: "); ok {
			return text
		}
	}
	return ""
}

type JobManager struct {
	mu     sync.Mutex
	jobs   map[string]*managedJob
	closed bool // the server stops, so no new job may start
}

func NewJobManager() *JobManager {
	return &JobManager{
		jobs: make(map[string]*managedJob),
	}
}

func newJobID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "job-" + hex.EncodeToString(b[:])
}

// Start runs execPath with argv in its own process group.
func (jm *JobManager) Start(tool, execPath string, argv []string, env []string) (model.JobSnapshot, error) {
	jm.mu.Lock() // until the job is in the list, so CancelAll sees every child
	defer jm.mu.Unlock()
	if jm.closed {
		return model.JobSnapshot{}, errors.New("the MCP server is closing")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.Command(execPath, argv...)
	if len(env) > 0 {
		cmd.Env = env
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	var stdout bytes.Buffer
	stderr := &childStderr{}
	cmd.Stdout = &stdout
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		cancel()
		return model.JobSnapshot{}, fmt.Errorf("start child %s for %s: %w", execPath, tool, err)
	}

	job := &managedJob{
		id:        newJobID(),
		tool:      tool,
		state:     model.JobRunning,
		startedAt: time.Now(),
		pid:       cmd.Process.Pid,
		cancel:    cancel,
		stderr:    stderr,
		done:      make(chan struct{}),
	}

	jm.jobs[job.id] = job

	go func() {
		defer close(job.done)
		defer cancel()

		waitCh := make(chan error, 1)
		go func() {
			waitCh <- cmd.Wait()
		}()

		var waitErr error
		select {
		case waitErr = <-waitCh:
		case <-ctx.Done():
			// The CLI child stops its own build processes and then releases its locks. A SIGKILL
			// would leave those processes running, so wait for as long as it needs.
			waitErr = proc.TerminateChildAndWait(job.pid, waitCh)
		}

		var childSig syscall.Signal
		exitCode := 0
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = max(exitErr.ExitCode(), model.ExitFailure) // -1 after a signal
			if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
				childSig = ws.Signal()
			}
		}

		res := parseChildResult(tool, stdout.Bytes(), stderr.Bytes(), exitCode, waitErr)

		job.mu.Lock()
		job.finishedAt = time.Now()
		job.childSignal = childSig
		job.result = res
		if job.state == model.JobCancelling {
			job.state = model.JobCancelled
			if res.ExitCode == 0 {
				res.ExitCode = 130
				res.Fail(model.Errorf(model.CodeCancelled, "the job was cancelled"))
			}
		} else if res.OK && waitErr == nil {
			job.state = model.JobCompleted
		} else {
			job.state = model.JobFailed
			if res.Message != "" {
				job.errMsg = res.Message
			} else if waitErr != nil {
				job.errMsg = waitErr.Error()
			}
		}
		job.mu.Unlock()
	}()

	return job.snapshot(), nil
}

func (jm *JobManager) Status(jobID string) (model.JobSnapshot, bool) {
	jm.mu.Lock()
	job, ok := jm.jobs[jobID]
	jm.mu.Unlock()
	if !ok {
		return model.JobSnapshot{}, false
	}
	return job.snapshot(), true
}

// stop cancels a job and waits until its child ended. For a job that ended it does nothing.
func (j *managedJob) stop() {
	j.mu.Lock()
	if j.state == model.JobRunning {
		j.state = model.JobCancelling
	}
	j.mu.Unlock()
	j.cancel()
	<-j.done
}

// Cancel stops a job. Every call waits for the child, also when another call cancelled the job.
func (jm *JobManager) Cancel(jobID string) (model.JobSnapshot, bool) {
	jm.mu.Lock()
	job, ok := jm.jobs[jobID]
	jm.mu.Unlock()
	if !ok {
		return model.JobSnapshot{}, false
	}
	job.stop()
	return job.snapshot(), true
}

// CancelAll stops all jobs and waits for them. No job can start after it.
func (jm *JobManager) CancelAll() {
	jm.mu.Lock()
	jm.closed = true
	jobs := slices.Collect(maps.Values(jm.jobs))
	jm.mu.Unlock()
	var wg sync.WaitGroup
	for _, job := range jobs {
		wg.Go(job.stop)
	}
	wg.Wait()
}

// parseChildResult reads the JSON document of the child. A child without one crashed or was killed.
func parseChildResult(operation string, stdout, stderr []byte, exitCode int, err error) *model.Result {
	var res model.Result
	if json.Unmarshal(stdout, &res) == nil && res.SchemaVersion > 0 {
		return &res
	}
	out := model.NewResult(operation)
	out.ExitCode = exitCode
	msg := string(bytes.TrimSpace(stderr))
	if len(msg) > 2000 {
		msg = "… " + msg[len(msg)-2000:]
	}
	if msg == "" && err != nil {
		msg = err.Error()
	}
	return out.Fail(model.Errorf(model.CodeChild, "the super-build child process returned no result: %s", msg))
}
