// Package cli defines the commands. Every command returns one model.Result, and this file prints it.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/proc"
	"github.com/MikeChongCan/super-build/internal/render"
	"github.com/MikeChongCan/super-build/internal/update"
	"github.com/MikeChongCan/super-build/internal/version"
	"github.com/MikeChongCan/super-build/internal/xcode"
)

// Options connect the CLI to the process around it.
type Options struct {
	// RunMCP runs the MCP server. The mcpserver package starts this CLI as a child process, so it
	// comes from main and not from an import.
	RunMCP func(ctx context.Context) error
	// StdoutIsTTY selects text as the default format. Agents and pipes get JSON.
	StdoutIsTTY bool
	// Self is the path of this binary. Builds start it again for the cleanup in the background.
	Self string
}

type app struct {
	parent context.Context // before signal cancellation, for commands that forward signals
	opts   Options
	args   []string
	stdout io.Writer
	stderr io.Writer

	format      string
	asJSON      bool
	repo        string
	timeout     string
	reason      string
	waitTimeout string
	alone       bool

	exitCode int
}

// Execute runs one command and returns the exit code of the process.
func Execute(ctx context.Context, args []string, stdout, stderr io.Writer, opts Options) int {
	a := &app{parent: ctx, opts: opts, args: args, stdout: stdout, stderr: stderr}
	ctx, stop := proc.WithSignalContext(ctx)
	defer stop()
	root := a.root()
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)
	if cmd, err := root.ExecuteContextC(ctx); err != nil {
		e := model.Errorf(model.CodeUsage, "%v", err).Steps(cmd.CommandPath() + " --help")
		a.finish(model.NewResult("cli").Fail(e))
	}
	return a.exitCode
}

func (a *app) root() *cobra.Command {
	root := &cobra.Command{
		Use:   "super-build",
		Short: "Build one Xcode project in many git worktrees with one compilation cache",
		Long: `Build one Xcode project in many git worktrees with one compilation cache.

Output is text on a terminal and one JSON document everywhere else. No command waits for input.
Agents: run "super-build skill" for the workflow and "super-build schema" for all details.`,
		SilenceUsage:      true,
		SilenceErrors:     true,
		CompletionOptions: cobra.CompletionOptions{DisableDefaultCmd: true},
	}
	f := root.PersistentFlags()
	f.StringVar(&a.format, "format", "", "output format: text or json (default: text on a terminal, else json)")
	f.BoolVar(&a.asJSON, "json", false, "same as --format json")
	f.StringVar(&a.repo, "repo", "", "folder in the git worktree to use (default: current folder)")
	f.StringVar(&a.timeout, "timeout", "", "stop the command after this time (e.g. 20m, 120s or 120), excluding the wait for a slot")
	f.StringVar(&a.reason, "reason", "", "show why this turn needs more time in the build line (up to 200 characters)")
	f.StringVar(&a.waitTimeout, "wait-timeout", "", "give up when no build slot is free after this time (default: no limit)")
	f.BoolVar(&a.alone, "alone", false, "run with no other builds (positive --timeout, then the project limit for spm test, otherwise 30m)")
	root.PersistentPreRunE = func(*cobra.Command, []string) error {
		if a.format != "" && a.format != "text" && a.format != "json" {
			return fmt.Errorf("--format %q is not text or json", a.format)
		}
		return nil
	}
	root.AddCommand(
		a.initCmd(), a.xcodeCmd(), a.spmCmd(), a.xtoolCmd(), a.slotCmd(), a.targetsCmd(), a.appCmd(), a.cacheCmd(), a.doctorCmd(),
		a.schemaCmd(), a.skillCmd(), a.mcpCmd(), a.versionCmd(), a.updateCmd(),
	)
	for _, cmd := range root.Commands() {
		if cmd.HasSubCommands() && cmd.RunE == nil {
			needAction(cmd)
		}
	}
	return root
}

// needAction makes a command group fail without a known action. cobra prints the help text then
// and exits with 0, which looks like a success without a result.
func needAction(group *cobra.Command) {
	var actions []string
	for _, c := range group.Commands() {
		actions = append(actions, c.Name())
	}
	group.FParseErrWhitelist.UnknownFlags = true // the wrong action is the error, not its flags
	group.RunE = func(cmd *cobra.Command, args []string) error {
		problem := "needs an action"
		if len(args) > 0 {
			problem = fmt.Sprintf("has no action %q", args[0])
		}
		return fmt.Errorf("%s %s; use one of: %s", cmd.CommandPath(), problem, strings.Join(actions, ", "))
	}
}

func (a *app) json() bool {
	return a.asJSON || a.format == "json" || a.format == "" && !a.opts.StdoutIsTTY
}

// finish prints the result and records the exit code.
func (a *app) finish(r *model.Result) {
	a.addRetries(r)
	a.exitCode = r.ExitCode
	if a.json() {
		writeJSON(a.stdout, r)
		return
	}
	text := render.Text(r)
	if r.OK {
		_, _ = io.WriteString(a.stdout, text)
	} else {
		_, _ = io.WriteString(a.stderr, text)
	}
}

func writeJSON(w io.Writer, v any) {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

// work makes a cobra function from a function that returns a result.
func (a *app) work(operation string, f func(cmd *cobra.Command, args []string) (*model.Result, error)) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		start := time.Now()
		r, err := f(cmd, args)
		if err != nil {
			r = model.NewResult(operation).Fail(err)
		}
		if r == nil {
			return nil // slot already passed through the command’s output and exit code
		}
		if r.Timing == nil {
			r.Timing = &model.TimingInfo{StartedAt: start.Format(time.RFC3339), DurationMS: time.Since(start).Milliseconds()}
		}
		a.finish(r)
		return nil
	}
}

func (a *app) env() (*xcode.Env, error) {
	s, err := config.Load()
	if err != nil {
		return nil, err
	}
	env, err := xcode.Load(s, a.repo)
	if err != nil {
		return nil, err
	}
	env.Self = a.opts.Self
	return env, nil
}

func (a *app) duration(flag, value string) (time.Duration, error) {
	d, err := config.ParseDuration(value)
	if err != nil {
		return 0, model.Errorf(model.CodeUsage, "%s: %v", flag, err)
	}
	return d, nil
}

// onlyAfterDash allows extra arguments only after "--", so a forgotten flag is an error.
func onlyAfterDash(cmd *cobra.Command, args []string) error {
	n := cmd.ArgsLenAtDash()
	if n < 0 {
		n = len(args)
	}
	if n > 0 {
		return fmt.Errorf("unexpected argument %q; put arguments for the child command after --", args[0])
	}
	return nil
}

const (
	maxCandidates = 50
	maxRetries    = 10
)

// addRetries turns candidates and retry flags into complete commands: the command of the user with
// the missing flags.
func (a *app) addRetries(r *model.Result) {
	var retries []string
	for _, c := range r.Candidates {
		retries = append(retries, a.retry(c.Flags()))
	}
	if n := len(retries); n > maxRetries {
		retries = append(retries[:maxRetries], fmt.Sprintf("%d more: see `candidates`", n-maxRetries))
	}
	if n := len(r.Candidates); n > maxCandidates {
		r.Candidates = r.Candidates[:maxCandidates]
		r.Message += fmt.Sprintf(" (the first %d of %d candidates are listed)", maxCandidates, n)
	}
	if len(r.RetryFlags) > 0 {
		retries = append(retries, a.retry(r.RetryFlags))
	}
	if len(retries) > 0 && len(r.Candidates) > 0 {
		r.NextSteps = retries // exact commands replace the default step
		return
	}
	r.NextSteps = append(r.NextSteps, retries...)
}

// retry returns the command line of this process with other flags. A flag in both gets the new value.
func (a *app) retry(flags []string) string {
	replaced := map[string]bool{}
	for _, f := range flags {
		if strings.HasPrefix(f, "--") {
			replaced[f] = true
		}
	}
	if replaced["--project"] || replaced["--workspace"] {
		replaced["--project"], replaced["--workspace"] = true, true
	}
	own, rest := a.args, []string(nil)
	for i, arg := range a.args {
		if arg == "--" {
			own, rest = a.args[:i], a.args[i:]
			break
		}
	}
	out := []string{"super-build"}
	for i := 0; i < len(own); i++ {
		name, _, hasValue := strings.Cut(own[i], "=")
		if replaced[name] {
			if !hasValue && i+1 < len(own) && !strings.HasPrefix(own[i+1], "--") {
				i++
			}
			continue
		}
		if replaced["--app-path"] && own[i] == "app-path" && i > 0 && own[i-1] == "xcode" {
			out = append(out, "run") // only `run` can take the app
			continue
		}
		out = append(out, own[i])
	}
	out = append(append(out, flags...), rest...)
	for i, arg := range out {
		out[i] = shellQuote(arg)
	}
	return strings.Join(out, " ")
}

var safeWord = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

func shellQuote(s string) string {
	if safeWord.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (a *app) versionCmd() *cobra.Command {
	return &cobra.Command{
		Use: "version", Short: "Print the version", Args: cobra.NoArgs,
		RunE: a.work("version", func(*cobra.Command, []string) (*model.Result, error) {
			r := model.NewResult("version")
			r.OK, r.Version = true, version.String()
			return r, nil
		}),
	}
}

// updateTimeout is enough for a slow network, and ends a connection that hangs.
const updateTimeout = 5 * time.Minute

func (a *app) updateCmd() *cobra.Command {
	req := update.Request{Self: a.opts.Self, Current: version.String()}
	cmd := &cobra.Command{
		Use: "update [VERSION]", Short: "Replace this super-build with the latest release", Args: cobra.MaximumNArgs(1),
		Long: `Replace this super-build with the latest release from GitHub, or with VERSION.

It checks the SHA-256 of the download first. Builds that run now are not disturbed. Only a VERSION
argument can install an older release.`,
		RunE: a.work("update", func(c *cobra.Command, args []string) (*model.Result, error) {
			limit, err := a.duration("--timeout", a.timeout)
			if err != nil {
				return nil, err
			}
			if limit == 0 {
				limit = updateTimeout
			}
			ctx, cancel := context.WithTimeout(c.Context(), limit)
			defer cancel()
			if len(args) > 0 {
				req.Version = args[0]
			}
			r := model.NewResult("update")
			r.Update, err = update.Run(ctx, req)
			if err != nil {
				return r.Fail(err), nil
			}
			r.OK, r.Message = true, update.Message(r.Update)
			if r.Update.Changed {
				r.Hints = append(r.Hints, "Projects with their own copy of the skill: run super-build skill install --force there")
			}
			return r, nil
		}),
	}
	cmd.Flags().BoolVar(&req.Check, "check", false, "only say if there is a new release")
	cmd.Flags().BoolVar(&req.Force, "force", false, "also replace a build from source, or install the same version again")
	return cmd
}

func (a *app) mcpCmd() *cobra.Command {
	return &cobra.Command{
		Use: "mcp", Short: "Run the MCP server on stdin and stdout", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// stdout belongs to the protocol, so an error goes only to stderr.
			if err := a.opts.RunMCP(cmd.Context()); err != nil && !errors.Is(err, context.Canceled) {
				fmt.Fprintln(a.stderr, "super-build:", err)
				a.exitCode = model.ExitFailure
			}
			return nil
		},
	}
}
