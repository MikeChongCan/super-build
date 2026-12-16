package xcode

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/MikeChongCan/super-build/internal/cache"
	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/proc"
)

type targetSettings struct {
	Target   string            `json:"target"`
	Settings map[string]string `json:"buildSettings"`
}

// parseShowBuildSettings reads the JSON of `xcodebuild -showBuildSettings -json`. xcodebuild can
// print other lines before it.
func parseShowBuildSettings(raw []byte) ([]targetSettings, error) {
	start := bytes.IndexByte(raw, '[')
	for start > 0 && raw[start-1] != '\n' {
		next := bytes.IndexByte(raw[start+1:], '[')
		if next < 0 {
			break
		}
		start += 1 + next
	}
	if start < 0 {
		return nil, errors.New("xcodebuild -showBuildSettings printed no JSON")
	}
	var out []targetSettings
	err := json.NewDecoder(bytes.NewReader(raw[start:])).Decode(&out)
	return out, err
}

// platformsOf returns the platforms that the scheme supports. An app target decides; a scheme
// without an app uses its first target.
func platformsOf(all []targetSettings) []string {
	var sdks []string
	for _, t := range all {
		if t.Settings["PRODUCT_TYPE"] == "com.apple.product-type.application" {
			sdks = append(sdks, strings.Fields(t.Settings["SUPPORTED_PLATFORMS"])...)
		}
	}
	if len(sdks) == 0 && len(all) > 0 {
		sdks = strings.Fields(all[0].Settings["SUPPORTED_PLATFORMS"])
	}
	var out []string
	for _, p := range [][2]string{
		{"macosx", config.PlatformMacOS}, {"iphonesimulator", config.PlatformIOSSimulator}, {"iphoneos", config.PlatformIOSDevice},
	} {
		if slices.Contains(sdks, p[0]) {
			out = append(out, p[1])
		}
	}
	return out
}

// choosePlatform picks the platform when only one is possible. An iOS app runs in the simulator
// without signing, so that is the choice for iOS.
func choosePlatform(t Target, supported []string) (string, error) {
	mac := slices.Contains(supported, config.PlatformMacOS)
	switch {
	case len(supported) == 0:
		return "", model.Errorf(model.CodePlatform, "the scheme %q does not build for macOS or iOS", t.Scheme)
	case mac && len(supported) > 1:
		e := model.Errorf(model.CodeAmbiguous, "the scheme %q builds for more than one platform", t.Scheme)
		for _, p := range supported {
			e.Candidates = append(e.Candidates, t.candidate(t.Scheme, p))
		}
		return "", e
	case mac:
		return config.PlatformMacOS, nil
	}
	return supported[0], nil
}

type platformRecord struct {
	Fingerprint string   `json:"fingerprint"`
	Platforms   []string `json:"platforms"`
}

// DetectPlatform reads the platform from the build settings of the scheme. The answer is stored
// next to the DerivedData of the question, because xcodebuild needs seconds for it.
func DetectPlatform(ctx context.Context, env *Env, sel Selection, t Target) (string, error) {
	name := unitName("probe", env.RepoRoot, t.Rel)
	kind := cache.DerivedData
	if env.Settings.XcodeCacheRoot != "" && env.Settings.DerivedData == "" {
		kind = cache.Logs
	}
	lock, err := env.Store.Lock(kind, name, sharedWait(env))
	if err != nil {
		return "", err
	}
	defer lock.Release()
	dir, err := env.Store.Ensure(kind, name, env.RepoRoot)
	if err != nil {
		return "", err
	}

	h := sha256.New()
	fmt.Fprintln(h, sel.DeveloperDir, sel.Build, t.Scheme)
	for _, p := range append([]string{t.Path}, projectsOf(t.Container)...) {
		for _, pattern := range []string{"project.pbxproj", "contents.xcworkspacedata", "xcshareddata/xcschemes/*", "xcuserdata/*/xcschemes/*.xcscheme"} {
			files, _ := filepath.Glob(filepath.Join(escapeGlob(p), pattern))
			for _, f := range files {
				data, _ := os.ReadFile(f)
				fmt.Fprintln(h, f, len(data))
				h.Write(data)
			}
		}
	}
	sum := sha256.Sum256([]byte(t.Scheme))
	recordPath := filepath.Join(dir, "super-build-platform-"+hex.EncodeToString(sum[:4])+".json")
	print := hex.EncodeToString(h.Sum(nil))
	var rec platformRecord
	if data, err := os.ReadFile(recordPath); err == nil && json.Unmarshal(data, &rec) == nil && rec.Fingerprint == print {
		return choosePlatform(t, rec.Platforms)
	}

	var stdout, stderr bytes.Buffer
	args := append(baseArgs(t, dir), "-showBuildSettings", "-json")
	res, err := proc.Run(ctx, proc.RunOptions{
		Name: sel.Xcodebuild(), Args: args, Dir: env.RepoRoot,
		Env: EnvWithDeveloperDir(nil, sel.DeveloperDir), Stdout: &stdout, Stderr: &stderr,
	})
	if err != nil || res.TimedOut {
		return "", ChildError(ctx, "xcodebuild -showBuildSettings", res, err)
	}
	if res.ExitCode != 0 {
		e := model.Errorf(model.CodePlatform, "xcodebuild cannot read the build settings of the scheme %q: %s", t.Scheme, lastLines(stderr.String(), 5)).
			Steps("Pass --platform macos, ios-simulator or ios-device", "super-build doctor")
		return "", e
	}
	all, err := parseShowBuildSettings(stdout.Bytes())
	if err != nil {
		return "", err
	}
	rec = platformRecord{Fingerprint: print, Platforms: platformsOf(all)}
	if data, err := json.Marshal(rec); err == nil {
		_ = os.WriteFile(recordPath, data, 0o644)
	}
	return choosePlatform(t, rec.Platforms)
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}
