package model

// JobState is the state of a job of the MCP server.
type JobState string

const (
	JobRunning    JobState = "running"
	JobCancelling JobState = "cancelling" // the child still stops its build processes
	JobCompleted  JobState = "completed"
	JobFailed     JobState = "failed"
	JobCancelled  JobState = "cancelled" // the child ended, and the result is there
)

// JobSnapshot is the result of the MCP job tools.
type JobSnapshot struct {
	JobID      string   `json:"job_id"`
	Tool       string   `json:"tool"`
	State      JobState `json:"state" jsonschema:"running, cancelling, completed, failed or cancelled. While it is cancelling, the processes of the job still stop. The last three have the result"`
	Progress   string   `json:"progress,omitempty" jsonschema:"Last progress line of a job that still runs. It says when the job waits for a build slot"`
	StartedAt  string   `json:"started_at"`
	FinishedAt string   `json:"finished_at,omitempty"`
	DurationMS int64    `json:"duration_ms"`
	Result     *Result  `json:"result,omitempty"`
	Error      string   `json:"error,omitempty"`
}
