// Package update replaces the running super-build with another release.
package update

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	superbuild "github.com/MikeChongCan/super-build"
	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/proc"
)

const latestURL = "https://github.com/MikeChongCan/super-build/releases/latest"

var (
	release = regexp.MustCompile(`^([0-9]+)\.([0-9]+)\.([0-9]+)(-[0-9A-Za-z.-]+)?$`)
	// Go gives a build from a commit without a tag such a version. It is not a release.
	pseudo = regexp.MustCompile(`[.-][0-9]{14}-[0-9a-f]{12}$`)
)

// Request says what to install. Current is the version of the running binary, and Self its path.
type Request struct {
	Self    string
	Current string
	Version string // empty: the latest release
	Check   bool   // only compare
	Force   bool   // also replace a binary that is not a release
}

// Run installs the release over the running binary. Builds that run keep the old file.
func Run(ctx context.Context, req Request) (*model.UpdateReport, error) {
	if req.Self == "" {
		return nil, model.Errorf(model.CodeUpdateFailed, "the path of the running super-build is not known")
	}
	// The installer renames a file over the path. A symbolic link must stay a link.
	path, err := filepath.EvalSymlinks(req.Self)
	if err != nil {
		return nil, model.Errorf(model.CodeUpdateFailed, "find the running super-build: %v", err)
	}
	rep := &model.UpdateReport{Path: path, Current: req.Current, Target: strings.TrimPrefix(req.Version, "v")}
	latest := rep.Target == ""
	if latest {
		if rep.Target, err = findLatest(ctx); err != nil {
			return rep, err
		}
	}
	if !release.MatchString(rep.Target) {
		return rep, model.Errorf(model.CodeUsage, "%q is not a version like 0.10.0", rep.Target)
	}
	known := release.MatchString(req.Current) && !pseudo.MatchString(req.Current)
	rep.Available = rep.Target != req.Current
	if latest && known {
		rep.Available = older(req.Current, rep.Target)
	}
	goesBack := latest && known && older(rep.Target, req.Current) // only a named version may do that
	if req.Check || goesBack || !rep.Available && !req.Force {
		return rep, nil
	}
	if !known && !req.Force {
		e := model.Errorf(model.CodeUpdateFailed, "this super-build is version %q, built from source and not from a release; nothing changed", req.Current)
		e.RetryFlags = []string{"--force"}
		return rep, e.Steps("Build it again from source, or replace it with the release:")
	}
	if name := filepath.Base(path); name != "super-build" {
		return rep, model.Errorf(model.CodeUpdateFailed, "the installer writes a file with the name super-build, but this one is %s; nothing changed", path).
			Steps("Rename it to super-build, then run super-build update again")
	}
	if _, err := run(ctx, append(os.Environ(), "SUPER_BUILD_INSTALL_DIR="+filepath.Dir(path)), "/bin/bash", "-c", superbuild.Installer, "install.sh", rep.Target); err != nil {
		return rep, err
	}
	rep.Changed = true // also when the new binary has a problem
	out, err := run(ctx, nil, path, "version", "--json")
	if err != nil {
		return rep, err
	}
	var got struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil || got.Version != rep.Target {
		return rep, model.Errorf(model.CodeUpdateFailed, "%s says version %q after the update to %s", path, got.Version, rep.Target)
	}
	return rep, nil
}

// findLatest reads the version from the redirect of the release page, as install.sh does. curl uses
// the proxy settings of the user, and the API of GitHub has a low limit for calls without a login.
func findLatest(ctx context.Context) (string, error) {
	url, err := run(ctx, nil, "curl", "--proto", "=https", "--proto-redir", "=https", "--retry", "3", "-fsSL", "-o", "/dev/null", "-w", "%{url_effective}", latestURL)
	if err != nil {
		return "", err
	}
	version := strings.TrimPrefix(url[strings.LastIndex(url, "/")+1:], "v")
	if !release.MatchString(version) {
		return "", model.Errorf(model.CodeUpdateFailed, "GitHub shows no latest release: %s", url)
	}
	return version, nil
}

func run(ctx context.Context, env []string, name string, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	res, err := proc.Run(ctx, proc.RunOptions{Name: name, Args: args, Env: env, Stdout: &stdout, Stderr: &stderr})
	what := filepath.Base(name)
	switch {
	case res.TimedOut:
		return "", model.Errorf(model.CodeTimeout, "the update was stopped at its time limit")
	case res.Canceled:
		e := model.Errorf(model.CodeCancelled, "the update was cancelled")
		e.ExitCode = res.ExitCode
		return "", e
	case err != nil:
		return "", model.Errorf(model.CodeUpdateFailed, "%s: %v", what, err)
	case res.ExitCode != 0:
		return "", model.Errorf(model.CodeUpdateFailed, "%s failed with exit code %d: %s", what, res.ExitCode, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// older compares two releases. Prereleases of one version count as equal, because the latest
// release of GitHub is never a prerelease.
func older(a, b string) bool {
	x, y := release.FindStringSubmatch(a), release.FindStringSubmatch(b)
	for i := 1; i <= 3; i++ {
		m, _ := strconv.Atoi(x[i])
		n, _ := strconv.Atoi(y[i])
		if c := cmp.Compare(m, n); c != 0 {
			return c < 0
		}
	}
	return x[4] != "" && y[4] == ""
}

// Message describes the report for people.
func Message(r *model.UpdateReport) string {
	switch {
	case r.Changed:
		return fmt.Sprintf("updated super-build from %s to %s: %s", r.Current, r.Target, r.Path)
	case r.Available:
		return fmt.Sprintf("super-build %s is available, and this is %s", r.Target, r.Current)
	}
	return fmt.Sprintf("super-build %s is up to date", r.Current)
}
