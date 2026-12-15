package skill

import (
	"bytes"
	"errors"
	"os"
	"testing"

	"github.com/MikeChongCan/super-build/internal/model"
)

func TestText(t *testing.T) {
	if n := bytes.Count(Text, []byte("\n")); n >= 80 {
		t.Errorf("SKILL.md has %d lines, the limit is 79", n)
	}
	if !bytes.HasPrefix(Text, []byte("---\nname: super-build\ndescription: ")) {
		t.Error("SKILL.md has no frontmatter")
	}
}

func TestInstall(t *testing.T) {
	dir := t.TempDir()
	path, changed, err := Install(dir, false)
	if err != nil || !changed {
		t.Fatalf("%s, %v, %v", path, changed, err)
	}
	if _, changed, err := Install(dir, false); err != nil || changed {
		t.Errorf("the same text: %v, %v", changed, err)
	}
	if err := os.WriteFile(path, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	var e *model.Error
	if _, _, err := Install(dir, false); !errors.As(err, &e) || e.Code != model.CodeSkillExists {
		t.Errorf("other text: %v", err)
	}
	if data, _ := os.ReadFile(path); string(data) != "mine" {
		t.Error("the file of the user was replaced")
	}
	if _, changed, err := Install(dir, true); err != nil || !changed {
		t.Errorf("force: %v, %v", changed, err)
	}
	if data, _ := os.ReadFile(path); !bytes.Equal(data, Text) {
		t.Error("force did not write the text")
	}
}
