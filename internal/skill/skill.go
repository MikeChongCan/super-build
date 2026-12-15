// Package skill installs the instructions for coding agents.
package skill

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/skills"
)

// Text is the SKILL.md.
var Text = skills.SuperBuild

// Install writes the skill to dir/super-build/SKILL.md. Without force it does not change a file
// that has other text, because the user can have edited it.
func Install(dir string, force bool) (path string, changed bool, err error) {
	path, err = filepath.Abs(filepath.Join(dir, "super-build", "SKILL.md"))
	if err != nil {
		return "", false, err
	}
	old, err := os.ReadFile(path)
	switch {
	case err == nil && bytes.Equal(old, Text):
		return path, false, nil
	case err == nil && !force:
		e := model.Errorf(model.CodeSkillExists, "%s has different text; nothing changed", path)
		e.RetryFlags = []string{"--force"}
		return path, false, e.Steps("super-build skill | diff " + path + " -")
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return path, false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return path, false, err
	}
	return path, true, os.WriteFile(path, Text, 0o644)
}
