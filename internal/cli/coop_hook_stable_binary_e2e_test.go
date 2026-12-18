//go:build !windows

package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Starting AMQ through a versioned package-manager image must still write and
// recognize the stable link that remains after a package upgrade.
func TestCoopHooksUseStableLinkWhenStartedFromCellarImage(t *testing.T) {
	root := t.TempDir()
	tmp := t.TempDir()
	home := filepath.Join(root, "home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	repo, err := cliTestRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	cellar := filepath.Join(root, "Cellar", "amq", "9.9.9", "bin")
	if err := os.MkdirAll(cellar, 0o700); err != nil {
		t.Fatal(err)
	}
	image := filepath.Join(cellar, "amq")
	buildTestAMQ(t, repo, image)
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(bin, "amq")
	if err := os.Symlink(filepath.Join("..", "Cellar", "amq", "9.9.9", "bin", "amq"), link); err != nil {
		t.Fatal(err)
	}
	env := []string{
		"HOME=" + home, "TMPDIR=" + tmp, "PATH=" + bin + ":/usr/bin:/bin",
		"AMQ_NO_UPDATE_CHECK=1", "CLAUDE_CONFIG_DIR=" + filepath.Join(home, ".claude"),
		"CODEX_HOME=" + filepath.Join(home, ".codex"),
	}
	run := func(args ...string) []byte {
		t.Helper()
		cmd := exec.Command(image, args...)
		cmd.Dir = "/"
		cmd.Env = env
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("Cellar amq %v: %v\n%s", args, err, output)
		}
		return output
	}
	run("coop", "install-hooks")
	settings, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(settings), link) || strings.Contains(string(settings), image) {
		t.Fatalf("installed hooks do not use the stable link %q: %s", link, settings)
	}
	var report struct {
		Checks []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(run("doctor", "--json"), &report); err != nil {
		t.Fatal(err)
	}
	for _, check := range report.Checks {
		if check.Name == "Claude co-op hooks" {
			if check.Status != "ok" {
				t.Fatalf("doctor = %#v", check)
			}
			return
		}
	}
	t.Fatal("doctor omitted the Claude co-op hooks check")
}
