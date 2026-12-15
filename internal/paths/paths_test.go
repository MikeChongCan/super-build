package paths

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestAbsRealResolvesLinksOfMissingPaths(t *testing.T) {
	dir := AbsReal(t.TempDir())
	if err := os.Mkdir(filepath.Join(dir, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "real"), filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if got, want := AbsReal(filepath.Join(dir, "link", "new", "x")), filepath.Join(dir, "real", "new", "x"); got != want {
		t.Errorf("AbsReal = %s, want %s", got, want)
	}
}

func TestIsSameOrAncestor(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{{"/a", "/a", true}, {"/a", "/a/b", true}, {"/a", "/ab", false}, {"/a/b", "/a", false}} {
		if got := IsSameOrAncestor(tc.a, tc.b); got != tc.want {
			t.Errorf("IsSameOrAncestor(%s, %s) = %v", tc.a, tc.b, got)
		}
	}
}

// The default volume of a Mac ignores case, so two spellings can be one folder.
func TestIsSameOrAncestorOnDisk(t *testing.T) {
	dir := AbsReal(t.TempDir())
	mkdir := func(p string) {
		if err := os.MkdirAll(filepath.Join(dir, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mkdir("Cache/dd/unit")
	mkdir("other")
	if err := os.Symlink(filepath.Join(dir, "Cache"), filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "cache", "DD")); err != nil {
		t.Skip("the volume is case-sensitive")
	}
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"Cache/dd", "cache/DD", true},
		{"Cache/dd", "cache/DD/unit", true},
		{"Cache/dd", "CACHE/Dd/new/x", true},
		{"Cache/cas", "cache/CAS", true}, // both do not exist
		{"Cache/cas", "cache/CAS/mine", true},
		{"Cache/cas/a", "cache/CAS", false},
		{"Cache/cas", "cache/CAST", false},
		{"Cache/cas", "other/cas", false},
		{"Cache/dd/unit", "cache/DD", false},
		{"Cache/dd", "link/DD/unit", true},
	} {
		if got := IsSameOrAncestor(filepath.Join(dir, tc.a), filepath.Join(dir, tc.b)); got != tc.want {
			t.Errorf("IsSameOrAncestor(%s, %s) = %v", tc.a, tc.b, got)
		}
	}
}

func TestSpellings(t *testing.T) {
	for in, want := range map[string][]string{
		"/private/var/x": {"/private/var/x", "/var/x"},
		"/Users/USER/x":  {"/Users/USER/x"},
	} {
		got := Spellings(in)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("Spellings(%s) = %v, want %v", in, got, want)
		}
	}
}
