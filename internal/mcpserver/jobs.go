package mcpserver

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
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
	mu   sync.Mutex
	jobs map[string]*managedJob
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

	jm.mu.Lock()
	jm.jobs[job.id] = job
	jm.mu.Unlock()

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

func (jm *JobManager) Cancel(jobID string) (JobSnapshot, bool) {
	jm.mu.Lock()
	job, ok := jm.jobs[jobID]
	jm.mu.Unlock()
	if !ok {
		return JobSnapshot{}, false
	}
	job.mu.Lock()
	if job.state == JobRunning {
		job.state = JobCancelled
		cancelFn := job.cancel
		job.mu.Unlock()
		if cancelFn != nil {
			cancelFn()
		}
		<-job.done
	} else {
		job.mu.Unlock()
	}
	return job.snapshot(), true
}

func (jm *JobManager) CancelAll() {
	jm.mu.Lock()
	jobs := make([]*managedJob, 0, len(jm.jobs))
	for _, j := range jm.jobs {
		jobs = append(jobs, j)
	}
	jm.mu.Unlock()

	var waitList []*managedJob
	for _, job := range jobs {
		job.mu.Lock()
		if job.state == JobRunning {
			job.state = JobCancelled
			cancelFn := job.cancel
			job.mu.Unlock()
			if cancelFn != nil {
				cancelFn()
			}
			waitList = append(waitList, job)
		} else {
			job.mu.Unlock()
		}
	}
	for _, job := range waitList {
		<-job.done
	}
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
