package model

import "time"

const (
	SchemaVersion = 1

	ExitOK        = 0
	ExitFailure   = 1
	ExitUsage     = 2
	ExitLockBusy  = 75
	ExitTurnLimit = 76
	ExitTimeout   = 124
)

// ExitInfo describes one exit code for `super-build schema`.
type ExitInfo struct {
	Code        int    `json:"code"`
	Description string `json:"description"`
}

// ExitInfos is the list of exit codes that super-build itself makes.
// Every other code comes unchanged from xcodebuild, swift or the launcher.
var ExitInfos = []ExitInfo{
	{ExitOK, "Success"},
	{ExitFailure, "Failure without a code from a child process"},
	{ExitUsage, "Usage or config error, or an ambiguous target"},
	{ExitLockBusy, "Busy: another super-build process holds the lock, or no build slot was free in time"},
	{ExitTurnLimit, "The machine limit for one turn stopped the command"},
	{ExitTimeout, "Timeout"},
}

// Result is the canonical JSON contract shared by CLI --format json and MCP structuredContent.
type Result struct {
	SchemaVersion int                `json:"schema_version"`
	OK            bool               `json:"ok"`
	ExitCode      int                `json:"exit_code"`
	ErrorCode     ErrorCode          `json:"error_code,omitempty"`
	Message       string             `json:"message,omitempty"`
	NextSteps     []string           `json:"next_steps,omitempty" jsonschema:"Exact commands or edits that fix the failure"`
	Candidates    []Candidate        `json:"candidates,omitempty"`
	Operation     string             `json:"operation"`
	Target        *TargetInfo        `json:"target,omitempty"`
	Paths         *PathsInfo         `json:"paths,omitempty"`
	Timing        *TimingInfo        `json:"timing,omitempty"`
	Cache         *CacheMetrics      `json:"cache,omitempty"`
	HostTools     *HostToolsInfo     `json:"host_tools,omitempty"`
	SimulatorSlim *SimulatorSlimInfo `json:"simulator_slim,omitempty"`
	Summary       *SummaryInfo       `json:"summary,omitempty"`
	Errors        []Diagnostic       `json:"errors,omitempty"`
	Warnings      []Diagnostic       `json:"warnings,omitempty"`
	FailingTests  []TestFailure      `json:"failing_tests,omitempty"`
	SlowestTests  []TestTiming       `json:"slowest_tests,omitempty"`
	Tail          []string           `json:"tail,omitempty"`
	Hints         []string           `json:"hints,omitempty"`
	Run           *RunInfo           `json:"run,omitempty"`
	DryRun        *DryRunInfo        `json:"dry_run,omitempty"`
	CacheStatus   *CacheStatusReport `json:"cache_status,omitempty"`
	CleanReport   *CleanReport       `json:"clean_report,omitempty"`
	Doctor        *DoctorReport      `json:"doctor,omitempty"`
	Targets       *TargetsReport     `json:"targets,omitempty"`
	Stop          *StopReport        `json:"stop,omitempty"`
	Init          *InitReport        `json:"init,omitempty"`
	Skill         *SkillReport       `json:"skill,omitempty"`
	Version       string             `json:"version,omitempty"`
	Update        *UpdateReport      `json:"update,omitempty"`

	// RetryFlags go from the failing package to the CLI, which writes them into NextSteps.
	RetryFlags []string `json:"-"`
}

// HostToolsInfo says where Swift macros and package plugins were linked, and why.
type HostToolsInfo struct {
	State  HostToolsState `json:"state" jsonschema:"shared, isolated or unused"`
	Reason string         `json:"reason"`
	Dir    string         `json:"dir,omitempty"`
}

type HostToolsState string

const (
	HostToolsShared   HostToolsState = "shared"
	HostToolsIsolated HostToolsState = "isolated"
	HostToolsUnused   HostToolsState = "unused"
)

// SimulatorSlimInfo says whether the simulator ran without unneeded background services.
type SimulatorSlimInfo struct {
	State    SimulatorSlimState `json:"state" jsonschema:"slim or stock"`
	Reason   string             `json:"reason"`
	Disabled []string           `json:"disabled,omitempty" jsonschema:"Service categories that are completely or partly off. The app cannot use them"`
}

type SimulatorSlimState string

const (
	SimulatorSlim  SimulatorSlimState = "slim"
	SimulatorStock SimulatorSlimState = "stock"
)

type InitReport struct {
	ConfigPath string `json:"config_path"`
	Scheme     string `json:"scheme"`
	Project    string `json:"project,omitempty"`
	Workspace  string `json:"workspace,omitempty"`
	Platform   string `json:"platform"`
}

type UpdateReport struct {
	Path      string `json:"path"`
	Current   string `json:"current" jsonschema:"Version before the update"`
	Target    string `json:"target,omitempty" jsonschema:"The latest release, or the version that was asked for"`
	Available bool   `json:"available" jsonschema:"The target is a version to change to"`
	Changed   bool   `json:"changed"`
}

type SkillReport struct {
	Path    string `json:"path,omitempty"`
	Changed bool   `json:"changed"`
	Text    string `json:"text,omitempty"`
}

func NewResult(operation string) *Result {
	return &Result{
		SchemaVersion: SchemaVersion,
		Operation:     operation,
	}
}

type TargetInfo struct {
	Scheme        string `json:"scheme,omitempty"`
	Package       string `json:"package,omitempty"`
	Platform      string `json:"platform,omitempty"`
	Configuration string `json:"configuration,omitempty"`
	Destination   string `json:"destination,omitempty"`
	Device        string `json:"device,omitempty"`
	XcodeVersion  string `json:"xcode_version,omitempty"`
	DeveloperDir  string `json:"developer_dir,omitempty"`
}

type PathsInfo struct {
	RepoRoot      string `json:"repo_root,omitempty" jsonschema:"Root of the worktree"`
	DerivedData   string `json:"derived_data,omitempty"`
	CASPath       string `json:"cas_path,omitempty"`
	ProductsDir   string `json:"products_dir,omitempty"`
	AppPath       string `json:"app_path,omitempty"`
	ScratchPath   string `json:"scratch_path,omitempty" jsonschema:"SwiftPM scratch folder when [spm] build_dir is cache"`
	RawLogPath    string `json:"raw_log_path,omitempty"`
	LLDBSourceMap string `json:"lldb_source_map,omitempty"`
}

type TimingInfo struct {
	StartedAt  string           `json:"started_at,omitempty"`
	DurationMS int64            `json:"duration_ms" jsonschema:"The whole command, with waited_ms"`
	WaitedMS   int64            `json:"waited_ms,omitempty" jsonschema:"Time in the line for a build slot"`
	PhasesMS   map[string]int64 `json:"phases_ms,omitempty"`
}

type CacheMetrics struct {
	RemarksEnabled bool     `json:"remarks_enabled"`
	Hits           int      `json:"hits"`
	Misses         int      `json:"misses"`
	HitRatePct     *float64 `json:"hit_rate_pct"`
}

type SummaryInfo struct {
	ErrorCount   int `json:"error_count"`
	WarningCount int `json:"warning_count"`
	TestsTotal   int `json:"tests_total"`
	TestsPassed  int `json:"tests_passed"`
	TestsFailed  int `json:"tests_failed"`
	TestsSkipped int `json:"tests_skipped"`

	ErrorsOmitted       int `json:"errors_omitted" jsonschema:"Different errors that are only in the raw log"`
	WarningsOmitted     int `json:"warnings_omitted" jsonschema:"Different warnings that are only in the raw log"`
	FailingTestsOmitted int `json:"failing_tests_omitted"`
}

type Diagnostic struct {
	File    string `json:"file,omitempty"`
	RawFile string `json:"raw_file,omitempty"`
	Line    int    `json:"line,omitempty"`
	Column  int    `json:"column,omitempty"`
	Message string `json:"message"`
	Kind    string `json:"kind"`
	Count   int    `json:"count"`
}

type TestFailure struct {
	Suite      string `json:"suite,omitempty"`
	Name       string `json:"name"`
	Framework  string `json:"framework"`
	File       string `json:"file,omitempty"`
	RawFile    string `json:"raw_file,omitempty"`
	Line       int    `json:"line,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
	Message    string `json:"message,omitempty"`
}

type TestTiming struct {
	Suite      string `json:"suite,omitempty"`
	Name       string `json:"name"`
	DurationMS int64  `json:"duration_ms"`
}

type RunInfo struct {
	PID      int      `json:"pid"`
	BundleID string   `json:"bundle_id,omitempty"`
	Stopped  bool     `json:"stopped,omitempty"`
	LogTail  []string `json:"log_tail,omitempty"`
}

type DryRunInfo struct {
	Command   []string     `json:"command"`
	PrunePlan *CleanReport `json:"prune_plan,omitempty"`
}

type CleanAction struct {
	Path     string `json:"path"`
	Bytes    int64  `json:"bytes"`
	IdleDays int64  `json:"idle_days"`
	Reason   string `json:"reason"`
	Removed  bool   `json:"removed"`
}

type CleanSkip struct {
	Path      string `json:"path"`
	Reason    string `json:"reason"`
	HolderPID int    `json:"holder_pid,omitempty"`
}

type CleanReport struct {
	Root           string        `json:"root"`
	DryRun         bool          `json:"dry_run"`
	FreeBytes      int64         `json:"free_bytes"`
	TotalBytes     int64         `json:"total_bytes"`
	HostToolsBytes int64         `json:"host_tools_bytes"`
	CASBytes       int64         `json:"cas_bytes"`
	FreedBytes     int64         `json:"freed_bytes"`
	Actions        []CleanAction `json:"actions"`
	ActionsOmitted int           `json:"actions_omitted"`
	Skipped        []CleanSkip   `json:"skipped"`
	SkippedOmitted int           `json:"skipped_omitted"`
	Warnings       []string      `json:"warnings,omitempty"`
}

// CacheEntry is one folder in the cache.
type CacheEntry struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	Bytes    int64  `json:"bytes"`
	IdleDays int64  `json:"idle_days"`
	Owned    bool   `json:"owned" jsonschema:"False: super-build did not create the folder and never deletes it"`
	Locked   bool   `json:"locked"`
	Worktree string `json:"worktree,omitempty"`
	Orphaned bool   `json:"orphaned,omitempty" jsonschema:"The worktree does not exist anymore"`
}

type CacheStatusReport struct {
	Root               string       `json:"root"`
	FreeBytes          int64        `json:"free_bytes"`
	TotalDerivedBytes  int64        `json:"total_derived_bytes"`
	DerivedData        []CacheEntry `json:"derived_data"`
	DerivedDataOmitted int          `json:"derived_data_omitted"`
	HostTools          []CacheEntry `json:"host_tools"`
	HostToolsOmitted   int          `json:"host_tools_omitted"`
	CAS                CacheEntry   `json:"cas"`
	LogsBytes          int64        `json:"logs_bytes"`
}

type DoctorCheck struct {
	Name    string `json:"name"`
	Status  string `json:"status" jsonschema:"ok, warn or error"`
	Message string `json:"message"`
	Fix     string `json:"fix,omitempty"`
}

type DoctorReport struct {
	DeveloperDir  string        `json:"developer_dir,omitempty"`
	XcodeVersion  string        `json:"xcode_version,omitempty"`
	XcodePin      string        `json:"xcode_pin,omitempty"`
	CacheRoot     string        `json:"cache_root,omitempty"`
	FreeBytes     int64         `json:"free_bytes"`
	ExtraBuilds   int           `json:"extra_builds" jsonschema:"Extra builds allowed when the Mac has room. 0 = off"`
	MaxPerProject int           `json:"max_per_project" jsonschema:"Places per repository when another project waits. 0 = off"`
	Checks        []DoctorCheck `json:"checks"`
	Slots         *SlotsReport  `json:"slots,omitempty"`
}

// SlotsReport says which builds run on this Mac and which wait for them.
type SlotsReport struct {
	Dir     string    `json:"dir"`
	Limit   int       `json:"limit" jsonschema:"Builds at the same time. 0 = no limit"`
	Running []SlotUse `json:"running"`
	Waiting []SlotUse `json:"waiting" jsonschema:"The next one is first"`
}

type SlotUse struct {
	NoExtra        bool    `json:"no_extra,omitempty" jsonschema:"Requires normal capacity and blocks extra starts while running"`
	NoProjectLimit bool    `json:"no_project_limit,omitempty" jsonschema:"Exempt from the project limit but counted for other builds"`
	Command        string  `json:"command"`
	Project        string  `json:"project" jsonschema:"Name of the worktree folder"`
	PID            int     `json:"pid" jsonschema:"super-build, or the build itself when super-build was killed"`
	Since          string  `json:"since"`
	CI             bool    `json:"ci,omitempty"`
	LimitSec       float64 `json:"limit_sec,omitempty" jsonschema:"Longest time in the slot. The time in line does not count"`
	Reason         string  `json:"reason,omitempty" jsonschema:"Why it needs this time, from --reason"`
}

func (u SlotUse) TurnText() string {
	detail := u.Reason
	if u.LimitSec > 0 {
		if detail != "" {
			detail = ": " + detail
		}
		detail = "limit " + time.Duration(u.LimitSec*float64(time.Second)).String() + detail
	}
	if detail == "" {
		return ""
	}
	return " (" + detail + ")"
}

type SimulatorInfo struct {
	UDID    string `json:"udid"`
	Name    string `json:"name"`
	Runtime string `json:"runtime"`
	State   string `json:"state"`
}

type PhysicalDeviceInfo struct {
	Identifier string `json:"identifier"`
	Name       string `json:"name"`
	Model      string `json:"model,omitempty"`
	OSVersion  string `json:"os_version,omitempty"`
	State      string `json:"state,omitempty"`
}

type SchemeInfo struct {
	Name       string `json:"name"`
	Project    string `json:"project,omitempty"`
	Workspace  string `json:"workspace,omitempty"`
	Platform   string `json:"platform,omitempty" jsonschema:"Empty: not configured, read from the build settings at build time"`
	Configured bool   `json:"configured" jsonschema:"The scheme is in .super-build.toml"`
	Exists     bool   `json:"exists"`
}

type TargetsReport struct {
	DefaultScheme     string               `json:"default_scheme,omitempty"`
	Schemes           []SchemeInfo         `json:"schemes"`
	SchemesOmitted    int                  `json:"schemes_omitted"`
	Packages          []string             `json:"packages"`
	Simulators        []SimulatorInfo      `json:"simulators"`
	SimulatorsOmitted int                  `json:"simulators_omitted"`
	Devices           []PhysicalDeviceInfo `json:"devices"`
}

type StopReport struct {
	PIDs     []int  `json:"pids"`
	BundleID string `json:"bundle_id,omitempty"`
	Stopped  int    `json:"stopped"`
}

// Cap returns the first max items and how many were left out.
func Cap[T any](items []T, max int) ([]T, int) {
	if len(items) <= max {
		return items, 0
	}
	return items[:max], len(items) - max
}
