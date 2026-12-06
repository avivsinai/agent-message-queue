package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// Configured Claude homes reach only Claude's bounded auth read; Codex's
// request and cadence remain separate for the same configured fleet.
func TestLimitsRequestUsesConfiguredHarnessHomes(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"codex", "claude"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	claudeHome, codexHome := filepath.Join(dir, "c-home"), filepath.Join(dir, "x-home")
	homes := map[string][]string{boardusage.Claude: {claudeHome}, boardusage.Codex: {codexHome}}
	got := limitsRequest(homes, 3*time.Second)
	if got.Claude.Bin != filepath.Join(dir, "claude") || !slices.Equal(got.Claude.Homes, []string{claudeHome}) {
		t.Errorf("Claude request = %+v", got.Claude)
	}
	if got.Codex.Bin != filepath.Join(dir, "codex") || !slices.Equal(got.Codex.Homes, []string{codexHome}) {
		t.Errorf("Codex request = %+v", got.Codex)
	}
	if got.Interval != 5*time.Minute || got.Deadline != 3*time.Second {
		t.Errorf("cadence = %s, deadline = %s", got.Interval, got.Deadline)
	}
}
