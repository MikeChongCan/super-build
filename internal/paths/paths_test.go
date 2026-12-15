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
