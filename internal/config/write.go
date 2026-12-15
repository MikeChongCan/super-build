package config

import (
	"bytes"

	"github.com/BurntSushi/toml"
)

// NewProjectFile returns the text of a .super-build.toml with one scheme.
func NewProjectFile(scheme string, s Scheme) ([]byte, error) {
	type entry struct {
		Project   string `toml:"project,omitempty"`
		Workspace string `toml:"workspace,omitempty"`
		Platform  string `toml:"platform"`
	}
	var b bytes.Buffer
	b.WriteString("# Config of super-build. All keys: super-build schema\n")
	enc := toml.NewEncoder(&b)
	enc.Indent = ""
	err := enc.Encode(struct {
		Version       int              `toml:"version"`
		DefaultScheme string           `toml:"default_scheme"`
		Schemes       map[string]entry `toml:"schemes"`
	}{1, scheme, map[string]entry{scheme: {s.Project, s.Workspace, s.Platform}}})
	return b.Bytes(), err
}
