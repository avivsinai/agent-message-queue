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

func TestDiscoverClassifiesConfiguredPushDestinations(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[url \"https://example.invalid/rewritten/\"]\n\tpushInsteadOf = https://example.invalid/alias/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, tc := range []struct {
		name       string
		configure  []string
		owned      []string
		command    string
		wantAction string
		wantRemote string
	}{
		{
			name: "upstream explicit ref selects the protected branch",
			configure: []string{
				"config branch.feature.remote origin",
				"config branch.feature.merge refs/heads/main",
				"config push.default upstream",
			},
			command: "git push --repo=origin main", wantAction: "protected_branch_push",
		},
		{
			name: "push URL replaces fetch ownership",
			configure: []string{
				"config remote.origin.pushurl https://example.invalid/other/project.git",
			},
			command: "git push origin feature", wantAction: "push_non_owned_remote",
		},
		{
			name: "literal URL cannot bypass a push rewrite",
			configure: []string{
				"config url.https://example.invalid/other/.pushInsteadOf https://example.invalid/seat/",
			},
			owned:   []string{"https://example.invalid/seat/project.git"},
			command: "git push https://example.invalid/seat/project.git feature", wantAction: "push_non_owned_remote",
		},
		{
			name: "global push URL rewrite permits its actual owned destination",
			configure: []string{
				"remote set-url origin https://example.invalid/alias/project.git",
			},
			owned:   []string{"https://example.invalid/rewritten/project.git"},
			command: "git push origin feature",
		},
		{
			name: "global push URL rewrite cannot retain source ownership",
			configure: []string{
				"remote set-url origin https://example.invalid/alias/project.git",
			},
			owned:   []string{"https://example.invalid/alias/project.git"},
			command: "git push origin feature", wantAction: "push_non_owned_remote",
		},
		{
			name: "multiple push destinations must all be owned",
			configure: []string{
				"config remote.origin.pushurl https://example.invalid/owned/project.git",
				"config --add remote.origin.pushurl https://example.invalid/other/project.git",
			},
			owned:   []string{"https://example.invalid/owned/project.git"},
			command: "git push origin feature", wantAction: "push_non_owned_remote",
		},
		{
			name: "push URL rewrite cannot retain source ownership",
			configure: []string{
				"config url.https://example.invalid/other/.pushInsteadOf https://example.invalid/seat/",
			},
			owned:   []string{"https://example.invalid/seat/project.git"},
			command: "git push origin feature", wantAction: "push_non_owned_remote",
		},
		{
			name: "multiple owned push destinations can pass",
			configure: []string{
				"config remote.origin.pushurl https://example.invalid/owned/project.git",
				"config --add remote.origin.pushurl https://example.invalid/second/project.git",
			},
			owned:   []string{"https://example.invalid/owned/project.git", "https://example.invalid/second/project.git"},
			command: "git push origin feature",
		},
		{
			name: "pushDefault selects its own remote",
			configure: []string{
				"config branch.feature.remote origin",
				"config branch.feature.merge refs/heads/main",
				"remote add upstream https://example.invalid/upstream/project.git",
				"symbolic-ref refs/remotes/upstream/HEAD refs/remotes/upstream/main",
				"config remote.pushDefault upstream",
				"config push.default current",
			},
			owned:      []string{"https://example.invalid/upstream/project.git"},
			command:    "git push",
			wantRemote: "upstream",
		},
		{
			name: "explicit remote without refspec never inherits tracked origin",
			configure: []string{
				"remote add upstream https://example.invalid/seat/upstream.git",
				"config branch.feature.remote origin",
				"config branch.feature.merge refs/heads/feature",
			},
			owned:   []string{"https://example.invalid/seat/project.git", "https://example.invalid/seat/upstream.git"},
			command: "git push upstream", wantAction: "push_unverified_branch", wantRemote: "origin",
		},
		{
			name: "explicit URL without refspec never inherits tracked origin",
			configure: []string{
				"config branch.feature.remote origin",
				"config branch.feature.merge refs/heads/feature",
			},
			owned:   []string{"https://example.invalid/seat/project.git"},
			command: "git push https://example.invalid/other/project.git", wantAction: "push_unverified_branch", wantRemote: "origin",
		},
		{
			name: "configured refspec is not an ordinary current-branch push",
			configure: []string{
				"config remote.origin.push refs/heads/feature:refs/heads/main",
			},
			command: "git push", wantAction: "destructive_or_unverified_push",
		},
		{
			name: "configured refspec maps an explicit source ref",
			configure: []string{
				"config remote.origin.push refs/heads/feature:refs/heads/main",
			},
			command: "git push origin feature", wantAction: "destructive_or_unverified_push",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			runGit(t, ctx, dir, "init", "-b", "feature")
			runGit(t, ctx, dir, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "initial")
			runGit(t, ctx, dir, "remote", "add", "origin", "https://example.invalid/seat/project.git")
			runGit(t, ctx, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
			runGit(t, ctx, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
			for _, line := range tc.configure {
				runGit(t, ctx, dir, strings.Fields(line)...)
			}
			repository, err := Discover(ctx, dir)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantRemote != "" && repository.PushTarget.Remote != tc.wantRemote {
				t.Fatalf("resolved remote = %q, want %q", repository.PushTarget.Remote, tc.wantRemote)
			}
			input, _ := json.Marshal(map[string]string{"command": tc.command})
			result, err := gate.Decide(gate.Policy{Enabled: true, OwnedPushURLs: tc.owned}, gate.Facts{
				Session: "fixture", Harness: "claude", Cwd: dir, OwnerChannel: "terminal",
				ToolName: "Bash", ToolInput: input, Repository: repository,
			})
			if tc.wantAction == "" {
				if err != nil || result.Decision != gate.Allow {
					t.Fatalf("Decide() = %+v, %v; want allow", result, err)
				}
				return
			}
			if err != nil || result.Decision != gate.Ask || !strings.Contains(result.Action, tc.wantAction) {
				t.Fatalf("Decide() = %+v, %v; want ask containing %q", result, err, tc.wantAction)
			}
		})
	}
}
