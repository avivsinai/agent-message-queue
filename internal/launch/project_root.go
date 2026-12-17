package launch

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ResolveProjectRoot resolves a project root to an absolute, real directory.
// Parent symlinks are followed, but the leaf itself must not be a symlink.
func ResolveProjectRoot(value, originalCWD string) (string, error) {
	resolved := strings.TrimSpace(value)
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(originalCWD, resolved)
	}
	abs, err := filepath.Abs(filepath.Clean(resolved))
	if err != nil {
		return "", fmt.Errorf("resolve --project-root: %w", err)
	}
	parent, leaf := filepath.Split(abs)
	if leaf == "" {
		return "", fmt.Errorf("--project-root %q is not a directory", value)
	}
	canonicalParent, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return "", fmt.Errorf("--project-root %q does not exist", value)
	}
	leafPath := filepath.Join(canonicalParent, leaf)
	info, err := os.Lstat(leafPath)
	if err != nil {
		return "", fmt.Errorf("--project-root %q does not exist", value)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("--project-root %q is a symlink; pass the real directory", value)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("--project-root %q is not a directory", value)
	}
	return leafPath, nil
}
