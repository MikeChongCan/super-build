// Package render prints a result as text for people.
package render

import (
	"fmt"
	"strings"

	"github.com/MikeChongCan/super-build/internal/model"
)

type printer struct{ strings.Builder }

func (p *printer) line(format string, args ...any) { fmt.Fprintf(p, format+"\n", args...) }

func (p *printer) omitted(n int, what string) {
	if n > 0 {
		p.line("… and %d more %s", n, what)
	}
}

// Text returns the result as plain text. Problems come first.
func Text(r *model.Result) string {
	p := &printer{}
	problems(p, r)
	switch {
	case r.DryRun != nil:
		for _, a := range r.DryRun.Command {
			p.line("%s", a)
		}
		if r.DryRun.PrunePlan != nil {
			clean(p, r.DryRun.PrunePlan)
		}
	case r.CacheStatus != nil:
		status(p, r.CacheStatus)
	case r.CleanReport != nil:
		clean(p, r.CleanReport)
	case r.Targets != nil:
		targets(p, r.Targets)
	case r.Doctor != nil:
		for _, c := range r.Doctor.Checks {
			p.line("[%s] %s: %s", c.Status, c.Name, c.Message)
			if c.Fix != "" {
				p.line("    fix: %s", c.Fix)
			}
		}
		if s := r.Doctor.Slots; s != nil {
			slotUses(p, "running", s.Running)
			slotUses(p, "waiting", s.Waiting)
		}
	case r.Operation == "xcode_app_path" && r.OK:
		return r.Paths.AppPath + "\n" // only the path, for use in $(…)
	case r.Version != "":
		return r.Version + "\n"
	case r.Skill != nil && r.Skill.Text != "":
		return r.Skill.Text
	case r.Stop != nil:
		p.line("stopped %d processes", r.Stop.Stopped)
	default:
		build(p, r)
	}
	for _, h := range r.Hints {
		p.line("hint: %s", h)
	}
	if !r.OK {
		p.line("error: %s (%s, exit %d)", r.Message, r.ErrorCode, r.ExitCode)
		for _, s := range r.NextSteps {
			p.line("  next: %s", s)
		}
	} else if r.Message != "" {
		p.line("%s", r.Message)
	}
	return p.String()
}

func location(file string, line, column int) string {
	switch {
	case file == "":
		return ""
	case line == 0:
		return file + ": "
	case column == 0:
		return fmt.Sprintf("%s:%d: ", file, line)
	}
	return fmt.Sprintf("%s:%d:%d: ", file, line, column)
}

func problems(p *printer, r *model.Result) {
	sum := r.Summary
	if sum == nil {
		sum = &model.SummaryInfo{}
	}
	diagnostics := func(mark string, list []model.Diagnostic) {
		for _, d := range list {
			times := ""
			if d.Count > 1 {
				times = fmt.Sprintf(" (x%d)", d.Count)
			}
			p.line("%s %s%s%s", mark, location(d.File, d.Line, d.Column), d.Message, times)
		}
	}
	diagnostics("✖", r.Errors)
	p.omitted(sum.ErrorsOmitted, "errors in the raw log")
	for _, t := range r.FailingTests {
		name := t.Name
		if t.Suite != "" {
			name = t.Suite + "." + t.Name
		}
		p.line("✘ %s: %s%s", name, location(t.File, t.Line, 0), t.Message)
	}
	p.omitted(sum.FailingTestsOmitted, "failed tests in the raw log")
	diagnostics("⚠", r.Warnings)
	p.omitted(sum.WarningsOmitted, "warnings in the raw log")
	for _, l := range r.Tail {
		p.line("%s", l)
	}
}

func build(p *printer, r *model.Result) {
	if r.OK && r.Message == "" {
		p.line("ok: %s", r.Operation)
	}
	if s := r.Summary; s != nil && s.TestsTotal > 0 {
		p.line("tests: %d passed, %d failed, %d skipped", s.TestsPassed, s.TestsFailed, s.TestsSkipped)
	}
	if c := r.Cache; c != nil && c.HitRatePct != nil {
		p.line("cache: %.1f %% hits (%d of %d tasks)", *c.HitRatePct, c.Hits, c.Hits+c.Misses)
	}
	if h := r.HostTools; h != nil {
		p.line("host tools: %s (%s)", h.State, h.Reason)
	}
	if s := r.SimulatorSlim; s != nil {
		p.line("simulator: %s (%s)", s.State, s.Reason)
	}
	if r.Paths != nil {
		for _, f := range [][2]string{{"app", r.Paths.AppPath}, {"products", r.Paths.ProductsDir}, {"scratch", r.Paths.ScratchPath}, {"log", r.Paths.RawLogPath}} {
			if f[1] != "" {
				p.line("%s: %s", f[0], f[1])
			}
		}
		if r.OK && r.Paths.LLDBSourceMap != "" {
			p.line("lldb: %s", r.Paths.LLDBSourceMap)
		}
	}
	if r.Run != nil {
		p.line("pid: %d", r.Run.PID)
		for _, l := range r.Run.LogTail {
			p.line("%s", l)
		}
	}
	if r.Timing != nil && r.Paths != nil {
		waited := ""
		if ms := r.Timing.WaitedMS; ms > 0 {
			waited = fmt.Sprintf(", %.1f s of it in line for a build slot", float64(ms)/1000)
		}
		p.line("time: %.1f s%s", float64(r.Timing.DurationMS)/1000, waited)
	}
}

func slotUses(p *printer, state string, uses []model.SlotUse) {
	for _, u := range uses {
		details := ""
		if u.CI {
			details += ", CI"
		}
		if u.NoExtra {
			details += ", no extra builds"
		}
		if u.NoProjectLimit {
			details += ", no project limit"
		}
		p.line("  %s: %s in %s (pid %d, since %s%s)%s", state, u.Command, u.Project, u.PID, u.Since, details, u.TurnText())
	}
}

func size(bytes int64) string {
	if bytes >= 1<<30 {
		return fmt.Sprintf("%.1f GB", float64(bytes)/(1<<30))
	}
	return fmt.Sprintf("%d MB", bytes>>20)
}

func status(p *printer, s *model.CacheStatusReport) {
	entry := func(e model.CacheEntry) {
		var notes []string
		for _, n := range []struct {
			show bool
			text string
		}{{e.Locked, "in use"}, {e.Orphaned, "worktree deleted"}, {!e.Owned, "not managed"}} {
			if n.show {
				notes = append(notes, n.text)
			}
		}
		p.line("  %-50s %8s  idle %d d  %s", e.Name, size(e.Bytes), e.IdleDays, strings.Join(notes, ", "))
	}
	p.line("root: %s (%s free)", s.Root, size(s.FreeBytes))
	p.line("compilation cache: %s (%s)", s.CAS.Path, size(s.CAS.Bytes))
	p.line("logs: %s", size(s.LogsBytes))
	p.line("DerivedData: %d folders, %s", len(s.DerivedData)+s.DerivedDataOmitted, size(s.TotalDerivedBytes))
	for _, e := range s.DerivedData {
		entry(e)
	}
	p.omitted(s.DerivedDataOmitted, "folders")
	p.line("shared host tools: %d folders", len(s.HostTools)+s.HostToolsOmitted)
	for _, e := range s.HostTools {
		entry(e)
	}
	p.omitted(s.HostToolsOmitted, "folders")
}

func clean(p *printer, c *model.CleanReport) {
	verb := "deleted"
	if c.DryRun {
		verb = "would delete"
	}
	for _, a := range c.Actions {
		p.line("%s %s (%s, idle %d d, %s)", verb, a.Path, size(a.Bytes), a.IdleDays, a.Reason)
	}
	p.omitted(c.ActionsOmitted, "items")
	for _, s := range c.Skipped {
		p.line("kept %s (%s)", s.Path, s.Reason)
	}
	p.omitted(c.SkippedOmitted, "items")
	for _, w := range c.Warnings {
		p.line("warning: %s", w)
	}
	p.line("%s %s; %s free", verb, size(c.FreedBytes), size(c.FreeBytes))
}

func targets(p *printer, t *model.TargetsReport) {
	p.line("schemes:")
	for _, s := range t.Schemes {
		var notes []string
		if s.Platform != "" {
			notes = append(notes, s.Platform)
		}
		if s.Name == t.DefaultScheme {
			notes = append(notes, "default")
		}
		if !s.Exists {
			notes = append(notes, "missing")
		}
		p.line("  %s  %s%s  %s", s.Name, s.Project, s.Workspace, strings.Join(notes, ", "))
	}
	p.omitted(t.SchemesOmitted, "schemes")
	p.line("packages: %s", strings.Join(t.Packages, ", "))
	p.line("simulators:")
	for _, s := range t.Simulators {
		p.line("  %s  %s  %s  %s", s.Name, s.Runtime, s.State, s.UDID)
	}
	p.omitted(t.SimulatorsOmitted, "simulators")
	p.line("devices:")
	for _, d := range t.Devices {
		p.line("  %s  %s %s  %s  %s", d.Name, d.Model, d.OSVersion, d.State, d.Identifier)
	}
}
