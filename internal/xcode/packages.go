package xcode

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
)

// packageGraph is what super-build knows about the Swift packages of a target after Xcode
// resolved them.
type packageGraph struct {
	// Empty: the target has no packages, so there are no macros and no plugins.
	Empty bool `json:"empty,omitempty"`
	// Unproven says why the host tools of this graph cannot be shared. Empty: they can.
	Unproven string `json:"unproven,omitempty"`
	// Identity covers the exact source of every remote package.
	Identity string `json:"identity,omitempty"`
	// EnvNames are strings in remote manifests that can be names of environment variables. A
	// manifest can read the environment and change the package.
	EnvNames []string `json:"env_names,omitempty"`
}

// packageRecord is stored in DerivedData. While the fingerprint is the same, the graph is too, and
// the slow resolve step is not needed.
type packageRecord struct {
	Fingerprint string       `json:"fingerprint"`
	Graph       packageGraph `json:"graph"`
}

const recordFile = "super-build-packages.json"

func readRecord(derivedData string) (packageRecord, bool) {
	var r packageRecord
	data, err := os.ReadFile(filepath.Join(derivedData, recordFile))
	if err != nil || json.Unmarshal(data, &r) != nil {
		return packageRecord{}, false
	}
	return r, true
}

func writeRecord(derivedData string, r packageRecord) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(derivedData, recordFile), data, 0o644)
}

// workspaceState is the file in which SwiftPM stores the resolved packages.
type workspaceState struct {
	Version int `json:"version"`
	Object  struct {
		Dependencies []stateDependency `json:"dependencies"`
		Prebuilts    []struct {
			Identity    string `json:"identity"`
			Version     string `json:"version"`
			LibraryName string `json:"libraryName"`
			Checksum    string `json:"checksum"`
		} `json:"prebuilts"`
	} `json:"object"`
}

type stateDependency struct {
	BasedOn    json.RawMessage `json:"basedOn"`
	PackageRef struct {
		Identity string `json:"identity"`
		Kind     string `json:"kind"`
		Location string `json:"location"`
	} `json:"packageRef"`
	State struct {
		Name          string `json:"name"`
		CheckoutState struct {
			Revision string `json:"revision"`
			Version  string `json:"version"`
		} `json:"checkoutState"`
	} `json:"state"`
	Subpath string `json:"subpath"`
}

// stateVersion is the only format of workspace-state.json that this code understands.
const stateVersion = 7

func statePath(derivedData string) string {
	return filepath.Join(derivedData, "SourcePackages", "workspace-state.json")
}

func readState(derivedData string) (*workspaceState, error) {
	data, err := os.ReadFile(statePath(derivedData))
	if err != nil {
		return nil, err
	}
	var s workspaceState
	return &s, json.Unmarshal(data, &s)
}

func (s *workspaceState) local() (dirs []string) {
	for _, d := range s.Object.Dependencies {
		if d.PackageRef.Kind == "fileSystem" {
			dirs = append(dirs, d.PackageRef.Location)
		}
	}
	return dirs
}

// resolvedPath returns the Package.resolved of a container.
func resolvedPath(c Container) string {
	if c.Workspace {
		return filepath.Join(c.Path, "xcshareddata", "swiftpm", "Package.resolved")
	}
	return filepath.Join(c.Path, "project.xcworkspace", "xcshareddata", "swiftpm", "Package.resolved")
}

func projectsOf(c Container) []string {
	if c.Workspace {
		return workspaceProjects(c.Path)
	}
	return []string{c.Path}
}

// fingerprint covers every file that can change the package graph. It returns "" when it cannot
// see all of them, and then the packages must be resolved again.
func fingerprint(t Target, sel Selection, derivedData string, getenv func(string) string) string {
	h := sha256.New()
	add := func(parts ...string) {
		for _, p := range parts {
			fmt.Fprintf(h, "%d:%s", len(p), p)
		}
	}
	addFile := func(path string) []byte {
		data, _ := os.ReadFile(path)
		add(path, string(data))
		return data
	}
	add(sel.DeveloperDir, sel.Build, t.Scheme)
	if t.Workspace {
		addFile(filepath.Join(t.Path, "contents.xcworkspacedata"))
	}
	for _, p := range projectsOf(t.Container) {
		// A project inside a project has its own packages, and this code does not follow it.
		if data := addFile(filepath.Join(p, "project.pbxproj")); bytes.Contains(data, []byte("wrapper.pb-project")) {
			return ""
		}
	}
	addFile(resolvedPath(t.Container))
	addFile(statePath(derivedData))
	if state, err := readState(derivedData); err == nil {
		var texts [][]byte
		for _, dir := range state.local() {
			for _, m := range manifests(dir) {
				texts = append(texts, addFile(m))
			}
		}
		for _, name := range envNames(texts) {
			add(name, getenv(name))
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// manifests returns the Package.swift files of a package, also the ones for exact Swift versions.
func manifests(dir string) []string {
	files, _ := filepath.Glob(filepath.Join(escapeGlob(dir), "Package*.swift"))
	return files
}

var stringLiteral = regexp.MustCompile(`"([A-Za-z_][A-Za-z0-9_]*)"`)

// envNames returns every string literal that can be the name of an environment variable.
func envNames(texts [][]byte) []string {
	var out []string
	for _, text := range texts {
		for _, m := range stringLiteral.FindAllSubmatch(text, -1) {
			out = append(out, string(m[1]))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func unproven(format string, args ...any) packageGraph {
	return packageGraph{Unproven: fmt.Sprintf(format, args...)}
}

// dumpPackage runs `swift package dump-package`. Tests replace it.
type dumpPackage func(ctx context.Context, dir string) ([]byte, error)

// readGraph decides whether all macros and plugins of a target come from pinned remote packages.
// Anything that it does not know makes the graph unproven.
func readGraph(ctx context.Context, t Target, derivedData string, dump dumpPackage) packageGraph {
	state, err := readState(derivedData)
	if errors.Is(err, fs.ErrNotExist) {
		return packageGraph{Empty: true}
	}
	if err != nil {
		return unproven("workspace-state.json cannot be read: %v", err)
	}
	if state.Version != stateVersion {
		return unproven("workspace-state.json has the unknown version %d", state.Version)
	}
	if len(state.Object.Dependencies) == 0 {
		return packageGraph{Empty: true}
	}

	var identity []string
	var remoteTexts [][]byte
	pins := map[string]string{}
	for _, d := range state.Object.Dependencies {
		ref := d.PackageRef
		if b := string(d.BasedOn); b != "" && b != "null" {
			return unproven("the package %s is edited or overridden", ref.Identity)
		}
		switch {
		case ref.Kind == "fileSystem":
		case ref.Kind == "remoteSourceControl" && d.State.Name == "sourceControlCheckout" && d.State.CheckoutState.Revision != "":
			pins[ref.Identity] = d.State.CheckoutState.Revision
			identity = append(identity, "pin "+ref.Identity+" "+ref.Location+" "+d.State.CheckoutState.Revision+" "+d.State.CheckoutState.Version)
			files := manifests(filepath.Join(derivedData, "SourcePackages", "checkouts", d.Subpath))
			if len(files) == 0 {
				return unproven("the manifest of the package %s was not found", ref.Identity)
			}
			for _, f := range files {
				text, err := os.ReadFile(f)
				if err != nil {
					return unproven("%v", err)
				}
				remoteTexts = append(remoteTexts, text)
			}
		default:
			return unproven("the package %s has the unsupported source %s/%s", ref.Identity, ref.Kind, d.State.Name)
		}
	}
	if len(pins) > 0 {
		if err := checkPins(resolvedPath(t.Container), pins); err != nil {
			return unproven("%v", err)
		}
	}
	for _, p := range state.Object.Prebuilts {
		identity = append(identity, "prebuilt "+p.Identity+" "+p.Version+" "+p.LibraryName+" "+p.Checksum)
	}

	// A local package with the name of a dependency of a remote package replaces that dependency.
	names := envNames(remoteTexts)
	var remoteText strings.Builder
	for _, text := range remoteTexts {
		remoteText.Write(text)
	}
	locals := state.local()
	for _, d := range state.Object.Dependencies {
		if d.PackageRef.Kind == "fileSystem" && strings.Contains(strings.ToLower(remoteText.String()), strings.ToLower(d.PackageRef.Identity)) {
			return unproven("the local package %s can replace a remote package", d.PackageRef.Identity)
		}
	}
	traits, reason := inspectLocal(ctx, locals, dump)
	if reason != "" {
		return packageGraph{Unproven: reason}
	}
	identity = append(identity, traits...)
	for _, p := range projectsOf(t.Container) {
		identity = append(identity, projectTraits(p)...)
	}
	slices.Sort(identity)
	sum := sha256.Sum256([]byte(strings.Join(slices.Compact(identity), "\n")))
	return packageGraph{Identity: hex.EncodeToString(sum[:]), EnvNames: names}
}

// checkPins makes sure that Package.resolved has the same revisions as the checkouts. The build
// step then uses only that file.
func checkPins(path string, want map[string]string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return errors.New("the project has no Package.resolved")
	}
	var doc struct {
		Version int `json:"version"`
		Pins    []struct {
			Identity string `json:"identity"`
			State    struct {
				Revision string `json:"revision"`
			} `json:"state"`
		} `json:"pins"`
	}
	if json.Unmarshal(data, &doc) != nil || doc.Version < 2 || doc.Version > 3 {
		return errors.New("Package.resolved has an unknown format")
	}
	got := map[string]string{}
	for _, p := range doc.Pins {
		got[p.Identity] = p.State.Revision
	}
	for id, revision := range want {
		if got[id] != revision {
			return fmt.Errorf("Package.resolved does not match the checkout of %s", id)
		}
	}
	return nil
}

// inspectLocal looks for host tools in local packages. Their source can be different in each
// worktree, so their binaries must never be shared. It returns the traits that the packages
// enable in remote packages, or the reason why sharing is not possible.
func inspectLocal(ctx context.Context, dirs []string, dump dumpPackage) (traits []string, reason string) {
	reasons := make([]string, len(dirs))
	found := make([][]string, len(dirs))
	var wg sync.WaitGroup
	slots := make(chan struct{}, runtime.NumCPU())
	for i, dir := range dirs {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			name := filepath.Base(dir)
			data, err := dump(ctx, dir)
			if err != nil {
				reasons[i] = fmt.Sprintf("the local package %s cannot be read: %v", name, err)
				return
			}
			var doc struct {
				Targets []struct {
					Name string `json:"name"`
					Type string `json:"type"`
				} `json:"targets"`
				Dependencies []map[string][]struct {
					Identity string          `json:"identity"`
					Traits   json.RawMessage `json:"traits"`
				} `json:"dependencies"`
			}
			if err := json.Unmarshal(data, &doc); err != nil || len(doc.Targets) == 0 {
				reasons[i] = fmt.Sprintf("the local package %s cannot be read", name)
				return
			}
			for _, t := range doc.Targets {
				switch t.Type {
				case "regular", "test", "system", "binary":
				default: // macro, plugin, executable, and anything new
					reasons[i] = fmt.Sprintf("the local package %s has the %s target %s", name, t.Type, t.Name)
					return
				}
			}
			for _, d := range doc.Dependencies {
				for kind, list := range d {
					for _, dep := range list {
						if kind != "fileSystem" && len(dep.Traits) > 0 {
							found[i] = append(found[i], "traits "+dep.Identity+" "+string(dep.Traits))
						}
					}
				}
			}
		})
	}
	wg.Wait()
	for i := range dirs {
		if reasons[i] != "" {
			return nil, reasons[i]
		}
		traits = append(traits, found[i]...)
	}
	return traits, ""
}

// projectTraits returns the package traits that the project file enables.
func projectTraits(project string) (out []string) {
	for _, o := range readObjects(project) {
		if list, ok := o["traits"]; ok {
			out = append(out, fmt.Sprint("traits ", o["repositoryURL"], " ", list))
		}
	}
	return out
}

func dumpWith(sel Selection, env []string) dumpPackage {
	return func(ctx context.Context, dir string) ([]byte, error) {
		scratch, err := os.MkdirTemp("", "super-build-dump-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(scratch)
		cmd := exec.CommandContext(ctx, "xcrun", "swift", "package", "--package-path", dir, "--scratch-path", scratch, "dump-package")
		cmd.Dir = scratch
		cmd.Env = EnvWithDeveloperDir(env, sel.DeveloperDir)
		return cmd.Output()
	}
}
