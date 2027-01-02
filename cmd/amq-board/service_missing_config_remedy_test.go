package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Regression: service install pointed at other registered handles when the
// selected session's config was absent, instead of naming the working repair.
func TestBoardServiceInstallMissingSessionConfigShowsInitRemedy(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix login service")
	}
	amqExe := buildAnswerCLI(t)
	project := evalSymlinksFatal(t, t.TempDir())
	t.Chdir(project)
	t.Setenv("HOME", project)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(project, "xdg"))
	t.Setenv("TMPDIR", filepath.Join(project, "tmp"))
	t.Setenv("PATH", project+string(os.PathListSeparator)+os.Getenv("PATH"))
	base := filepath.Join(project, ".agent-mail")
	t.Setenv("AMQ_GLOBAL_ROOT", base)
	environment := []string{"HOME=" + project, "USERPROFILE=" + project, "PATH=" + os.Getenv("PATH"), "AMQ_NO_UPDATE_CHECK=1", "AMQ_GLOBAL_ROOT=" + base}
	runAMQ := func(args ...string) []byte {
		t.Helper()
		cmd := exec.Command(amqExe, args...)
		cmd.Env = environment
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("amq %s: %v: %s", strings.Join(args, " "), err, out)
		}
		return out
	}
	runAMQ("init", "--root", base, "--agents", "floor")
	runAMQ("session", "create", "sample", "--root", base)
	child := filepath.Join(base, "sample")
	runAMQ("init", "--root", child, "--agents", "floor")
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	host, err := boardHostID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, identity, host)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	var route boardContext
	if err := json.Unmarshal(runAMQ("env", "--session", "sample", "--json"), &route); err != nil || route.Root != child {
		t.Fatalf("named-session route = %+v, err = %v", route, err)
	}
	exe := filepath.Join(project, "amq-board")
	if err := os.WriteFile(exe, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(amqExe, filepath.Join(project, "amq")); err != nil {
		t.Fatal(err)
	}
	previous := serviceExecutable
	serviceExecutable = func() (string, error) { return exe, nil }
	t.Cleanup(func() { serviceExecutable = previous })
	if err := os.Remove(filepath.Join(child, "meta", "config.json")); err != nil {
		t.Fatal(err)
	}

	code := 0
	stdout, stderr := captureTestOutput(t, func() {
		code = runServiceInstall("sample", []string{"codex", "agy"}, "floor", nil, false, "", serveNetwork{})
	})
	want := "amq init --root '" + child + "' --agents floor,codex,agy"
	if code != exitActionRequired || !strings.Contains(stderr, want) {
		t.Fatalf("install exit = %d, stdout = %q, stderr = %q; want remedy %q", code, stdout, stderr, want)
	}
	if strings.Contains(stderr, "choose distinct handles registered") {
		t.Fatalf("missing config is still misdiagnosed as a handle choice: %q", stderr)
	}
}
