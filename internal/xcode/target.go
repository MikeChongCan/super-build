package xcode

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/paths"
)

// TargetRequest is what the caller asked for. Every field can be empty.
type TargetRequest struct {
	Scheme    string
	Project   string
	Workspace string
	Platform  string
}

// Target is one exact scheme of one exact project.
type Target struct {
	Container
	Scheme   string
	Platform string // empty: not configured
	Config   config.Scheme
}

func (c Container) candidate(scheme, platform string) model.Candidate {
	cand := model.Candidate{Scheme: scheme, Platform: platform}
	if c.Workspace {
		cand.Workspace = c.Rel
	} else {
		cand.Project = c.Rel
	}
	return cand
}

// ResolveTarget finds the scheme and its project: flags first, then the project config, then the
// files in the repository. It never guesses: more than one match is an error with all candidates.
func ResolveTarget(env *Env, req TargetRequest) (Target, error) {
	if req.Project != "" && req.Workspace != "" {
		return Target{}, model.Errorf(model.CodeUsage, "--project and --workspace cannot be used together")
	}
	if req.Platform != "" && !slices.Contains(config.Platforms, req.Platform) {
		return Target{}, model.Errorf(model.CodeUsage, "--platform %q is not one of %s", req.Platform, strings.Join(config.Platforms, ", "))
	}
	scheme := req.Scheme
	if scheme == "" {
		scheme = env.Project.DefaultScheme
	}
	cfg := env.Project.Schemes[scheme]
	t := Target{Scheme: scheme, Config: cfg, Platform: req.Platform}
	if t.Platform == "" {
		t.Platform = cfg.Platform
	}

	// A path in a flag or in the config names the container.
	given, fromConfig := req.Project+req.Workspace, false
	if given == "" {
		given, fromConfig = cfg.Project+cfg.Workspace, true
	}
	if given != "" {
		wantWorkspace := req.Workspace != "" || fromConfig && cfg.Workspace != ""
		path := given
		if !filepath.IsAbs(path) {
			path = filepath.Join(env.RepoRoot, path)
		}
		path = paths.AbsReal(path)
		ext := ".xcodeproj"
		if wantWorkspace {
			ext = ".xcworkspace"
		}
		if filepath.Ext(path) != ext {
			return t, model.Errorf(model.CodeUsage, "%s is not an %s", given, ext)
		}
		if !isContainer(path) {
			e := model.Errorf(model.CodeProjectNotFound, "%s does not exist", path)
			if cfg.MissingHint != "" {
				e.Steps(cfg.MissingHint)
			}
			return t, e
		}
		t.Container = newContainer(env.RepoRoot, path)
		if scheme != "" {
			return t, nil
		}
		return pickScheme(env, t, []Container{t.Container})
	}

	found := Discover(env.RepoRoot)
	if len(found) == 0 {
		return t, model.Errorf(model.CodeProjectNotFound, "no .xcodeproj or .xcworkspace in %s", env.RepoRoot).
			Steps("Pass --project PATH or --workspace PATH", "For a Swift package use: super-build spm build")
	}
	return pickScheme(env, t, found)
}

// pickScheme selects the only scheme that matches t.Scheme, or the only scheme at all.
func pickScheme(env *Env, t Target, containers []Container) (Target, error) {
	type match struct {
		Container
		scheme string
	}
	var all, matches []match
	for _, c := range containers {
		for _, s := range c.Schemes() {
			all = append(all, match{c, s})
			if t.Scheme == "" || t.Scheme == s {
				matches = append(matches, match{c, s})
			}
		}
	}
	if len(matches) == 1 {
		t.Container, t.Scheme = matches[0].Container, matches[0].scheme
		t.Config = env.Project.Schemes[t.Scheme]
		if t.Platform == "" {
			t.Platform = t.Config.Platform
		}
		return t, nil
	}
	list := matches
	var e *model.Error
	switch {
	case len(all) == 0:
		return t, model.Errorf(model.CodeSchemeNotFound, "%s has no scheme", containers[0].Rel).
			Steps("Pass --scheme NAME", "In Xcode: Product > Scheme > Manage Schemes > Autocreate Schemes Now")
	case len(matches) == 0:
		e = model.Errorf(model.CodeSchemeNotFound, "no project has the scheme %q", t.Scheme)
		list = all
	case t.Scheme == "":
		e = model.Errorf(model.CodeAmbiguous, "found %d schemes; pass --scheme, or run init to choose the default", len(matches))
	default:
		e = model.Errorf(model.CodeAmbiguous, "the scheme %q is in %d projects", t.Scheme, len(matches))
	}
	for _, m := range list {
		e.Candidates = append(e.Candidates, m.candidate(m.scheme, ""))
	}
	return t, e
}

// UnitName is the name of the DerivedData and log folder of a target. Worktrees with the same
// folder name, and two projects in one worktree, must not share build products, so the hash covers
// the real worktree path, the container and the platform. Schemes of one project share the folder.
func UnitName(repoRoot string, t Target) string {
	return unitName("wt", repoRoot, t.Rel, t.Platform)
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func unitName(prefix, repoRoot string, parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(append([]string{repoRoot}, parts...), "\x00")))
	base := strings.Trim(unsafeName.ReplaceAllString(filepath.Base(repoRoot), "-"), "-.")
	if len(base) > 40 {
		base = base[:40]
	}
	return fmt.Sprintf("%s-%s-%s", prefix, base, hex.EncodeToString(sum[:4]))
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// LogUnit is the name of the log folder for work in dir that has no Xcode target.
func LogUnit(prefix, dir string) string { return unitName(prefix, dir) }
