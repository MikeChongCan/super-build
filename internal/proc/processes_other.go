//go:build !darwin

package proc

import "errors"

// Builds run only on macOS. On other systems a stopped run ends its process group and nothing else.
func processes() ([]process, error) { return nil, errors.ErrUnsupported }
