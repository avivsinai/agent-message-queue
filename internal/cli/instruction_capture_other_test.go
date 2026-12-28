//go:build !darwin

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Review finding: unsupported platforms could save an enabled agy capture
// configuration even though installation was refused.
func TestInstructionConfigureRefusesUnsupportedAgy(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	err := runInstructionConfigure([]string{"--root", root, "--seat", "lead", "--harness", "agy",
		"--native-session", agyTestConversationForCLI, "--target-id", "agy:lead", "--instance", "wake-owner", "--enable", "--json"})
	if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "requires macOS") {
		t.Fatalf("unsupported agy configure error = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, "agents", "lead", "extensions", "instructions", "capture.json")); !os.IsNotExist(statErr) {
		t.Fatalf("unsupported configure saved capture settings: %v", statErr)
	}
}

const agyTestConversationForCLI = "01a165af-5f6d-7270-bb60-671490b46ea1"
