// Package skills holds the agent skill of this repository. Tools that install skills from a git
// repository read the same file that the binary contains.
package skills

import _ "embed"

// SuperBuild is super-build/SKILL.md.
//
//go:embed super-build/SKILL.md
var SuperBuild []byte
