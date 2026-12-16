package gatefacts

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/gate"
)

func TestRecursiveDeleteApprovalResolvesRealSymlinks(t *testing.T) {
	base := t.TempDir()
	seat, outside := filepath.Join(base, "seat"), filepath.Join(base, "outside")
	for _, dir := range []string{filepath.Join(seat, "build"), outside} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(seat, "file.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(seat, "link")); err != nil {
		t.Fatal(err)
	}
	var policy gate.Policy
	if err := json.Unmarshal([]byte(`{"enabled":true,"require_recursive_delete_approval":true}`), &policy); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		command, action string
		allow           bool
	}{
		{command: "rm -rf build", action: "recursive_delete"},
		{command: "rm file.txt", allow: true},
		{command: "rm -rf ../outside", action: "file_delete_outside_worktree"},
		{command: "rm -rf link/build", action: "file_delete_outside_worktree"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			facts := gate.Facts{Cwd: seat, OwnerChannel: "terminal", ToolName: "Bash", Repository: gate.Repository{Worktree: seat, ResolvedWorktree: seat}}
			facts.ToolInput, _ = json.Marshal(map[string]string{"command": tc.command})
			result, err := gate.Decide(policy, ResolveDirectories(context.Background(), facts))
			if tc.allow {
				if err != nil || result.Decision != gate.Allow {
					t.Fatalf("Decide() = %+v, %v; want allow", result, err)
				}
				return
			}
			if err != nil || result.Decision != gate.Ask || !strings.Contains(result.Action, tc.action) {
				t.Fatalf("Decide() = %+v, %v; want ask containing %q", result, err, tc.action)
			}
		})
	}
}
