// Package xcode finds Xcode projects and runs xcodebuild with the shared compilation cache.
package xcode

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/MikeChongCan/super-build/internal/cache"
	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/paths"
)

// Env is everything that a command knows before it starts: the machine settings, the repository
// and its config.
type Env struct {
	Settings config.Settings
	Store    *cache.Store
	RepoRoot string // real path of the worktree
	Project  *config.Project
	// Self is the super-build binary for the cleanup in the background. Empty: no such cleanup.
	Self string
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
