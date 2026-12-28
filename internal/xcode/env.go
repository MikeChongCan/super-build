// Package xcode finds Xcode projects and runs xcodebuild with the shared compilation cache.
package xcode

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/MikeChongCan/super-build/internal/cache"
	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/paths"
	"github.com/MikeChongCan/super-build/internal/proc"
	"github.com/MikeChongCan/super-build/internal/slots"
)

// Env is everything that a command knows before it starts: the machine settings, the repository
// and its config.
type Env struct {
	Settings config.Settings
	Store    *cache.Store
	RepoRoot string // real path of the worktree
	Project  *config.Project
	// Self is the super-build binary. It runs the cleanup in the background, and keeps the build slot
	// when super-build is killed. Empty: neither of them.
	Self string
	Free func(string) int64 // Optional free-space reading for cache cleanup.
}

func (env *Env) PruneOptions(dryRun bool) cache.PruneOptions {
	return cache.PruneOptions{Limits: env.Settings.Limits, Free: env.Free, DryRun: dryRun}
}

// CleansNow reserves blocking cleanup for builds that need space to start.
func (env *Env) CleansNow() bool {
	return env.Settings.AutoClean && env.Store.LowDisk(env.PruneOptions(false))
}

// CleanLater starts routine cleanup after the build so they do not compete for disk access.
func (env *Env) CleanLater(progress io.Writer) {
	if !env.Settings.AutoClean || env.Self == "" || !env.Store.PruneDue(env.PruneOptions(false)) {
		return
	}
	if err := proc.StartDetached(config.AbsoluteEnv(os.Environ()), env.Self, "cache", "clean", "--if-due"); err != nil {
		fmt.Fprintf(progress, "super-build: the cleanup did not start: %v\n", err)
	}
}

// WarnSettings prints any user config warnings to progress.
func (env *Env) WarnSettings(progress io.Writer) {
	if progress == nil {
		return
	}
	for _, w := range env.Settings.Warnings {
		fmt.Fprintf(progress, "super-build: warning: %s\n", w)
	}
}

// TakeSlot waits until this Mac may run one more build.
func (env *Env) TakeSlot(ctx context.Context, command string, limit time.Duration, alone bool, turn slots.Turn, progress io.Writer) (*slots.Slot, error) {
	return slots.Acquire(ctx, env.SlotOptions(limit, alone, turn, progress), command, env.RepoRoot)
}

func (env *Env) SlotOptions(limit time.Duration, alone bool, turn slots.Turn, progress io.Writer) slots.Options {
	s := env.Settings
	limits := slotLimits(s)
	return slots.Options{
		Dir: s.SlotsDir, Limits: limits, CurrentLimits: currentLimits(limits), CI: s.CI, Alone: alone,
		NoExtra: s.NoExtra, NoProjectLimit: s.NoProjectLimit,
		Inherited: s.SlotOwner, WaitLimit: limit, Turn: turn, Self: env.Self,
		Say: func(format string, args ...any) { fmt.Fprintf(progress, "super-build: "+format+"\n", args...) },
	}
}

func slotLimits(s config.Settings) slots.Limits {
	return slots.Limits{Max: s.MaxBuilds, ExtraBuilds: s.ExtraBuilds, MaxPerProject: s.MaxPerProject}
}

// A file being edited can be invalid: then the last complete, valid set of limits counts.
func currentLimits(last slots.Limits) func() slots.Limits {
	return func() slots.Limits {
		if s, err := config.LoadSettings(os.Getenv); err == nil {
			last = slotLimits(s)
		}
		return last
	}
}

// LoadMachine reads only the machine settings. Commands that work outside a repository use it.
func LoadMachine(settings config.Settings) (*Env, error) {
	store, err := cache.Open(settings)
	if err != nil {
		return nil, err
	}
	return &Env{Settings: settings, Store: store, Project: &config.Project{Version: 1}}, nil
}

// Load reads the settings, finds the repository and reads its config.
func Load(settings config.Settings, repo string) (*Env, error) {
	env, err := LoadMachine(settings)
	if err != nil {
		return nil, err
	}
	if env.RepoRoot, err = ResolveRepoRoot(repo); err != nil {
		return nil, err
	}
	env.Project, err = config.LoadProject(env.RepoRoot)
	return env, err
}

// ResolveRepoRoot returns the real path of the worktree that contains dir. An empty dir is the
// current folder. It looks for .git, which is a file in a linked worktree.
func ResolveRepoRoot(dir string) (string, error) {
	start := dir
	if start == "" {
		start = "."
	}
	start = paths.AbsReal(start)
	if info, err := os.Stat(start); err != nil || !info.IsDir() {
		return "", model.Errorf(model.CodeProjectNotFound, "the folder %s does not exist", start).
			Steps("Pass an existing folder with --repo")
	}
	for cur := start; ; cur = filepath.Dir(cur) {
		if _, err := os.Lstat(filepath.Join(cur, ".git")); err == nil {
			return cur, nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if filepath.Dir(cur) == cur {
			return "", model.Errorf(model.CodeProjectNotFound, "%s is not in a git repository", start).
				Steps("Run the command in a git worktree, or pass --repo PATH", "git init")
		}
	}
}
