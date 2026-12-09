package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestStableGitEnvironmentRetainsOnlySafeGitSettings(t *testing.T) {
	environ := []string{
		"PATH=/usr/bin", "HOME=/caller", "EMAIL=fixture@example.invalid", "SSH_ASKPASS=/caller/askpass", "SSH_ASKPASS_REQUIRE=force",
		"GIT_EXTERNAL_DIFF=/caller/diff", "GIT_SSH_COMMAND=/caller/ssh", "GIT_SSH=/caller/ssh", "GIT_ASKPASS=/caller/askpass",
		"GIT_ALLOW_PROTOCOL=ssh", "GIT_PROXY_COMMAND=/caller/proxy", "GIT_TEST_NAME=fixture",
		"GIT_DIR=/foreign/.git", "GIT_EXEC_PATH=/foreign/helpers", "GIT_CONFIG_KEY_0=core.hooksPath",
		"GIT_AUTHOR_NAME=foreign", "GIT_AUTHOR_DATE=2024-01-02T03:04:05Z", "GIT_TEST_AUTHORITY=1",
	}
	got := StableGitEnvironment(environ)
	allowed := map[string]bool{
		"GIT_CONFIG_GLOBAL=" + os.DevNull: true,
		"GIT_CONFIG_NOSYSTEM=1":           true,
		"GIT_ATTR_NOSYSTEM=1":             true,
		"GIT_NO_LAZY_FETCH=1":             true,
		"GIT_TERMINAL_PROMPT=0":           true,
		"GIT_OPTIONAL_LOCKS=0":            true,
	}
	for _, entry := range got {
		if strings.HasPrefix(strings.ToUpper(entry), "GIT_") && !allowed[entry] {
			t.Fatalf("unsafe Git setting retained: %q in %#v", entry, got)
		}
		if strings.HasPrefix(entry, "SSH_ASKPASS") {
			t.Fatalf("SSH askpass retained: %q", entry)
		}
	}
	for value := range allowed {
		if countExactEnvironment(got, value) != 1 {
			t.Fatalf("safe Git setting %q missing or duplicated: %#v", value, got)
		}
	}
	for _, retained := range []string{"PATH=/usr/bin", "HOME=/caller", "EMAIL=fixture@example.invalid"} {
		if !containsExactEnvironment(got, retained) {
			t.Fatalf("ordinary process setting lost: %q", retained)
		}
	}
}

func TestStableGitEnvironmentBlocksInheritedHookTripwire(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX process fixture")
	}
	source := t.TempDir()
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run(source, "init", "--quiet")
	if err := os.WriteFile(filepath.Join(source, "task.txt"), []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run(source, "add", "task.txt")
	run(source, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--quiet", "-m", "fixture")
	marker := filepath.Join(t.TempDir(), "inherited-hook-ran")
	script := filepath.Join(t.TempDir(), "inherited-hook")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf ran >"+marker+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_COUNT", "2")
	t.Setenv("GIT_CONFIG_KEY_0", "core.hooksPath")
	t.Setenv("GIT_CONFIG_VALUE_0", filepath.Dir(script))
	t.Setenv("GIT_CONFIG_KEY_1", "log.showSignature")
	t.Setenv("GIT_CONFIG_VALUE_1", "true")
	for _, key := range []string{"GIT_EXTERNAL_DIFF", "GIT_SSH_COMMAND", "GIT_SSH", "GIT_ASKPASS", "GIT_PROXY_COMMAND", "GIT_TEST_NAME"} {
		t.Setenv(key, script)
	}
	cmd := exec.Command("git", "clone", "--quiet", source, filepath.Join(t.TempDir(), "clone"))
	cmd.Env = StableGitEnvironment(os.Environ())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("safely scrubbed clone failed: %v: %s", err, out)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("inherited Git configuration executed its hook")
	}
}

func containsExactEnvironment(environ []string, value string) bool {
	return countExactEnvironment(environ, value) != 0
}

func countExactEnvironment(environ []string, value string) int {
	count := 0
	for _, entry := range environ {
		if entry == value {
			count++
		}
	}
	return count
}
