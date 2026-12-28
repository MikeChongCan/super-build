package model

import (
	"errors"
	"fmt"
)

// ErrorCode is the stable name of a failure in JSON output.
type ErrorCode string

const (
	CodeUsage             ErrorCode = "usage_error"
	CodeConfig            ErrorCode = "config_error"
	CodeConfigExists      ErrorCode = "config_exists"
	CodeSkillExists       ErrorCode = "skill_exists"
	CodeAmbiguous         ErrorCode = "ambiguous"
	CodeProjectNotFound   ErrorCode = "project_not_found"
	CodeSchemeNotFound    ErrorCode = "scheme_not_found"
	CodePackageNotFound   ErrorCode = "package_not_found"
	CodePlatform          ErrorCode = "platform_unsupported"
	CodeSimulatorNotFound ErrorCode = "simulator_not_found"
	CodeXcodeNotFound     ErrorCode = "xcode_not_found"
	CodeToolNotFound      ErrorCode = "tool_not_found"
	CodePathHasSpace      ErrorCode = "path_has_space"
	CodeCacheLayout       ErrorCode = "cache_layout"
	CodeBusy              ErrorCode = "busy"
	CodeSlotTimeout       ErrorCode = "slot_timeout"
	CodeMacroNotTrusted   ErrorCode = "macro_not_trusted"
	CodeBuildFailed       ErrorCode = "build_failed"
	CodeTestFailed        ErrorCode = "test_failed"
	CodeAppNotFound       ErrorCode = "app_not_found"
	CodeRunFailed         ErrorCode = "run_failed"
	CodeStopFailed        ErrorCode = "stop_failed"
	CodeStartFailed       ErrorCode = "start_failed"
	CodeTurnLimit         ErrorCode = "turn_limit"
	CodeTimeout           ErrorCode = "timeout"
	CodeCancelled         ErrorCode = "cancelled"
	CodeLogWriteFailed    ErrorCode = "log_write_failed"
	CodeDoctorFailed      ErrorCode = "doctor_failed"
	CodeJobNotFound       ErrorCode = "job_not_found"
	CodeBinaryChanged     ErrorCode = "binary_changed"
	CodeUpdateFailed      ErrorCode = "update_failed"
	CodeChild             ErrorCode = "child_error"
	CodeInternal          ErrorCode = "internal_error"
)

// ChildExitCode marks an error whose exit code is the one of xcodebuild, swift or the launcher.
const ChildExitCode = -1

// ErrorInfo describes one error code for `super-build schema`.
type ErrorInfo struct {
	Code        ErrorCode `json:"code"`
	ExitCode    int       `json:"exit_code" jsonschema:"-1 means: the exit code of the child process"`
	Description string    `json:"description"`
	// NextSteps are used when the place that failed has no more exact ones.
	NextSteps []string `json:"default_next_steps"`
}

// ErrorInfos is the complete list of error codes.
var ErrorInfos = []ErrorInfo{
	{CodeUsage, ExitUsage, "A flag, argument or environment variable is not valid.", []string{"super-build schema"}},
	{CodeConfig, ExitUsage, "A config file is not valid.", []string{"super-build schema"}},
	{CodeConfigExists, ExitUsage, "`init` found a .super-build.toml and did not change it.", []string{"super-build init --force"}},
	{CodeSkillExists, ExitUsage, "The skill file exists and has different text.", []string{"super-build skill install --force"}},
	{CodeAmbiguous, ExitUsage, "More than one project, scheme, platform, package or device matches. `candidates` lists them.", []string{"super-build targets list"}},
	{CodeProjectNotFound, ExitUsage, "The repository, project or workspace does not exist.", []string{"super-build targets list"}},
	{CodeSchemeNotFound, ExitUsage, "No project has this scheme.", []string{"super-build targets list"}},
	{CodePackageNotFound, ExitUsage, "The SwiftPM package does not exist.", []string{"super-build targets list"}},
	{CodePlatform, ExitUsage, "The platform is not known, or super-build does not support it.", []string{"super-build targets list"}},
	{CodeSimulatorNotFound, ExitUsage, "No simulator or device matches.", []string{"super-build targets list"}},
	{CodeXcodeNotFound, ExitUsage, "No usable Xcode.", []string{"super-build doctor"}},
	{CodeToolNotFound, ExitUsage, "A program that this command needs is not in PATH, for example swift or xtool.", []string{"super-build doctor"}},
	{CodePathHasSpace, ExitUsage, "A path has a space, and path mapping cannot work with spaces.", []string{"Move the worktree to a path without spaces, or set `prefix_mapping = false` for the scheme in .super-build.toml"}},
	{CodeCacheLayout, ExitUsage, "Cache folders overlap, or the cache folder cannot be used.", []string{"super-build doctor"}},
	{CodeBusy, ExitLockBusy, "Another super-build process uses the same folder.", []string{"Wait for the other run to finish, then run the same command again"}},
	{CodeSlotTimeout, ExitLockBusy, "Other builds used all build slots for longer than --wait-timeout. Nothing was built.", []string{"Run the same command again with a larger --wait-timeout, or without it", "super-build doctor"}},
	{CodeMacroNotTrusted, ChildExitCode, "Xcode needs approval for a Swift macro or package plugin.", nil},
	{CodeBuildFailed, ChildExitCode, "The build failed.", nil},
	{CodeTestFailed, ChildExitCode, "A test failed, or the test build failed.", nil},
	{CodeAppNotFound, ExitFailure, "The built app does not exist.", []string{"super-build xcode build"}},
	{CodeRunFailed, ChildExitCode, "The app did not start.", nil},
	{CodeStopFailed, ExitFailure, "The app did not stop.", []string{"super-build app stop --pid PID"}},
	{CodeStartFailed, ExitUsage, "A child process did not start.", []string{"super-build doctor"}},
	{CodeTurnLimit, ExitTurnLimit, "The command did not finish within this Mac’s limit for one turn.", TurnSteps()},
	{CodeTimeout, ExitTimeout, "The command took longer than its limit and was stopped.", []string{"Run the same command again with a larger --timeout"}},
	{CodeCancelled, ChildExitCode, "The command was stopped by a signal or a cancel request.", []string{"Run the same command again"}},
	{CodeLogWriteFailed, ExitFailure, "The build finished, but its raw log is not complete.", []string{"super-build cache clean"}},
	{CodeDoctorFailed, ExitFailure, "`doctor` found a problem that stops builds.", []string{"super-build doctor"}},
	{CodeJobNotFound, ExitUsage, "The MCP server has no job with this id.", []string{"Start a new job with the job_start tool"}},
	{CodeBinaryChanged, ExitFailure, "The super-build binary changed while its MCP server ran.", []string{"Restart the super-build MCP server in your client"}},
	{CodeUpdateFailed, ExitFailure, "`update` could not install the release, or the new binary does not work. `update.changed` says whether the file is new.", []string{"Read `message`, fix the problem, then run: super-build update", "Or install by hand: https://github.com/MikeChongCan/super-build#install"}},
	{CodeChild, ChildExitCode, "A child super-build process ended without a JSON result.", []string{"super-build doctor"}},
	{CodeInternal, ExitFailure, "An unexpected error, for example a file system error.", []string{"super-build doctor"}},
}

// LookupError returns the description of code.
func LookupError(code ErrorCode) (ErrorInfo, bool) {
	for _, info := range ErrorInfos {
		if info.Code == code {
			return info, true
		}
	}
	return ErrorInfo{}, false
}

// Candidate is one way to make an ambiguous command exact.
type Candidate struct {
	Scheme    string `json:"scheme,omitempty"`
	Project   string `json:"project,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	Platform  string `json:"platform,omitempty"`
	Package   string `json:"package,omitempty"`
	Device    string `json:"device,omitempty" jsonschema:"Identifier of an iPhone or iPad"`
	AppPath   string `json:"app_path,omitempty" jsonschema:"Path of an .app that the scheme builds"`
}

// Flags returns the command-line flags that select the candidate.
func (c Candidate) Flags() []string {
	var out []string
	for _, f := range [][2]string{{"--scheme", c.Scheme}, {"--project", c.Project}, {"--workspace", c.Workspace}, {"--platform", c.Platform}, {"--package", c.Package}, {"--device", c.Device}, {"--app-path", c.AppPath}} {
		if f[1] != "" {
			out = append(out, f[0], f[1])
		}
	}
	return out
}

// Error is a failure with everything that a caller needs to fix it.
type Error struct {
	Code       ErrorCode
	Message    string
	NextSteps  []string
	Candidates []Candidate
	// RetryFlags are flags that fix the problem when they are added to the same command.
	// The CLI turns them into an exact command.
	RetryFlags []string
	// ExitCode overrides the exit code of Code when it is not zero.
	ExitCode int
}

func (e *Error) Error() string { return e.Message }

// Errorf makes an Error with a formatted message.
func Errorf(code ErrorCode, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// Steps sets the next steps and returns e.
func (e *Error) Steps(steps ...string) *Error {
	e.NextSteps = steps
	return e
}

// Fail records err in r. An error without a code becomes internal_error.
func (r *Result) Fail(err error) *Result {
	var e *Error
	if !errors.As(err, &e) {
		e = &Error{Code: CodeInternal, Message: err.Error()}
	}
	info, _ := LookupError(e.Code)
	r.OK = false
	r.ErrorCode = e.Code
	r.Message = e.Message
	r.Candidates = e.Candidates
	r.RetryFlags = e.RetryFlags
	r.NextSteps = e.NextSteps
	if len(r.NextSteps) == 0 {
		r.NextSteps = info.NextSteps
	}
	switch {
	case e.ExitCode != 0:
		r.ExitCode = e.ExitCode
	case info.ExitCode > 0:
		r.ExitCode = info.ExitCode
	case r.ExitCode == 0:
		r.ExitCode = ExitFailure
	}
	return r
}

const LongerTurn = `--timeout 90m --reason "why it cannot be split"`

func TurnSteps() []string {
	return []string{"Split the work into steps and join the line again for each step", "For a longer turn, use " + LongerTurn}
}
