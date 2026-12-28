// Package doctor checks the Mac and lists what can be built.
package doctor

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/MikeChongCan/super-build/internal/cache"
	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/device"
	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/slots"
	"github.com/MikeChongCan/super-build/internal/spm"
	"github.com/MikeChongCan/super-build/internal/xcode"
)

// Run checks everything that a build needs. It continues after a problem, so one call shows all.
func Run(repo string, getenv func(string) string) *model.Result {
	res := model.NewResult("doctor")
	rep := &model.DoctorReport{Checks: []model.DoctorCheck{}}
	res.Doctor = rep
	add := func(name string, err error, ok string) bool {
		c := model.DoctorCheck{Name: name, Status: "ok", Message: ok}
		if err != nil {
			c.Status, c.Message = "error", err.Error()
			var e *model.Error
			if errors.As(err, &e) && len(e.NextSteps) > 0 {
				c.Fix = strings.Join(e.NextSteps, "; or: ")
			}
		}
		rep.Checks = append(rep.Checks, c)
		return err == nil
	}

	settings, err := config.LoadSettings(getenv)
	rep.ExtraBuilds, rep.MaxPerProject = settings.ExtraBuilds, settings.MaxPerProject
	if err == nil && len(settings.Warnings) > 0 {
		rep.Checks = append(rep.Checks, model.DoctorCheck{
			Name:    "user_config",
			Status:  "warn",
			Message: strings.Join(settings.Warnings, "; "),
			Fix:     "Check " + config.UserFile(getenv) + " with super-build schema, or update super-build",
		})
	} else {
		add("user_config", err, config.UserFile(getenv)+" and the SUPER_BUILD_ variables are valid")
	}
	rep.CacheRoot = settings.CacheRoot
	env, err := xcode.LoadMachine(settings)
	if add("cache_folders", err, settings.CacheRoot) {
		if env.RepoRoot, err = xcode.ResolveRepoRoot(repo); err != nil {
			rep.Checks = append(rep.Checks, model.DoctorCheck{Name: "repository", Status: "warn", Message: err.Error()})
		} else {
			project, err := config.LoadProject(env.RepoRoot)
			message := config.ProjectFile + " is valid"
			if _, serr := os.Stat(filepath.Join(env.RepoRoot, config.ProjectFile)); serr != nil {
				message = "no " + config.ProjectFile + "; super-build finds the project itself"
			}
			if add("project_config", err, message) {
				env.Project = project
			}
			if strings.Contains(env.RepoRoot, " ") {
				rep.Checks = append(rep.Checks, model.DoctorCheck{
					Name: "worktree_path", Status: "warn", Message: "the path has a space: " + env.RepoRoot,
					Fix: "Move the worktree, or set prefix_mapping = false for the scheme",
				})
			}
		}
		if config.HasXcode() || settings.DeveloperDir != "" {
			checkXcode(env, rep, add)
		} else {
			rep.Checks = append(rep.Checks,
				toolCheck("swift", "error", "Install Swift: https://www.swift.org/install/linux/"),
				toolCheck("xtool", "warn", "Only for iOS apps: install xtool from https://xtool.sh, then run xtool setup"))
		}
	}

	rep.FreeBytes = cache.DiskFree(settings.CacheRoot)
	disk := model.DoctorCheck{Name: "disk", Status: "ok", Message: fmt.Sprintf("%d GB free", rep.FreeBytes>>30)}
	if rep.FreeBytes>>30 < int64(settings.Limits.MinFreeGB) {
		disk.Status, disk.Fix = "warn", "super-build cache clean"
		disk.Message += fmt.Sprintf(", and min_free_gb is %d, so every build cleans the cache", settings.Limits.MinFreeGB)
	}
	rep.Checks = append(rep.Checks, disk)

	if settings.SlimSimulators && config.HasXcode() {
		slim := model.DoctorCheck{Name: "simulator_slim", Status: "ok", Message: "xcode test and xcode run slim simulators with simslim"}
		if _, err := exec.LookPath("simslim"); err != nil {
			slim.Status, slim.Message = "warn", xcode.SlimMissing
			slim.Fix = "brew install mobai-app/tap/simslim"
		}
		rep.Checks = append(rep.Checks, slim)
	}

	builds := model.DoctorCheck{Name: "build_slots", Status: "ok", Message: "no limit for parallel builds"}
	if settings.MaxBuilds > 0 {
		var err error
		rep.Slots, err = slots.Status(context.Background(), settings.SlotsDir, settings.MaxBuilds)
		builds.Message = fmt.Sprintf("%d of %d in use, %d waiting", len(rep.Slots.Running), settings.MaxBuilds, len(rep.Slots.Waiting))
		if err != nil {
			builds.Status, builds.Message = "warn", "builds run without a limit: "+err.Error()
			builds.Fix = "Make " + settings.SlotsDir + " writable, or set SUPER_BUILD_SLOTS_DIR"
		}
	}
	builds.Message += fmt.Sprintf("; extra builds: %d, max per project: %d", settings.ExtraBuilds, settings.MaxPerProject)
	if settings.MaxBuilds == 0 {
		builds.Message += " (ignored without a parallel limit)"
	}
	rep.Checks = append(rep.Checks, builds)

	var steps []string
	problems := 0
	for _, c := range rep.Checks {
		if c.Status == "error" {
			problems++
			if c.Fix != "" {
				steps = append(steps, c.Fix)
			}
		}
	}
	if problems > 0 {
		return res.Fail(model.Errorf(model.CodeDoctorFailed, "%d checks failed", problems).Steps(steps...))
	}
	res.OK = true
	return res
}

func checkXcode(env *xcode.Env, rep *model.DoctorReport, add func(name string, err error, ok string) bool) {
	sel, err := xcode.SelectXcode(env)
	rep.XcodePin = sel.Pin
	if add("xcode", err, fmt.Sprintf("Xcode %s (%s) at %s", sel.Version, sel.Build, sel.DeveloperDir)) {
		rep.DeveloperDir, rep.XcodeVersion = sel.DeveloperDir, sel.Version
		if sel.Outdated() {
			rep.Checks = append(rep.Checks, model.DoctorCheck{
				Name: "xcode_version", Status: "error",
				Message: fmt.Sprintf("Xcode %s does not have all compilation cache settings", sel.Version),
				Fix:     fmt.Sprintf("Install Xcode %d or newer", xcode.MinXcodeMajor),
			})
		}
	}
}

// toolCheck looks for a program. problem is the status when it is missing.
func toolCheck(name, problem, fix string) model.DoctorCheck {
	path, err := exec.LookPath(name)
	if err != nil {
		return model.DoctorCheck{Name: name, Status: problem, Message: name + " is not in PATH", Fix: fix}
	}
	return model.DoctorCheck{Name: name, Status: "ok", Message: path}
}

const maxListed = 50

// ListTargets returns the schemes, packages, simulators and devices.
func ListTargets(ctx context.Context, env *xcode.Env) *model.TargetsReport {
	rep := &model.TargetsReport{
		DefaultScheme: env.Project.DefaultScheme,
		Schemes:       []model.SchemeInfo{},
		Packages:      spm.ListPackages(env),
		Simulators:    []model.SimulatorInfo{},
		Devices:       []model.PhysicalDeviceInfo{},
	}
	configured := env.Project.Schemes
	for _, name := range slices.Sorted(maps.Keys(configured)) {
		s := configured[name]
		info := model.SchemeInfo{Name: name, Project: s.Project, Workspace: s.Workspace, Platform: s.Platform, Configured: true}
		if t, err := xcode.ResolveTarget(env, xcode.TargetRequest{Scheme: name}); err == nil {
			info.Exists = true
			if t.Workspace {
				info.Workspace = t.Rel
			} else {
				info.Project = t.Rel
			}
		}
		rep.Schemes = append(rep.Schemes, info)
	}
	for _, c := range xcode.Discover(env.RepoRoot) {
		for _, name := range c.Schemes() {
			info := model.SchemeInfo{Name: name, Exists: true}
			if c.Workspace {
				info.Workspace = c.Rel
			} else {
				info.Project = c.Rel
			}
			if !slices.ContainsFunc(rep.Schemes, func(s model.SchemeInfo) bool {
				return s.Name == name && s.Project == info.Project && s.Workspace == info.Workspace
			}) {
				rep.Schemes = append(rep.Schemes, info)
			}
		}
	}
	rep.Schemes, rep.SchemesOmitted = model.Cap(rep.Schemes, maxListed)

	// Simulators and devices are extra information: without a usable Xcode the lists stay empty.
	if sel, err := xcode.SelectXcode(env); err == nil {
		if sims, err := xcode.ListSimulators(ctx, sel.DeveloperDir); err == nil && sims != nil {
			rep.Simulators, rep.SimulatorsOmitted = model.Cap(sims, maxListed)
		}
		if devices, err := device.ListPhysicalDevices(ctx, sel.DeveloperDir); err == nil && devices != nil {
			rep.Devices = devices
		}
	}
	return rep
}
