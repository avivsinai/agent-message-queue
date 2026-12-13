package testenv

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var testOriginalHome string

func TestMain(m *testing.M) {
	testOriginalHome = os.Getenv("HOME")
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
	if original, err := filepath.EvalSymlinks(testOriginalHome); err == nil && testPathWithin(original, root) {
		t.Fatal("private root is inside the original home")
	}
	if homeInfo.Mode().Perm() != 0o700 {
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
		if !testPathWithin(root, path.value) {
			t.Fatalf("%s escapes the private root", path.name)
		}
	}
	for _, name := range []string{"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME"} {
		if value := os.Getenv(name); value != "" {
			t.Fatalf("%s retained an external path", name)
		}
	}
}

func TestPrivateHomeWithoutOriginalHome(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestPrivateHomeContainsTempAndStatePaths$")
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "HOME=") && !strings.HasPrefix(entry, "USERPROFILE=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "GOPATH="+os.Getenv("GOPATH"), "GOMODCACHE="+os.Getenv("GOMODCACHE"), "GOCACHE="+os.Getenv("GOCACHE"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("run without HOME: %v\n%s", err, out)
	}
}

func TestPrivateRootRefusesAncestorAmqrc(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "nested")
	if err := os.Mkdir(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".amqrc"), []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := refuseAncestorAmqrc(nested); err == nil {
		t.Fatal("private root accepted an ancestor .amqrc")
	}
}

func testPathWithin(base, path string) bool {
	rel, err := filepath.Rel(base, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
