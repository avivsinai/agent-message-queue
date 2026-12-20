package launch

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

func TestPrepareApplyWorktreeCreateAndReuse(t *testing.T) {
	_, provider := testExecutable(t, "claude")
	t.Setenv("PATH", filepath.Dir(provider)+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, test := range []struct {
		name  string
		reuse bool
	}{
		{name: "create"},
		{name: "reuse", reuse: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "repo"))
			declared := &WorktreeDeclaration{Path: ".worktrees/coder"}
			path := filepath.Join(repo.Dir, ".worktrees", "coder")
			if test.reuse {
				prepared, err := workspace.Prepare(context.Background(), repo.Dir, declared)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := workspace.Verify(context.Background(), repo.Dir, declared, prepared); err != nil {
					t.Fatal(err)
				}
			}
			fixture := newInternalPrepareFixture(t)
			fixture.request.Target.ProjectRoot = repo.Dir
			fixture.request.Participants[0].Cwd = ""
			fixture.request.Participants[0].Worktree = declared
			backend := &applyExecReuseBackend{reconcileBackend: reconcileBackend{name: "test", inspect: InspectAbsent}}
			_ = attachApplyChildAcknowledgement(t, &backend.reconcileBackend, true)
			store, err := OpenSessionTrustStore(t.TempDir(), repo.Dir, "", fixture.request.Target.SessionRoot)
			if err != nil {
				t.Fatal(err)
			}
			deps := PrepareDependencies{
				Backends: map[string]Backend{"test": backend}, Preferences: []string{"test"}, TrustStore: store,
				AdapterFor: func(provider, executable string) HarnessAdapter {
					return prepareTestAdapter{provider: provider}
				},
				HostIdentity: "host:test",
			}
			prepared, err := Prepare(context.Background(), fixture.request, deps)
			if err != nil {
				t.Fatal(err)
			}
			command := prepared.Participants[0].Command
			if command == nil || command.Cwd != path || (test.reuse && prepared.Participants[0].CwdIdentity == "") {
				t.Fatalf("prepared worktree command = %+v", command)
			}
			request := ApplyRequest{Prepare: fixture.request, SubjectDigest: prepared.SubjectDigest}
			for _, action := range prepared.RequiredActions {
				if action.Kind != ActionTrustConfirmation {
					t.Fatalf("unexpected required action: %+v", action)
				}
				request.Decisions = append(request.Decisions, ApplyDecision{ActionID: action.ActionID, Choice: "trust_exact_subject"})
			}
			applied, err := Apply(context.Background(), request, ApplyDependencies{PrepareDependencies: deps})
			if err != nil {
				t.Fatal(err)
			}
			if applied.Outcome != ApplyOutcomeApplied || backend.creates != 1 {
				t.Fatalf("Apply outcome = %+v, creates = %d, err = %v", applied, backend.creates, err)
			}
			reprepared, err := Prepare(context.Background(), fixture.request, deps)
			if err != nil {
				t.Fatal(err)
			}
			// The real child acknowledgement changes the mint plan to resume.
			// Authorize that new trust subject through public Apply, then verify
			// the stable worktree plan does not ask for trust again.
			resumeRequest := ApplyRequest{Prepare: fixture.request, SubjectDigest: reprepared.SubjectDigest}
			for _, action := range reprepared.RequiredActions {
				if action.Kind != ActionTrustConfirmation {
					t.Fatalf("unexpected post-acknowledgement action: %+v", action)
				}
				resumeRequest.Decisions = append(resumeRequest.Decisions, ApplyDecision{ActionID: action.ActionID, Choice: "trust_exact_subject"})
			}
			resumed, err := Apply(context.Background(), resumeRequest, ApplyDependencies{PrepareDependencies: deps})
			if err != nil || resumed.Outcome != ApplyOutcomeApplied || backend.creates != 1 {
				t.Fatalf("resume Apply outcome = %+v, creates = %d, err = %v", resumed, backend.creates, err)
			}
			reprepared, err = Prepare(context.Background(), fixture.request, deps)
			if err != nil {
				t.Fatal(err)
			}
			for _, action := range reprepared.RequiredActions {
				if action.Kind == ActionTrustConfirmation {
					t.Fatalf("worktree create/reuse asked for trust again: %+v", reprepared)
				}
			}
		})
	}
}

func TestWorktreeTrustCoversDeclarationNotCreationObservation(t *testing.T) {
	repo := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "repo"))
	declared := &WorktreeDeclaration{Path: ".worktrees/coder"}
	created, err := workspace.Prepare(context.Background(), repo.Dir, declared)
	if err != nil {
		t.Fatal(err)
	}
	createdPlan, err := worktreeTrustPlan(created)
	if err != nil {
		t.Fatal(err)
	}
	_, err = workspace.Verify(context.Background(), repo.Dir, declared, created)
	if err != nil {
		t.Fatal(err)
	}
	reused, err := workspace.Prepare(context.Background(), repo.Dir, declared)
	if err != nil {
		t.Fatal(err)
	}
	reusedPlan, err := worktreeTrustPlan(reused)
	if err != nil {
		t.Fatal(err)
	}
	if reusedPlan != createdPlan {
		t.Fatalf("creation then reuse changed declaration trust: %s -> %s", createdPlan, reusedPlan)
	}

	if err := os.WriteFile(filepath.Join(repo.Dir, "next.txt"), []byte("next\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo.Run(t, "add", "next.txt")
	repo.Run(t, "commit", "--quiet", "-m", "advance default base")
	moved, err := workspace.Prepare(context.Background(), repo.Dir, declared)
	if err != nil {
		t.Fatal(err)
	}
	movedPlan, err := worktreeTrustPlan(moved)
	if err != nil {
		t.Fatal(err)
	}
	if movedPlan != createdPlan {
		t.Fatalf("default base movement changed declaration trust: %s -> %s", createdPlan, movedPlan)
	}

	plan := Plan{Version: PlanVersion, Agents: []AgentPlan{{
		Handle: "coder", Argv: []string{"claude"}, Cwd: created.Path, AdapterMode: AdapterModeMint,
		ResumePolicy: ResumeFresh, Worktree: &created,
	}}}
	withWorktree, err := plan.SemanticDigest()
	if err != nil {
		t.Fatal(err)
	}
	plan.Agents[0].Worktree = nil
	withoutWorktree, err := plan.SemanticDigest()
	if err != nil {
		t.Fatal(err)
	}
	if withWorktree == withoutWorktree {
		t.Fatal("the worktree declaration is absent from the semantic plan digest")
	}
}

func worktreeTrustPlan(plan WorktreePlan) (string, error) {
	launchPlan := Plan{Version: PlanVersion, Agents: []AgentPlan{{
		Handle: "coder", Argv: []string{"claude"}, Cwd: plan.Path, AdapterMode: AdapterModeMint,
		ResumePolicy: ResumeFresh, Worktree: &plan,
	}}}
	return launchPlan.SemanticDigest()
}

func TestWorktreeApplyRefusesBaseMovedBetweenAuthorizationAndCreation(t *testing.T) {
	repo := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "repo"))
	declaration := &WorktreeDeclaration{Path: ".worktrees/coder", Base: "HEAD"}
	fixture := newInternalPrepareFixture(t)
	fixture.request.Target.ProjectRoot = repo.Dir
	fixture.request.Participants[0].Cwd = ""
	fixture.request.Participants[0].Worktree = declaration
	backend := &reconcileBackend{name: "test", inspect: InspectAbsent}
	store, err := OpenSessionTrustStore(t.TempDir(), repo.Dir, "", fixture.request.Target.SessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	deps := PrepareDependencies{
		Backends: map[string]Backend{"test": backend}, Preferences: []string{"test"}, TrustStore: store,
		AdapterFor:   func(provider, executable string) HarnessAdapter { return prepareTestAdapter{provider: provider} },
		HostIdentity: "host:test",
	}
	prepared, err := Prepare(context.Background(), fixture.request, deps)
	if err != nil {
		t.Fatal(err)
	}
	request := ApplyRequest{Prepare: fixture.request, SubjectDigest: prepared.SubjectDigest}
	for _, action := range prepared.RequiredActions {
		request.Decisions = append(request.Decisions, ApplyDecision{ActionID: action.ActionID, Choice: "trust_exact_subject"})
	}
	beforeApplyReconcileForTest = func() {
		if err := os.WriteFile(filepath.Join(repo.Dir, "unseen.txt"), []byte("not approved\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		repo.Run(t, "add", "unseen.txt")
		repo.Run(t, "commit", "--quiet", "-m", "advance after authorization")
	}
	t.Cleanup(func() { beforeApplyReconcileForTest = nil })
	result, err := Apply(context.Background(), request, ApplyDependencies{PrepareDependencies: deps})
	if err != nil || result.Outcome == ApplyOutcomeApplied || backend.creates != 0 {
		t.Fatalf("Apply accepted an unreviewed creation commit: result = %+v, creates = %d, err = %v", result, backend.creates, err)
	}
	if _, err := os.Stat(filepath.Join(repo.Dir, ".worktrees", "coder")); !os.IsNotExist(err) {
		t.Fatalf("refusal created a worktree: %v", err)
	}
}

// A refused worktree used to leave the overall Prepare ready and let Apply provision the session.
func TestPrepareAndApplyRefuseUnregisteredWorktree(t *testing.T) {
	f := newInternalPrepareFixture(t)
	repo := newWorktreeTestRepo(t, f.projectRoot)
	bin := t.TempDir()
	provider := filepath.Join(bin, "claude")
	if err := os.WriteFile(provider, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	p := &f.request.Participants[0]
	p.Executable, p.Cwd, p.Worktree = provider, "", &WorktreeDeclaration{Path: "existing"}
	if err := os.Mkdir(filepath.Join(repo.Dir, "existing"), 0700); err != nil {
		t.Fatal(err)
	}
	deps := f.dependencies(&prepareTestBackend{})
	got, err := Prepare(context.Background(), f.request, deps)
	if err != nil {
		t.Fatal(err)
	}
	if got.Outcome != PrepareOutcomeUnsupported || got.Reason != "worktree_foreign_path" {
		t.Errorf("Prepare outcome = %s (%s)", got.Outcome, got.Reason)
	}
	applied, err := Apply(context.Background(), ApplyRequest{Prepare: f.request, SubjectDigest: got.SubjectDigest}, ApplyDependencies{PrepareDependencies: deps})
	if err != nil || applied.ReasonCode != "worktree_foreign_path" || applied.Outcome == ApplyOutcomeApplied {
		t.Errorf("Apply outcome = %s (%s), err = %v", applied.Outcome, applied.ReasonCode, err)
	}
}
