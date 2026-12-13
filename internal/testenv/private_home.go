package testenv

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// RunWithPrivateHome runs a package's tests with every default queue, home,
// and Go temporary path under one private tree. Go build and module caches
// keep their configured locations. Optional cleanup runs after the tests and
// before the private tree is removed.
func RunWithPrivateHome(m *testing.M, cleanup ...func()) {
	root, err := os.MkdirTemp("", "amq-test-private-home-")
	if err == nil {
		root, err = filepath.EvalSymlinks(root)
	}
	if err == nil {
		err = os.MkdirAll(filepath.Join(root, "home"), 0o700)
	}
	if err == nil {
		err = os.MkdirAll(filepath.Join(root, "gotmp"), 0o700)
	}
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "create private test home: %v\n", err)
		os.Exit(1)
	}
	ClearSessionRouting()
	for _, name := range []string{"AM_ME", "AMQ_REMOTE_BINDING", "CLAUDE_CONFIG_DIR", "CODEX_HOME", "XDG_CONFIG_HOME"} {
		_ = os.Unsetenv(name)
	}
	for _, value := range []struct{ name, value string }{
		{"HOME", filepath.Join(root, "home")},
		{"USERPROFILE", filepath.Join(root, "home")},
		{"AM_ROOT", filepath.Join(root, "queue")},
		{"AMQ_GLOBAL_ROOT", filepath.Join(root, "global")},
		{"GOTMPDIR", filepath.Join(root, "gotmp")},
	} {
		if err := os.Setenv(value.name, value.value); err != nil {
			_ = os.RemoveAll(root)
			_, _ = fmt.Fprintf(os.Stderr, "set private test home %s: %v\n", value.name, err)
			os.Exit(1)
		}
	}
	code := m.Run()
	for _, fn := range cleanup {
		fn()
	}
	if err := os.RemoveAll(root); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "remove private test home: %v\n", err)
		code = 1
	}
	os.Exit(code)
}
