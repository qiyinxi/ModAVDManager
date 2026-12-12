//go:build !darwin || !arm64

package host

import (
	"path/filepath"
	"strings"
)

func managerRootIdentity(path string) string { return strings.ToLower(filepath.Clean(path)) }
