package testenv

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/route"
)

var testOriginalHome, testOriginalTempDir string

func TestMain(m *testing.M) {
	testOriginalHome, _ = os.UserHomeDir()
	testOriginalTempDir = os.TempDir()
	RunWithPrivateHome(m)
}

func TestPrivateHomeContainsTempAndStatePaths(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	homeInfo, err := os.Stat(home)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Dir(home)
	if realInfo, err := os.Stat(testOriginalHome); err == nil && os.SameFile(homeInfo, realInfo) {
		t.Fatal("package tests still use the original home")
	}
	if original, err := filepath.EvalSymlinks(testOriginalHome); err == nil && privatePathWithin(original, root) {
		t.Fatal("private root is inside the original home")
	}
	base, err := filepath.Abs(testOriginalTempDir)
	if err == nil {
		base, err = filepath.EvalSymlinks(base)
	}
	if err == nil && runtime.GOOS != "windows" {
		originalHome, homeErr := filepath.EvalSymlinks(testOriginalHome)
		if homeErr == nil && privatePathWithin(originalHome, base) {
			base, err = filepath.EvalSymlinks("/tmp")
		}
	}
	if err != nil || !privatePathWithin(base, root) {
		t.Fatal("private root is outside the expected temp directory")
	}
	if ceiling := os.Getenv(testWalkCeilingEnv); ceiling != root {
		t.Fatalf("walk ceiling = %q, want private root %q", ceiling, root)
	}
	if !homeInfo.IsDir() {
		t.Fatal("private home is not a directory")
	}
	if runtime.GOOS != "windows" && homeInfo.Mode().Perm() != 0o700 {
		t.Fatalf("private home mode = %o", homeInfo.Mode().Perm())
	}
	for _, path := range []struct{ name, value string }{
		{"TMPDIR", os.Getenv("TMPDIR")},
		{"TMP", os.Getenv("TMP")},
		{"TEMP", os.Getenv("TEMP")},
		{"GOTMPDIR", os.Getenv("GOTMPDIR")},
		{"os.TempDir", os.TempDir()},
		{"t.TempDir", t.TempDir()},
		{"AMQ_CACHE_DIR", os.Getenv("AMQ_CACHE_DIR")},
		{"AM_ROOT", os.Getenv("AM_ROOT")},
		{"AMQ_GLOBAL_ROOT", os.Getenv("AMQ_GLOBAL_ROOT")},
	} {
		if !privatePathWithin(root, path.value) {
			t.Fatalf("%s escapes the private root", path.name)
		}
	}
	for _, name := range []string{"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME"} {
		if value := os.Getenv(name); value != "" {
			t.Fatalf("%s retained an external path", name)
		}
	}
}

func TestPrivateHomeCeilingBlocksAncestorState(t *testing.T) {
	const hostileEnv = "AMQ_TESTENV_HOSTILE_TEMP"
	outer := os.Getenv(hostileEnv)
	if outer != "" {
		canonicalOuter, err := filepath.EvalSymlinks(outer)
		if err != nil {
			t.Fatal(err)
		}
		canonicalTemp, err := filepath.EvalSymlinks(os.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if !privatePathWithin(canonicalOuter, canonicalTemp) {
			t.Fatalf("hostile fixture is not an ancestor of child temp directory")
		}
		probe := t.TempDir()
		walker := route.Walker{Stop: canonicalOuter}
		if _, err := walker.FindAmqrc(probe); !errors.Is(err, route.ErrAmqrcNotFound) {
			t.Fatalf("walk escaped the private ceiling: %v", err)
		}
		if root, found := walker.FindRootInParents(probe, ".agent-mail"); found {
			t.Fatalf("walk found an ancestor queue at %s", root)
		}
		return
	}
	outer = t.TempDir()
	if err := os.WriteFile(filepath.Join(outer, ".amqrc"), []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(outer, ".agent-mail"), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestPrivateHomeCeilingBlocksAncestorState$")
	cmd.Env = append(os.Environ(), "TMPDIR="+outer, "GOTMPDIR="+outer, "TMP="+outer, "TEMP="+outer, hostileEnv+"="+outer)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("hostile temp parent: %v\n%s", err, out)
	}
}

func TestPrivateHomeWithoutOriginalHome(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestPrivateHomeContainsTempAndStatePaths$")
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "HOME=") && !strings.HasPrefix(entry, "USERPROFILE=") && !strings.HasPrefix(entry, "HOMEDRIVE=") && !strings.HasPrefix(entry, "HOMEPATH=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "GOPATH="+os.Getenv("GOPATH"), "GOMODCACHE="+os.Getenv("GOMODCACHE"), "GOCACHE="+os.Getenv("GOCACHE"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("run without HOME: %v\n%s", err, out)
	}
}

func TestPrivateHomeTempInsideOriginalHome(t *testing.T) {
	home := t.TempDir()
	temp := filepath.Join(home, "t")
	if err := os.Mkdir(temp, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestPrivateHomeContainsTempAndStatePaths$")
	cmd.Env = append(os.Environ(), "HOME="+home, "USERPROFILE="+home, "TMPDIR="+temp, "GOTMPDIR="+temp, "TMP="+temp, "TEMP="+temp)
	out, err := cmd.CombinedOutput()
	if runtime.GOOS == "windows" {
		if err == nil || !strings.Contains(string(out), "private test temp directory is inside the original home") {
			t.Fatalf("nested TEMP was not refused before tests: %v\n%s", err, out)
		}
		entries, readErr := os.ReadDir(temp)
		if readErr != nil {
			t.Fatal(readErr)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), privateRootPattern) {
				t.Fatalf("nested TEMP created private root %s before refusal", entry.Name())
			}
		}
		return
	}
	if err != nil {
		t.Fatalf("run with TMPDIR inside HOME: %v\n%s", err, out)
	}
}

func TestPrivateHomeTempFallbackStillInsideOriginalHome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix /tmp fallback")
	}
	home, err := filepath.EvalSymlinks("/tmp")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestPrivateHomeContainsTempAndStatePaths$")
	cmd.Env = append(os.Environ(), "HOME="+home, "USERPROFILE="+home, "TMPDIR="+home, "GOTMPDIR="+home, "TMP="+home, "TEMP="+home)
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "private test temp directory is inside the original home") {
		t.Fatalf("unsafe /tmp fallback was not refused: %v\n%s", err, out)
	}
}
