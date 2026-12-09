package launch

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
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
			path := filepath.Join(repo.dir, ".worktrees", "coder")
			if test.reuse {
				prepared, err := inspectWorktree(context.Background(), repo.dir, declared)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := applyPreparedWorktree(context.Background(), repo.dir, declared, prepared); err != nil {
					t.Fatal(err)
				}
			}
			fixture := newInternalPrepareFixture(t)
			fixture.request.Target.ProjectRoot = repo.dir
			fixture.request.Participants[0].Cwd = ""
			fixture.request.Participants[0].Worktree = declared
			backend := &reconcileBackend{name: "test", inspect: InspectAbsent}
			store, err := OpenSessionTrustStore(t.TempDir(), repo.dir, "", fixture.request.Target.SessionRoot)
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
	created, err := inspectWorktree(context.Background(), repo.dir, declared)
	if err != nil {
		t.Fatal(err)
	}
	createdPlan, err := worktreeTrustPlan(created)
	if err != nil {
		t.Fatal(err)
	}
	_, err = applyPreparedWorktree(context.Background(), repo.dir, declared, created)
	if err != nil {
		t.Fatal(err)
	}
	reused, err := inspectWorktree(context.Background(), repo.dir, declared)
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

	if err := os.WriteFile(filepath.Join(repo.dir, "next.txt"), []byte("next\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo.run(t, "add", "next.txt")
	repo.run(t, "commit", "--quiet", "-m", "advance default base")
	moved, err := inspectWorktree(context.Background(), repo.dir, declared)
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
	fixture.request.Target.ProjectRoot = repo.dir
	fixture.request.Participants[0].Cwd = ""
	fixture.request.Participants[0].Worktree = declaration
	backend := &reconcileBackend{name: "test", inspect: InspectAbsent}
	store, err := OpenSessionTrustStore(t.TempDir(), repo.dir, "", fixture.request.Target.SessionRoot)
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
		if err := os.WriteFile(filepath.Join(repo.dir, "unseen.txt"), []byte("not approved\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		repo.run(t, "add", "unseen.txt")
		repo.run(t, "commit", "--quiet", "-m", "advance after authorization")
	}
	t.Cleanup(func() { beforeApplyReconcileForTest = nil })
	result, err := Apply(context.Background(), request, ApplyDependencies{PrepareDependencies: deps})
	if err != nil || result.Outcome == ApplyOutcomeApplied || backend.creates != 0 {
		t.Fatalf("Apply accepted an unreviewed creation commit: result = %+v, creates = %d, err = %v", result, backend.creates, err)
	}
	if _, err := os.Stat(filepath.Join(repo.dir, ".worktrees", "coder")); !os.IsNotExist(err) {
		t.Fatalf("refusal created a worktree: %v", err)
	}
}

func TestWorktreeCreationRechecksMovedBase(t *testing.T) {
	repo := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "repo"))
	declared := &WorktreeDeclaration{Path: ".worktrees/coder", Base: "HEAD"}
	prepared, err := inspectWorktree(context.Background(), repo.dir, declared)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo.dir, "next.txt"), []byte("next\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo.run(t, "add", "next.txt")
	repo.run(t, "commit", "--quiet", "-m", "advance base")
	path := filepath.Join(repo.dir, ".worktrees", "coder")
	_, err = applyPreparedWorktree(context.Background(), repo.dir, declared, prepared)
	if worktreeCode(err) != "worktree_base_changed" {
		t.Fatalf("moved base was accepted: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("refusal created a worktree: %v", err)
	}
}

func TestWorktreeCreatedTreeMatchesPreparedCommit(t *testing.T) {
	repo := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "repo"))
	declared := &WorktreeDeclaration{Path: ".worktrees/coder"}
	prepared, err := inspectWorktree(context.Background(), repo.dir, declared)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(repo.dir, ".worktrees", "coder")
	repo.run(t, "switch", "--quiet", "-c", "other-progress")
	if err := os.WriteFile(filepath.Join(repo.dir, "progress.txt"), []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo.run(t, "add", "progress.txt")
	repo.run(t, "commit", "--quiet", "-m", "owner progress")
	repo.run(t, "worktree", "add", path, "HEAD")
	_, err = applyPreparedWorktree(context.Background(), repo.dir, declared, prepared)
	if err == nil || worktreeCode(err) != "worktree_base_changed" {
		t.Fatalf("created tree at another commit was accepted: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(path, "progress.txt")); err != nil || !bytes.Equal(data, []byte("keep\n")) {
		t.Fatalf("refusal changed owner work: %q, %v", data, err)
	}
}
