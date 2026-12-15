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
	"sync"
	"syscall"
	"time"

	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/proc"
)

type JobState string

const (
	JobRunning   JobState = "running"
	JobCompleted JobState = "completed"
	JobFailed    JobState = "failed"
	JobCancelled JobState = "cancelled"
)

type JobSnapshot struct {
	JobID      string        `json:"job_id"`
	Tool       string        `json:"tool"`
	State      JobState      `json:"state"`
	StartedAt  string        `json:"started_at"`
	FinishedAt string        `json:"finished_at,omitempty"`
	DurationMS int64         `json:"duration_ms"`
	Result     *model.Result `json:"result,omitempty"`
	Error      string        `json:"error,omitempty"`
}

type managedJob struct {
	mu          sync.Mutex
	id          string
	tool        string
	state       JobState
	startedAt   time.Time
	finishedAt  time.Time
	pid         int
	childSignal syscall.Signal
	cancel      context.CancelFunc
	result      *model.Result
	errMsg      string
	done        chan struct{}
}

func (j *managedJob) snapshot() JobSnapshot {
	j.mu.Lock()
	defer j.mu.Unlock()
	snap := JobSnapshot{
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
	}
	return snap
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
func (jm *JobManager) Start(tool, execPath string, argv []string, env []string) (JobSnapshot, error) {
	jm.mu.Lock() // until the job is in the list, so CancelAll sees every child
	defer jm.mu.Unlock()
	if jm.closed {
		return JobSnapshot{}, errors.New("the MCP server is closing")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.Command(execPath, argv...)
	if len(env) > 0 {
		cmd.Env = env
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		cancel()
		return JobSnapshot{}, fmt.Errorf("start child %s for %s: %w", execPath, tool, err)
	}

	job := &managedJob{
		id:        newJobID(),
		tool:      tool,
		state:     JobRunning,
		startedAt: time.Now(),
		pid:       cmd.Process.Pid,
		cancel:    cancel,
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
		cancelled := false
		select {
		case waitErr = <-waitCh:
		case <-ctx.Done():
			cancelled = true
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
		if cancelled || job.state == JobCancelled {
			job.state = JobCancelled
			if res.ExitCode == 0 {
				res.ExitCode = 130
				res.Fail(model.Errorf(model.CodeCancelled, "the job was cancelled"))
			}
		} else if res.OK && waitErr == nil {
			job.state = JobCompleted
		} else {
			job.state = JobFailed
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

func (jm *JobManager) Status(jobID string) (JobSnapshot, bool) {
	jm.mu.Lock()
	job, ok := jm.jobs[jobID]
	jm.mu.Unlock()
	if !ok {
		return JobSnapshot{}, false
	}
	return job.snapshot(), true
}

// stop cancels a job and waits until its child ended. For a job that ended it does nothing.
func (j *managedJob) stop() {
	j.mu.Lock()
	if j.state == JobRunning {
		j.state = JobCancelled
	}
	j.mu.Unlock()
	j.cancel()
	<-j.done
}

// Cancel stops a job. Every call waits for the child, also when another call cancelled the job.
func (jm *JobManager) Cancel(jobID string) (JobSnapshot, bool) {
	jm.mu.Lock()
	job, ok := jm.jobs[jobID]
	jm.mu.Unlock()
	if !ok {
		return JobSnapshot{}, false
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
