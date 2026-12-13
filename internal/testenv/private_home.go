package testenv

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// RunWithPrivateHome runs a package's tests with every default queue, home,
// and Go temporary path under one private tree. Go build and module caches
// keep their configured locations. Optional cleanup runs after the tests and
// before the private tree is removed.
func RunWithPrivateHome(m *testing.M, cleanup ...func()) {
	realHome, homeErr := os.UserHomeDir()
	if homeErr == nil {
		realHome, homeErr = filepath.Abs(realHome)
	}
	goPath := os.Getenv("GOPATH")
	if goPath == "" {
		if homeErr != nil {
			_, _ = fmt.Fprintf(os.Stderr, "resolve GOPATH without HOME: %v\n", homeErr)
			os.Exit(1)
		}
		goPath = filepath.Join(realHome, "go")
	}
	moduleCache := os.Getenv("GOMODCACHE")
	if moduleCache == "" {
		moduleCache = filepath.Join(filepath.SplitList(goPath)[0], "pkg", "mod")
	}
	buildCache := os.Getenv("GOCACHE")
	if buildCache == "" {
		cacheHome, err := os.UserCacheDir()
		if err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "resolve GOCACHE without HOME: %v\n", err)
			os.Exit(1)
		}
		buildCache = filepath.Join(cacheHome, "go-build")
	}
	base, err := filepath.Abs(os.TempDir())
	if err == nil {
		base, err = filepath.EvalSymlinks(base)
	}
	if err == nil {
		base = privateRootBase(base)
		base, err = filepath.Abs(base)
	}
	if err == nil {
		base, err = filepath.EvalSymlinks(base)
	}
	var root string
	if err == nil {
		root, err = makePrivateRoot(base)
	}
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "create private test home: %v\n", err)
		os.Exit(1)
	}
	home := filepath.Join(root, "home")
	ClearSessionRouting()
	for _, name := range []string{"AM_ME", "AMQ_REMOTE_BINDING", "CLAUDE_CONFIG_DIR", "CODEX_HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME"} {
		_ = os.Unsetenv(name)
	}
	for _, value := range []struct{ name, value string }{
		{"GOCACHE", buildCache},
		{"GOMODCACHE", moduleCache},
		{"GOPATH", goPath},
		{"HOME", home},
		{"USERPROFILE", home},
		{"HOMEDRIVE", filepath.VolumeName(home)},
		{"HOMEPATH", strings.TrimPrefix(home, filepath.VolumeName(home))},
		{"TMPDIR", filepath.Join(root, "tmp")},
		{"TMP", filepath.Join(root, "tmp")},
		{"TEMP", filepath.Join(root, "tmp")},
		{"GOTMPDIR", filepath.Join(root, "tmp")},
		{"AM_ROOT", filepath.Join(root, "queue")},
		{"AMQ_GLOBAL_ROOT", filepath.Join(root, "global")},
		{"AMQ_CACHE_DIR", filepath.Join(root, "cache")},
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
	if err := removePrivateTree(root); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "remove private test home: %v\n", err)
		code = 1
	}
	os.Exit(code)
}

func removePrivateTree(root string) error {
	var err error
	for attempt := 0; attempt < 10; attempt++ {
		err = os.RemoveAll(root)
		if err == nil {
			return nil
		}
		// A child can close its last file just after m.Run returns. Bound this
		// grace to 100 ms, then report writers that still outlive the tests.
		time.Sleep(10 * time.Millisecond)
	}
	return err
}

const privateRootPattern = ".amq-t-"

// SHORTCUT: measured from cmd/amq-remote startServe endpoint paths. A deeper
// remote-test socket can exceed bind's limit on a long TMPDIR; measure the new
// maximum or give that test its own short socket directory.
const remoteSocketSuffixMax = 73

// privateRootBase respects the caller's temp directory while the longest
// socket path used by the remote tests fits. Reserve that suffix plus
// MkdirTemp's worst ten-digit suffix and fall back to /tmp only at the limit.
func privateRootBase(tempDir string) string {
	if runtime.GOOS == "windows" {
		return tempDir
	}
	limit := 108
	if runtime.GOOS == "darwin" {
		limit = 104
	}
	if len(tempDir)+1+len(privateRootPattern)+10+remoteSocketSuffixMax >= limit {
		return "/tmp"
	}
	return tempDir
}

// makePrivateRoot creates one private tree and removes it if setup fails. A
// test binary killed with SIGKILL cannot run TestMain cleanup and leaves one
// .amq-t-N folder for the operating system's temporary-directory cleaner.
func makePrivateRoot(base string) (string, error) {
	root, err := os.MkdirTemp(base, privateRootPattern)
	if err != nil {
		return "", err
	}
	root, err = filepath.EvalSymlinks(root)
	if err == nil {
		err = refuseAncestorAMQ(root)
	}
	for _, dir := range []string{"home", "tmp", "cache"} {
		if err == nil {
			err = os.MkdirAll(filepath.Join(root, dir), 0o700)
		}
	}
	if err != nil {
		_ = os.RemoveAll(root)
		return "", err
	}
	return root, nil
}

func refuseAncestorAMQ(root string) error {
	for dir := root; ; {
		for _, name := range []string{".amqrc", ".agent-mail"} {
			path := filepath.Join(dir, name)
			_, err := os.Lstat(path)
			switch {
			case err == nil:
				return fmt.Errorf("remove or move %s: private test roots need no AMQ config or queue above them", path)
			case !errors.Is(err, os.ErrNotExist):
				return fmt.Errorf("check private test root ancestor %s: %w", path, err)
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		dir = parent
	}
}
