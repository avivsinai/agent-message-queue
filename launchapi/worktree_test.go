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

	"github.com/avivsinai/agent-message-queue/internal/fsq"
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
			runGit := func(dir string, args ...string) {
				t.Helper()
				cmd := exec.Command("git", args...)
				cmd.Dir = dir
				cmd.Env = fsq.StableGitEnvironment(os.Environ(), true)
				cmd.Env = append(cmd.Env, "GIT_AUTHOR_DATE=2024-01-02T03:04:05Z", "GIT_COMMITTER_DATE=2024-01-02T03:04:05Z")
				if output, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, output)
				}
			}
			runGit(project, "init", "--quiet", "--initial-branch=main")
			runGit(project, "config", "user.name", "Fixture")
			runGit(project, "config", "user.email", "fixture@example.invalid")
			if err := os.WriteFile(filepath.Join(project, "task.txt"), []byte("initial\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			runGit(project, "add", "task.txt")
			runGit(project, "commit", "--quiet", "-m", "initial")
			canonicalProject, err := filepath.EvalSymlinks(project)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(canonicalProject, ".worktrees", "coder")
			if test.reuse {
				runGit(project, "worktree", "add", "--detach", path, "HEAD")
				runGit(path, "switch", "--quiet", "-c", "seat/progress")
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
