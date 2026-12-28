package update

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/MikeChongCan/super-build/internal/model"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
}

// setup makes an installed super-build and a fake curl, which serves the releases from a folder.
// The real install.sh does the rest.
func setup(t *testing.T) (self, web string) {
	t.Helper()
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	self, web = filepath.Join(tmp, "my bin", "super-build"), filepath.Join(tmp, "web")
	write(t, self, "old")
	write(t, filepath.Join(tmp, "fake", "curl"), `#!/bin/sh
echo "$*" >> "$WEB/calls"
[ -z "$OFFLINE" ] || { echo "curl: no network" >&2; exit 6; }
out=
while [ $# -gt 1 ]; do [ "$1" != -o ] || out=$2; shift; done
case $1 in
  */releases/latest) printf https://github.com/MikeChongCan/super-build/releases/tag/v0.11.0 ;;
  *) cp "$WEB/$(basename "$1")" "$out" ;;
esac
`)
	write(t, filepath.Join(web, "calls"), "")
	for _, v := range []string{"0.9.0", "0.11.0"} {
		for _, arch := range []string{"arm64", "amd64"} {
			name := "super-build_" + v + "_" + runtime.GOOS + "_" + arch
			write(t, filepath.Join(tmp, "src", name, "super-build"), "#!/bin/sh\necho '{\"version\":\""+v+"\"}'\n")
			if out, err := exec.Command("tar", "-C", filepath.Join(tmp, "src"), "-czf", filepath.Join(web, name+".tar.gz"), name).CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
		}
	}
	checksums(t, web)
	t.Setenv("WEB", web)
	t.Setenv("PATH", filepath.Join(tmp, "fake")+":"+os.Getenv("PATH"))
	return self, web
}

func checksums(t *testing.T, web string) {
	t.Helper()
	sums := exec.Command("/bin/sh", "-c", "(command -v sha256sum >/dev/null && sha256sum *.tar.gz || shasum -a 256 *.tar.gz) > checksums.txt")
	sums.Dir = web
	if out, err := sums.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestRun(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		current, version             string
		check, force                 bool
		wantTarget                   string
		wantAvailable, wantInstalled bool
		wantCode                     model.ErrorCode
	}{
		{name: "new release", current: "0.10.0", wantTarget: "0.11.0", wantAvailable: true, wantInstalled: true},
		{name: "after a prerelease", current: "0.11.0-rc.1", wantTarget: "0.11.0", wantAvailable: true, wantInstalled: true},
		{name: "up to date", current: "0.11.0", wantTarget: "0.11.0"},
		{name: "up to date with force", current: "0.11.0", force: true, wantTarget: "0.11.0", wantInstalled: true},
		{name: "newer than the latest", current: "0.12.0", wantTarget: "0.11.0"},
		{name: "newer than the latest with force", current: "0.12.0", force: true, wantTarget: "0.11.0"},
		{name: "commit without a tag", current: "0.10.1-0.20261228131252-67c68d81faf1", wantTarget: "0.11.0", wantAvailable: true, wantCode: model.CodeUpdateFailed},
		{name: "check", current: "0.10.0", check: true, wantTarget: "0.11.0", wantAvailable: true},
		{name: "named older version", current: "0.10.0", version: "v0.9.0", wantTarget: "0.9.0", wantAvailable: true, wantInstalled: true},
		{name: "source build", current: "dev", wantTarget: "0.11.0", wantAvailable: true, wantCode: model.CodeUpdateFailed},
		{name: "source build with force", current: "dev", force: true, wantTarget: "0.11.0", wantAvailable: true, wantInstalled: true},
		{name: "no such release", current: "0.10.0", version: "9.9.9", wantTarget: "9.9.9", wantAvailable: true, wantCode: model.CodeUpdateFailed},
		{name: "not a version", current: "0.10.0", version: "../x", wantTarget: "../x", wantCode: model.CodeUsage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			self, _ := setup(t)
			rep, err := Run(context.Background(), Request{Self: self, Current: tc.current, Version: tc.version, Check: tc.check, Force: tc.force})
			var e *model.Error
			if errors.As(err, &e); (err != nil) != (tc.wantCode != "") || e != nil && e.Code != tc.wantCode {
				t.Fatalf("error %v, want %q", err, tc.wantCode)
			}
			if rep.Target != tc.wantTarget || rep.Available != tc.wantAvailable || rep.Changed != tc.wantInstalled || rep.Path != self {
				t.Errorf("%+v", rep)
			}
			if installed := read(t, self) != "old"; installed != tc.wantInstalled {
				t.Errorf("installed: %v", installed)
			}
		})
	}
}

func TestRunKeepsTheOldBinaryAfterAFailure(t *testing.T) {
	self, web := setup(t)
	write(t, filepath.Join(web, "checksums.txt"), "")
	if _, err := Run(context.Background(), Request{Self: self, Current: "0.10.0"}); err == nil || !strings.Contains(err.Error(), "wrong checksum") {
		t.Errorf("error %v", err)
	}
	t.Setenv("OFFLINE", "1")
	if _, err := Run(context.Background(), Request{Self: self, Current: "0.10.0"}); err == nil || !strings.Contains(err.Error(), "no network") {
		t.Errorf("error %v", err)
	}
	if read(t, self) != "old" {
		t.Error("the binary changed")
	}
}

func TestRunPaths(t *testing.T) {
	self, _ := setup(t)
	link := filepath.Join(t.TempDir(), "sb")
	if err := os.Symlink(self, link); err != nil {
		t.Fatal(err)
	}
	if rep, err := Run(context.Background(), Request{Self: link, Current: "0.10.0"}); err != nil || rep.Path != self {
		t.Errorf("%+v, %v", rep, err)
	}
	if to, err := os.Readlink(link); err != nil || to != self || read(t, self) == "old" {
		t.Errorf("the link goes to %q, %v", to, err)
	}
	other := filepath.Join(filepath.Dir(self), "sb-dev")
	write(t, other, "old")
	if _, err := Run(context.Background(), Request{Self: other, Current: "0.10.0"}); err == nil || read(t, other) != "old" {
		t.Errorf("a binary with another name: %v", err)
	}
}

// The file is new then, and the result must say so.
func TestRunReportsABrokenNewBinary(t *testing.T) {
	self, web := setup(t)
	tmp := filepath.Dir(web)
	for _, arch := range []string{"arm64", "amd64"} {
		name := "super-build_0.11.0_" + runtime.GOOS + "_" + arch
		write(t, filepath.Join(tmp, "src", name, "super-build"), "#!/bin/sh\nexit 3\n")
		if out, err := exec.Command("tar", "-C", filepath.Join(tmp, "src"), "-czf", filepath.Join(web, name+".tar.gz"), name).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	checksums(t, web)
	rep, err := Run(context.Background(), Request{Self: self, Current: "0.10.0"})
	if err == nil || !rep.Changed || read(t, self) == "old" {
		t.Errorf("%+v, %v", rep, err)
	}
}
