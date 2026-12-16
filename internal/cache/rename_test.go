package cache

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestRenameNoReplace(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	dest := filepath.Join(dir, "destination")
	if err := os.Mkdir(source, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := renameNoReplace(source, dest); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("rename over existing directory: got %v, want exist error", err)
	}
	if _, err := os.Stat(source); err != nil {
		t.Fatalf("source after refused rename: %v", err)
	}
	if err := os.Remove(dest); err != nil {
		t.Fatal(err)
	}
	if err := renameNoReplace(source, dest); err != nil {
		t.Fatalf("rename to empty path: %v", err)
	}
	if _, err := os.Stat(dest); err != nil {
		t.Fatalf("destination after rename: %v", err)
	}
}
