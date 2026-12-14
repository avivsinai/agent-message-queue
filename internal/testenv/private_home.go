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

	"github.com/avivsinai/agent-message-queue/internal/route"
)

const testWalkCeilingEnv = "AMQ_TEST_WALK_CEILING"

// RunWithPrivateHome runs a package's tests with every default queue, home,
// and Go temporary path under one private tree. Go build and module caches
// keep their configured locations. Optional cleanup runs after the tests and
// before the private tree is removed.
func RunWithPrivateHome(m *testing.M, cleanup ...func()) {
	RunWithPrivateHomeAndSetup(m, nil, cleanup...)
}

// RunWithPrivateHomeAndSetup runs package-specific setup after the private
// environment is installed and before m.Run.
func RunWithPrivateHomeAndSetup(m *testing.M, setup func(), cleanup ...func()) {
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
	if err == nil && homeErr == nil {
		canonicalHome := realHome
		if resolved, resolveErr := filepath.EvalSymlinks(realHome); resolveErr == nil {
			canonicalHome = resolved
		}
		if privatePathWithin(canonicalHome, base) && runtime.GOOS != "windows" {
			base, err = filepath.EvalSymlinks("/tmp")
		}
		if err == nil && privatePathWithin(canonicalHome, base) {
			// Refuse before creating a replacement HOME inside the original
			// HOME. Windows has no verified fallback; Unix also rechecks /tmp.
			err = errors.New("private test temp directory is inside the original home")
		}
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
		{testWalkCeilingEnv, root},
	} {
		if err := os.Setenv(value.name, value.value); err != nil {
			_ = os.RemoveAll(root)
			_, _ = fmt.Fprintf(os.Stderr, "set private test home %s: %v\n", value.name, err)
			os.Exit(1)
		}
	}
	route.SetTestWalkCeiling(root)
	if setup != nil {
		setup()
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

func privatePathWithin(base, path string) bool {
	rel, err := filepath.Rel(base, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

const privateRootPattern = ".amq-t-"

// makePrivateRoot creates one private tree and removes it if setup fails. A
// test binary killed with SIGKILL cannot run TestMain cleanup and leaves one
// .amq-t-N folder for the operating system's temporary-directory cleaner.
func makePrivateRoot(base string) (string, error) {
	root, err := os.MkdirTemp(base, privateRootPattern)
	if err != nil {
		return "", err
	}
	root, err = filepath.EvalSymlinks(root)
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
