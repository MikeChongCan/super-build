package xcode

import (
	"cmp"
	"encoding/xml"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"howett.net/plist"
)

// Container is an .xcodeproj or .xcworkspace.
type Container struct {
	Path      string // absolute
	Rel       string // relative to the repository, or absolute when it is outside
	Workspace bool
}

func newContainer(repoRoot, path string) Container {
	rel, err := filepath.Rel(repoRoot, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		rel = path
	}
	return Container{Path: path, Rel: rel, Workspace: filepath.Ext(path) == ".xcworkspace"}
}

// skipDirs hold the projects of other people, not the project of this repository.
var skipDirs = map[string]bool{"Pods": true, "Carthage": true, "node_modules": true}

// Discover finds the projects and workspaces of the repository. It leaves out a project when a
// workspace is in the same folder or contains the project, because the workspace is the one to build.
func Discover(repoRoot string) []Container {
	var all []Container
	_ = filepath.WalkDir(repoRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() || path == repoRoot {
			return nil
		}
		switch filepath.Ext(path) {
		case ".xcodeproj", ".xcworkspace":
			if isContainer(path) {
				all = append(all, newContainer(repoRoot, path))
			}
			return fs.SkipDir
		}
		if strings.HasPrefix(d.Name(), ".") || skipDirs[d.Name()] {
			return fs.SkipDir
		}
		if _, err := os.Lstat(filepath.Join(path, ".git")); err == nil {
			return fs.SkipDir // another repository: a submodule or a nested worktree
		}
		return nil
	})

	covered := map[string]bool{}
	for _, c := range all {
		if c.Workspace {
			covered[filepath.Dir(c.Path)] = true
			for _, p := range workspaceProjects(c.Path) {
				covered[p] = true
			}
		}
	}
	return slices.DeleteFunc(all, func(c Container) bool {
		return !c.Workspace && (covered[filepath.Dir(c.Path)] || covered[c.Path])
	})
}

func isContainer(path string) bool {
	file := "project.pbxproj"
	if filepath.Ext(path) == ".xcworkspace" {
		file = "contents.xcworkspacedata"
	}
	_, err := os.Stat(filepath.Join(path, file))
	return err == nil
}

// Schemes returns the scheme names of the container, sorted. It reads files and does not run
// `xcodebuild -list`, because that command writes into ~/Library/Developer.
func (c Container) Schemes() []string {
	names := schemeFiles(c.Path)
	projects := []string{c.Path}
	if c.Workspace {
		projects = workspaceProjects(c.Path)
	}
	for _, p := range projects {
		found := schemeFiles(p)
		if len(found) == 0 {
			found = autoSchemes(p)
		}
		names = append(names, found...)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func schemeFiles(container string) []string {
	var names []string
	for _, pattern := range []string{"xcshareddata/xcschemes/*.xcscheme", "xcuserdata/*/xcschemes/*.xcscheme"} {
		files, _ := filepath.Glob(filepath.Join(escapeGlob(container), pattern))
		for _, f := range files {
			names = append(names, strings.TrimSuffix(filepath.Base(f), ".xcscheme"))
		}
	}
	return names
}

func escapeGlob(p string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(p)
}

// autoSchemes returns the schemes that Xcode makes for a project without scheme files: one for
// each target that is not a test bundle.
func autoSchemes(project string) []string {
	var names []string
	for _, o := range readObjects(project) {
		isa, _ := o["isa"].(string)
		name, _ := o["name"].(string)
		product, _ := o["productType"].(string)
		test := strings.HasSuffix(product, ".unit-test") || strings.HasSuffix(product, ".ui-testing")
		if strings.HasSuffix(isa, "Target") && strings.HasPrefix(isa, "PBX") && name != "" && !test {
			names = append(names, name)
		}
	}
	return names
}

// readObjects returns the objects of a project.pbxproj by id.
func readObjects(project string) map[string]map[string]any {
	data, err := os.ReadFile(filepath.Join(project, "project.pbxproj"))
	if err != nil {
		return nil
	}
	var doc struct {
		Objects map[string]map[string]any `plist:"objects"`
	}
	if _, err := plist.Unmarshal(data, &doc); err != nil {
		return nil
	}
	return doc.Objects
}

type workspaceNode struct {
	XMLName  xml.Name
	Location string          `xml:"location,attr"`
	Children []workspaceNode `xml:",any"`
}

// workspaceProjects returns the absolute paths of the projects in a workspace.
func workspaceProjects(workspace string) []string {
	data, err := os.ReadFile(filepath.Join(workspace, "contents.xcworkspacedata"))
	if err != nil {
		return nil
	}
	var root workspaceNode
	if xml.Unmarshal(data, &root) != nil {
		return nil
	}
	base := filepath.Dir(workspace)
	var out []string
	var walk func(n workspaceNode, group string)
	walk = func(n workspaceNode, group string) {
		for _, c := range n.Children {
			kind, loc, _ := strings.Cut(c.Location, ":")
			path := filepath.Join(group, loc)
			switch kind {
			case "container":
				path = filepath.Join(base, loc)
			case "absolute":
				path = filepath.Clean(loc)
			case "self":
				path = base
			}
			if c.XMLName.Local == "Group" {
				walk(c, path)
			} else if filepath.Ext(path) == ".xcodeproj" {
				out = append(out, path)
			}
		}
	}
	walk(root, base)
	slices.SortFunc(out, cmp.Compare[string])
	return slices.Compact(out)
}
