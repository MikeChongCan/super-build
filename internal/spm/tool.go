package spm

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/xcode"
)

// ActionApp builds an iOS app from a Swift package with xtool. It also works without a Mac.
const ActionApp = "app"

// tool is the program that builds the package.
type tool struct {
	argv     []string
	name     string // for messages
	platform string
	sel      xcode.Selection // empty without an Xcode
}

func findTool(env *xcode.Env, req RunRequest) (t tool, err error) {
	if config.HasXcode() {
		if t.sel, err = xcode.SelectXcode(env); err != nil {
			return t, err
		}
	} else if _, err := exec.LookPath("swift"); err != nil {
		return t, model.Errorf(model.CodeToolNotFound, "swift is not in PATH").
			Steps("Install Swift: https://www.swift.org/install/linux/", "super-build doctor")
	}
	if req.Action == ActionApp {
		if _, err := exec.LookPath("xtool"); err != nil {
			return t, model.Errorf(model.CodeToolNotFound, "xtool is not in PATH").
				Steps("Install xtool: https://xtool.sh", "super-build doctor")
		}
		t.name, t.argv, t.platform = "xtool", []string{"xtool", "dev", "build"}, config.PlatformIOSDevice
		if strings.HasSuffix(req.Triple, "-simulator") {
			t.platform = config.PlatformIOSSimulator
		}
		return t, nil
	}
	t.name, t.argv, t.platform = "swift "+req.Action, []string{"swift", req.Action}, runtime.GOOS
	if config.HasXcode() {
		t.argv, t.platform = append([]string{"xcrun"}, t.argv...), config.PlatformMacOS
	}
	return t, nil
}

func appArguments(req RunRequest) []string {
	var out []string
	for _, f := range [][2]string{{"--configuration", req.Configuration}, {"--triple", req.Triple}} {
		if f[1] != "" {
			out = append(out, f[0], f[1])
		}
	}
	if req.IPA {
		out = append(out, "--ipa")
	}
	if req.Sign {
		out = append(out, "--sign")
	}
	return append(out, req.ExtraArgs...)
}

// builtApp reads the path of the app from the end of the log of xtool.
func builtApp(logPath, dir string) (string, error) {
	data, err := os.ReadFile(logPath)
	if err != nil {
		return "", err
	}
	text := string(data)
	if i := strings.LastIndex(text, "Wrote to "); i >= 0 && (i == 0 || text[i-1] == '\n' || text[i-1] == '\r') {
		path, _, _ := strings.Cut(text[i+len("Wrote to "):], "\n")
		if path = strings.TrimSpace(path); !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		if _, err := os.Stat(path); err == nil {
			return path, nil
		}
	}
	return "", model.Errorf(model.CodeAppNotFound, "xtool ended without an error, but its log names no app that exists").Steps("less " + logPath)
}
