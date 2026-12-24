// Package mcpserver offers the CLI as an MCP server. Every tool call and every job runs the CLI as
// a child process. The server itself takes no file locks: they belong to a process, so two builds
// inside one process could not keep each other out.
package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/proc"
	"github.com/MikeChongCan/super-build/internal/version"
)

const defaultProgressInterval = 15 * time.Second

// Options change the server for tests.
type Options struct {
	ExecPath         string   // default: this executable
	ChildEnv         []string // default: the environment of this process
	ProgressInterval time.Duration
}

// binary is the executable that runs the tools, as it was when the server started.
type binary struct {
	path string
	info os.FileInfo
}

func openBinary(path string) (binary, error) {
	info, err := os.Stat(path)
	return binary{path, info}, err
}

// check fails when the executable was replaced or removed, for example by an upgrade. The new
// version can have other arguments or another result format than this server.
func (b binary) check() error {
	now, err := os.Stat(b.path)
	if err == nil && os.SameFile(now, b.info) && now.Size() == b.info.Size() && now.ModTime().Equal(b.info.ModTime()) {
		return nil
	}
	what := "changed"
	if err != nil {
		what = "is gone"
	}
	return model.Errorf(model.CodeBinaryChanged, "the super-build binary %s %s after this MCP server (version %s) started", b.path, what, version.String())
}

// Host owns the MCP server and its child processes.
type Host struct {
	server           *mcp.Server
	binary           binary
	childEnv         []string
	progressInterval time.Duration
	jobs             *JobManager

	syncMu         sync.Mutex
	syncCond       *sync.Cond
	syncClosed     bool
	syncActive     int
	syncCancels    map[int]context.CancelFunc
	nextSyncID     int
	lastSyncSignal syscall.Signal
	lastSyncResult *model.Result
}

func NewHost(opts Options) (*Host, error) {
	path := opts.ExecPath
	if path == "" {
		var err error
		if path, err = os.Executable(); err != nil {
			return nil, err
		}
	}
	bin, err := openBinary(path)
	if err != nil {
		return nil, err
	}
	h := &Host{
		server:           mcp.NewServer(&mcp.Implementation{Name: "super-build", Version: version.String()}, nil),
		binary:           bin,
		childEnv:         opts.ChildEnv,
		progressInterval: opts.ProgressInterval,
		jobs:             NewJobManager(),
		syncCancels:      make(map[int]context.CancelFunc),
	}
	if h.progressInterval <= 0 {
		h.progressInterval = defaultProgressInterval
	}
	h.syncCond = sync.NewCond(&h.syncMu)
	for _, t := range childTools {
		t.register(h, t)
	}
	h.registerJobTools()
	return h, nil
}

func (h *Host) Server() *mcp.Server { return h.server }

func (h *Host) waitForSyncIdle() {
	h.syncMu.Lock()
	for h.syncActive > 0 {
		h.syncCond.Wait()
	}
	h.syncMu.Unlock()
}

// Close cancels all calls and jobs and waits until their processes ended.
func (h *Host) Close() {
	h.syncMu.Lock()
	h.syncClosed = true
	for _, cancel := range h.syncCancels {
		cancel()
	}
	h.syncMu.Unlock()
	h.jobs.CancelAll()
	h.waitForSyncIdle()
}

func (h *Host) registerJobTools() {
	mcp.AddTool(h.server, &mcp.Tool{
		Name:        "job_start",
		Description: "Start a build, test or cleanup tool in the background and return a job_id. Read the result with job_status",
	}, func(_ context.Context, _ *mcp.CallToolRequest, in jobStartInput) (*mcp.CallToolResult, any, error) {
		argv, err := jobArgs(in.Tool, in.Args)
		if err != nil {
			return failed("job_start", model.Errorf(model.CodeUsage, "%v", err))
		}
		if err := h.binary.check(); err != nil {
			return failed("job_start", err)
		}
		snap, err := h.jobs.Start(in.Tool, h.binary.path, argv, h.childEnv)
		if err != nil {
			return failed("job_start", model.Errorf(model.CodeStartFailed, "%v", err))
		}
		return toolResult(snap, false)
	})

	byID := func(name, description string, f func(id string) (model.JobSnapshot, bool)) {
		mcp.AddTool(h.server, &mcp.Tool{Name: name, Description: description},
			func(_ context.Context, _ *mcp.CallToolRequest, in jobIDInput) (*mcp.CallToolResult, any, error) {
				snap, ok := f(in.JobID)
				if !ok {
					return failed(name, model.Errorf(model.CodeJobNotFound, "no job has the id %q", in.JobID))
				}
				return toolResult(snap, false)
			})
	}
	byID("job_status", "Return the state of a job: running, cancelling (its processes still stop), completed, failed or cancelled. The last three have the result", h.jobs.Status)
	byID("job_cancel", "Stop a job and wait until its processes ended", h.jobs.Cancel)
}

func syncHandler[In any](h *Host, name string, argv func(In) []string) mcp.ToolHandlerFor[In, any] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		return h.runChild(ctx, req, name, argv(in))
	}
}

// runChild runs one CLI command and returns its JSON. It sends progress while the child runs, so
// clients do not stop waiting.
func (h *Host) runChild(ctx context.Context, req *mcp.CallToolRequest, operation string, argv []string) (*mcp.CallToolResult, any, error) {
	if err := h.binary.check(); err != nil {
		return failed(operation, err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	h.syncMu.Lock()
	if h.syncClosed {
		h.syncMu.Unlock()
		return failed(operation, model.Errorf(model.CodeCancelled, "the MCP server is closing"))
	}
	id := h.nextSyncID
	h.nextSyncID++
	h.syncCancels[id] = cancel
	h.syncActive++
	h.syncMu.Unlock()
	defer func() {
		h.syncMu.Lock()
		delete(h.syncCancels, id)
		h.syncActive--
		h.syncCond.Broadcast()
		h.syncMu.Unlock()
	}()

	var stdout bytes.Buffer
	stderr := &childStderr{}
	if token := req.Params.GetProgressToken(); token != nil {
		go h.sendProgress(runCtx, req.Session, token, operation, stderr)
	}
	run, err := proc.Run(runCtx, proc.RunOptions{
		Name: h.binary.path, Args: argv, Env: h.childEnv, Stdout: &stdout, Stderr: stderr, SignalChildOnly: true,
	})
	if err == nil && run.ExitCode != 0 {
		err = fmt.Errorf("exit status %d", run.ExitCode)
	}
	res := parseChildResult(operation, stdout.Bytes(), stderr.Bytes(), run.ExitCode, err)

	h.syncMu.Lock()
	h.lastSyncSignal, h.lastSyncResult = run.Signal, res
	h.syncMu.Unlock()
	return toolResult(res, !res.OK)
}

func (h *Host) sendProgress(ctx context.Context, session *mcp.ServerSession, token any, operation string, stderr *childStderr) {
	start := time.Now()
	ticker := time.NewTicker(h.progressInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			seconds := time.Since(start).Seconds()
			message := fmt.Sprintf("%s runs for %.0f s", operation, seconds)
			if last := stderr.progress(); last != "" {
				message += ": " + last
			}
			_ = session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
				ProgressToken: token, Progress: seconds, Message: message,
			})
		}
	}
}

func failed(operation string, err error) (*mcp.CallToolResult, any, error) {
	return toolResult(model.NewResult(operation).Fail(err), true)
}

func toolResult(payload any, isError bool) (*mcp.CallToolResult, any, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, nil, err
	}
	return &mcp.CallToolResult{
		IsError: isError, StructuredContent: payload, Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}},
	}, payload, nil
}

// ServeStdio runs the server on stdin and stdout. Nothing else may write to stdout.
func ServeStdio(ctx context.Context) error {
	host, err := NewHost(Options{})
	if err != nil {
		return err
	}
	defer host.Close()
	return host.Server().Run(ctx, &mcp.StdioTransport{})
}
