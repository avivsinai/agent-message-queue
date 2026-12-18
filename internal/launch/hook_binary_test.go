package launch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fakeHomebrewAMQ(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	// Keep the fake installation outside the temporary-build refusal root.
	t.Setenv("TMPDIR", t.TempDir())
	cellar := filepath.Join(root, "Cellar", "amq", "9.9.9", "bin")
	if err := os.MkdirAll(cellar, 0o700); err != nil {
		t.Fatal(err)
	}
	image := filepath.Join(cellar, "amq")
	if err := os.WriteFile(image, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(bin, "amq")
	if err := os.Symlink(filepath.Join("..", "Cellar", "amq", "9.9.9", "bin", "amq"), link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	return link
}

func TestHookAMQExecutableKeepsStableHomebrewLink(t *testing.T) {
	link := fakeHomebrewAMQ(t)
	project := filepath.Join(filepath.Dir(filepath.Dir(link)), "project")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(link)
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{link, resolved} {
		for _, root := range []string{project, ""} {
			got, err := HookAMQExecutable(input, root)
			if err != nil {
				t.Fatal(err)
			}
			if got != link {
				t.Fatalf("hook path for %q = %q, want stable link %q", input, got, link)
			}
		}
	}
}

func TestClaudePlanUsesStableHookBinary(t *testing.T) {
	link := fakeHomebrewAMQ(t)
	_, executable := testExecutable(t, ClaudeProvider)
	adapter := NewClaudeAdapter(executable)
	request := planRequest(t.TempDir(), "claude")
	request.AMQExecutable = link
	request.ProviderVersion = "2.1.78"
	request.EnvOverlay["AMQ_SEAT_STATUS"] = "1"
	plan, err := adapter.PlanFresh(request)
	if err != nil {
		t.Fatal(err)
	}
	settings := claudePlanSettings(t, plan)
	if !strings.Contains(settings, link) || strings.Contains(settings, "Cellar") {
		t.Fatalf("settings do not use the stable link: %s", settings)
	}
}
