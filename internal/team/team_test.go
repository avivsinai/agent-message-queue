package team

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

func TestCreateAndListTeamUsesSessionAndWorktrees(t *testing.T) {
	ctx := context.Background()
	root := initializedRoot(t)
	repo := initializedRepo(t)
	var prepared launchapi.PrepareRequestV1
	deps := fakeLaunchDependencies(t, &prepared)
	result, err := Create(ctx, deps, Spec{Root: root, Repo: repo, Name: "alpha", Coders: []CoderSpec{{Program: "pi", Model: "provider/model:high"}, {Program: "pi", Model: "other/model"}}})
	if err != nil {
		t.Fatal(err)
	}
	if result.Record.State != "open" || result.Record.Session != "alpha" || len(result.Commands) != 3 {
		t.Fatalf("result = %#v", result)
	}
	for _, coder := range result.Record.Coders {
		if info, err := os.Stat(filepath.Join(coder.Worktree, ".git")); err != nil || !info.Mode().IsRegular() {
			t.Fatalf("worktree %s: %v", coder.Worktree, err)
		}
	}
	if result.Record.Lead.Worktree != result.Record.Repo {
		t.Fatalf("first lead worktree = %s", result.Record.Lead.Worktree)
	}
	if prepared.Target.SessionRoot != filepath.Join(root, "alpha") || prepared.Target.Session != "alpha" {
		t.Fatalf("target = %#v", prepared.Target)
	}
	for i, want := range []string{"provider/model:high", "other/model"} {
		participant := prepared.Intent.Participants[i+1]
		if len(participant.Args) != 2 || participant.Args[0] != "--model" || participant.Args[1] != want {
			t.Fatalf("coder args = %q", participant.Args)
		}
		if participant.Cwd.Path != result.Record.Coders[i].Worktree {
			t.Fatalf("coder cwd = %q", participant.Cwd.Path)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "extensions", "amq-team", "manifest.json")); err != nil {
		t.Fatal(err)
	}
	records, err := List(root)
	if err != nil || len(records) != 1 || records[0].SubjectDigest != result.Record.SubjectDigest {
		t.Fatalf("List = %#v, %v", records, err)
	}

	second, err := Create(ctx, deps, Spec{Root: root, Repo: repo, Name: "beta"})
	if err != nil {
		t.Fatal(err)
	}
	if second.Record.Lead.Worktree != filepath.Join(second.Record.Repo, ".worktrees", "beta-lead") {
		t.Fatalf("second lead = %s", second.Record.Lead.Worktree)
	}
	if info, err := os.Stat(filepath.Join(second.Record.Lead.Worktree, ".git")); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("second lead worktree: %v", err)
	}
	records, err = List(root)
	if err != nil || len(records) != 2 || records[0].Name != "alpha" || records[1].Name != "beta" {
		t.Fatalf("List = %#v, %v", records, err)
	}
}

func fakeLaunchDependencies(t *testing.T, prepared *launchapi.PrepareRequestV1) Dependencies {
	t.Helper()
	return Dependencies{
		AMQPath: "/usr/bin/amq",
		Prepare: func(_ context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, error) {
			*prepared = request
			return launchapi.PrepareResultV1{SubjectSchema: launchapi.SubjectSchemaV2, SubjectDigest: "sha256:" + strings.Repeat("a", 64)}, nil
		},
		Apply: func(_ context.Context, request launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error) {
			result := launchapi.ApplyResultV1{SubjectDigest: request.SubjectDigest}
			for _, participant := range request.Prepare.Intent.Participants {
				result.Commands = append(result.Commands, launchapi.CommandV1{Argv: []string{"amq", "coop", "exec", participant.Handle}, Cwd: participant.Cwd.Path})
			}
			return result, nil
		},
	}
}

func initializedRoot(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "mail")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{Version: 1}, false); err != nil {
		t.Fatal(err)
	}
	return root
}

func initializedRepo(t *testing.T) string {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "repo")
	for _, args := range [][]string{{"init", "-q", "-b", "main", repo}, {"-C", repo, "config", "user.name", "Test"}, {"-C", repo, "config", "user.email", "test@example.com"}} {
		if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, output)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "file.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-C", repo, "add", "file.txt"}, {"-C", repo, "commit", "-qm", "base"}} {
		if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, output)
		}
	}
	return repo
}
