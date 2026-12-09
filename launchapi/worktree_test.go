package launchapi

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/testenv"
	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

func TestPublicPrepareApplyWorktreeCreateAndReuse(t *testing.T) {
	for _, test := range []struct {
		name  string
		reuse bool
	}{
		{name: "create"},
		{name: "reuse", reuse: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newPublicPrepareFixture(t, false)
			project := fixture.request.Target.ProjectRoot
			repo := newWorktreeTestRepo(t, project)
			canonicalProject, err := filepath.EvalSymlinks(project)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(canonicalProject, ".worktrees", "coder")
			if test.reuse {
				repo.Run(t, "worktree", "add", "--detach", path, "HEAD")
				repo.At(path).Run(t, "switch", "--quiet", "-c", "seat/progress")
				if err := os.WriteFile(filepath.Join(path, "unfinished.txt"), []byte("preserve\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			participant := &fixture.request.Intent.Participants[0]
			participant.Cwd = nil
			participant.Worktree = &WorktreeV1{Path: ".worktrees/coder", Base: "HEAD"}
			prepared, err := Prepare(context.Background(), fixture.request)
			if err != nil {
				t.Fatal(err)
			}
			if prepared.Preview.Participants[0].Command.Cwd != path {
				t.Fatalf("prepared working directory = %+v", prepared.Preview.Participants[0])
			}
			applied, err := Apply(context.Background(), ApplyRequestV1{
				RequestVersion: RequestVersionV1, Prepare: fixture.request,
				SubjectSchema: prepared.SubjectSchema, SubjectDigest: prepared.SubjectDigest,
				Decisions: decisionsForPreparedActions(prepared),
			})
			if err != nil {
				t.Fatal(err)
			}
			if applied.ReasonCode == "subject_changed" || applied.ReasonCode == "authorized_identity_changed" || len(applied.Commands) != 1 || applied.Commands[0].Cwd != path {
				t.Fatalf("public Apply rejected the prepared worktree identity: %+v", applied)
			}
			if data, err := os.ReadFile(filepath.Join(path, "task.txt")); err != nil || string(data) != "initial\n" {
				t.Fatalf("worktree checkout = %q, %v", data, err)
			}
			reprepared, err := Prepare(context.Background(), fixture.request)
			if err != nil {
				t.Fatal(err)
			}
			for _, action := range reprepared.RequiredActions {
				if action.Kind == RequiredActionTrustConfirmation {
					t.Fatalf("create/reuse changed session trust: %+v", reprepared)
				}
			}
			if test.reuse {
				data, err := os.ReadFile(filepath.Join(path, "unfinished.txt"))
				if err != nil || string(data) != "preserve\n" {
					t.Fatalf("reuse did not preserve seat work: %q, %v", data, err)
				}
			}
		})
	}
}

func TestLaunchIntentWorktreeSelectsTheWorkingDirectory(t *testing.T) {
	intent := LaunchIntentV1{IntentVersion: IntentVersionV1, Participants: []ParticipantV1{{
		Handle: "coder", Runnable: true, Executable: "claude", ResumePolicy: ResumePolicyFresh,
		Execution: &ExecutionOptionsV1{Wake: WakeOptionsV1{Mode: WakeEnabled}},
		Worktree:  &WorktreeV1{Path: ".worktrees/coder", Base: "HEAD"},
	}}}
	raw, err := MarshalLaunchIntentV1(intent)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(`"cwd"`)) {
		t.Fatalf("worktree also emitted cwd: %s", raw)
	}
	decoded, err := DecodeLaunchIntentV1(raw)
	if err != nil {
		t.Fatal(err)
	}
	participant := decoded.Participants[0]
	if participant.Worktree == nil || participant.Worktree.Path != ".worktrees/coder" {
		t.Fatalf("decoded worktree = %+v", participant.Worktree)
	}
	internal := toInternalWorktree(participant.Worktree)
	if internal == nil || internal.Path != participant.Worktree.Path || internal.Base != "HEAD" {
		t.Fatalf("internal worktree declaration = %+v", internal)
	}
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(fields["participants"]), `"cwd"`) {
		t.Fatalf("serialized participant contains a second working directory: %s", fields["participants"])
	}
}

func newWorktreeTestRepo(t *testing.T, dir string) testenv.GitRepo {
	t.Helper()
	return testenv.NewGitRepo(t, dir, workspace.StableGitEnvironment(os.Environ()), func(args ...string) *exec.Cmd {
		return exec.Command("git", args...)
	})
}
