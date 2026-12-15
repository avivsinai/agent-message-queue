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

func TestDirectoryChangeThroughSymlinkAsks(t *testing.T) {
	base := t.TempDir()
	primary, linked := filepath.Join(base, "primary"), filepath.Join(base, "linked")
	for _, dir := range []string{
		primary, linked,
		filepath.Join(primary, "sub"), filepath.Join(linked, "inside"),
		filepath.Join(linked, "a"), filepath.Join(linked, "b"),
		filepath.Join(linked, "sub", "deeper"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range map[string]string{
		"primary-link": primary,
		"up":           base,
		"deep":         filepath.Join(linked, "sub", "deeper"),
		"link":         primary,
		"dangling":     filepath.Join(primary, "missing"),
		"a/b":          primary,
		"ps":           filepath.Join(primary, "sub"),
	} {
		if err := os.Symlink(target, filepath.Join(linked, name)); err != nil {
			t.Fatal(err)
		}
	}
	repository := gate.Repository{Worktree: linked, ResolvedWorktree: linked}
	for _, command := range []string{"cd primary-link && git status", "cd inside && git status"} {
		want := gate.Ask
		if command == "cd inside && git status" {
			want = gate.Allow
		}
		facts := gate.Facts{Cwd: linked, OwnerChannel: "terminal", Repository: repository, ToolName: "Bash"}
		facts.ToolInput, _ = json.Marshal(map[string]string{"command": command})
		result, err := gate.Decide(gate.Policy{Enabled: true}, ResolveDirectories(context.Background(), facts))
		if err != nil || result.Decision != want {
			t.Fatalf("happy path %q = %+v, %v", command, result, err)
		}
	}
	rows := []struct {
		name, command, action string
		decision              string
	}{
		{name: "missing-ancestor", command: "mkdir -p linked/sub && cd linked/sub && git status"},
		{name: "chained-cd", command: "cd ./inside && cd .. && git status"},
		{name: "relative-rm-after-cd", command: "cd ./inside && rm -rf ../newdir/x"},
		{name: "exported-CDPATH", command: "export CDPATH=/tmp; cd inside && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "CDPATH-operand", command: "cd CDPATH=other dir", decision: gate.Ask, action: "unverified_shell"},
		{name: "untrusted-subshell", command: "(cd ./sub); rm -rf ../x", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "untrusted-separator", command: "cd ./sub; rm -rf up/x", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "wrapped-interpreter-cd", command: "env bash -c 'cd ./sub' && rm -rf ../x", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "repeated-relative-deletion", command: "rm -f x && cd ./sub && rm -f x"},
		{name: "repeated-key-third-candidate", command: "cd ./sub && rm -f up/x && cd ../inside && rm -f up/y && cd .. && rm -f up/z", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "repeated-key-outside-then-inside", command: "rm -f up/y && cd ./sub && rm -f up/x", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "untrusted-cd-to-primary", command: "(cd ./sub); cd ../primary && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "wrapped-cd", command: "env cd ./sub && rm -rf ../x", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "enable-replaces-cd", command: "enable -n cd && cd ./sub && rm -rf ../x", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "redirected-cd", command: "cd inside >/dev/null && git status"},
		{name: "separator-earlier-deletion", command: "rm -f b/y; cd ./a && rm -rf b/x", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "symlink-logical-cd", command: "cd ./deep && cd ../.. && rm -rf x", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "cd-P-physical-parent", command: "cd -P link/..", decision: gate.Ask, action: "unverified_shell"},
		{name: "raw-deletion-keys", command: "rm -f a ps/../x b", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "git-metadata", command: "rm -rf .git", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "bare-cd", command: "cd", decision: gate.Ask, action: "unverified_shell"},
		{name: "dangling-link", command: "cd dangling", decision: gate.Ask, action: "unverified_shell"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			facts := gate.Facts{Cwd: linked, OwnerChannel: "terminal", Repository: repository, ToolName: "Bash"}
			facts.ToolInput, _ = json.Marshal(map[string]string{"command": row.command})
			result, err := gate.Decide(gate.Policy{Enabled: true}, ResolveDirectories(context.Background(), facts))
			want := row.decision
			if want == "" {
				want = gate.Allow
			}
			if err != nil || result.Decision != want || want == gate.Ask && !strings.Contains(result.Action, row.action) {
				t.Fatalf("Decide() = %+v, %v", result, err)
			}
		})
	}
	t.Run("Delete-through-primary-link", func(t *testing.T) {
		facts := gate.Facts{Cwd: linked, OwnerChannel: "terminal", Repository: repository, ToolName: "Delete"}
		facts.ToolInput, _ = json.Marshal(map[string]string{"path": "primary-link/"})
		result, err := gate.Decide(gate.Policy{Enabled: true}, ResolveDirectories(context.Background(), facts))
		if err != nil || result.Decision != gate.Ask {
			t.Fatalf("Delete result = %+v, %v", result, err)
		}
	})
}

func TestCDPATHExplicitRelativeOperandsKeepMainBehavior(t *testing.T) {
	primary := filepath.Join(t.TempDir(), "primary")
	if err := os.MkdirAll(filepath.Join(primary, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{
		"export CDPATH=..; cd ./sub && make",
		"export CDPATH=/tmp; cd ../primary && make",
	} {
		facts := gate.Facts{Cwd: primary, OwnerChannel: "terminal", Repository: gate.Repository{Worktree: primary, ResolvedWorktree: primary}, ToolName: "Bash"}
		facts.ToolInput, _ = json.Marshal(map[string]string{"command": command})
		result, err := gate.Decide(gate.Policy{Enabled: true}, ResolveDirectories(context.Background(), facts))
		if err != nil || result.Decision != gate.Allow {
			t.Fatalf("CDPATH exception %q = %+v, %v", command, result, err)
		}
	}
}
