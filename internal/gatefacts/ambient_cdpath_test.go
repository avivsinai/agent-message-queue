package gatefacts

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/gate"
)

func TestAmbientCDPATHAsksOnlyForLaterPathOperations(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, outside := filepath.Join(base, "root"), filepath.Join(base, "outside")
	if err := os.MkdirAll(filepath.Join(root, "inside"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(outside, "inside"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "inside", "victim"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, set := range []bool{false, true} {
		t.Run(map[bool]string{false: "unset", true: "set"}[set], func(t *testing.T) {
			t.Setenv("CDPATH", outside)
			if !set {
				if err := os.Unsetenv("CDPATH"); err != nil {
					t.Fatal(err)
				}
			}
			facts := gate.Facts{Cwd: root, OwnerChannel: "terminal", ToolName: "Bash", Repository: gate.Repository{Worktree: root, ResolvedWorktree: root}}
			facts.ToolInput, _ = json.Marshal(map[string]string{"command": "cd inside && rm -f victim"})
			facts = ResolveDirectories(context.Background(), facts)
			result, err := gate.Decide(gate.Policy{Enabled: true}, facts)
			if err != nil || result.Decision != gate.Ask || facts.DirectoryResolutionComplete {
				t.Fatalf("ambient CDPATH repro = %+v, complete=%v, %v", result, facts.DirectoryResolutionComplete, err)
			}
		})
	}
	for _, test := range []struct{ name, command string }{
		{name: "read-only keeps outcome", command: "cd inside && git status"},
		{name: "explicit relative keeps outcome", command: "cd ./inside && rm -f victim"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("CDPATH", outside)
			facts := gate.Facts{Cwd: root, OwnerChannel: "terminal", ToolName: "Bash", Repository: gate.Repository{Worktree: root, ResolvedWorktree: root}}
			facts.ToolInput, _ = json.Marshal(map[string]string{"command": test.command})
			facts = ResolveDirectories(context.Background(), facts)
			result, err := gate.Decide(gate.Policy{Enabled: true}, facts)
			if err != nil || result.Decision != gate.Allow {
				t.Fatalf("%s = %+v, %v", test.name, result, err)
			}
		})
	}
}
