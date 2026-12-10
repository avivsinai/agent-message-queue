package launch

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/testenv"
	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

func TestWorktreeDeclarationValidation(t *testing.T) {
	cfg := ProjectConfig{Schema: ProjectConfigSchema, DefaultSession: "collab", Layout: LayoutIntent{Type: LayoutColumns}}
	cfg.Agents = []ProjectAgentConfig{
		{Handle: "lead", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeFresh, Worktree: &WorktreeDeclaration{Path: ".worktrees/shared"}},
		{Handle: "coder", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeFresh, Worktree: &WorktreeDeclaration{Path: ".worktrees/shared"}},
	}
	if code := workspace.ErrorCode(cfg.Validate()); code != "worktree_path_duplicate" {
		t.Fatalf("duplicate path code = %q", code)
	}
	cfg.Agents = cfg.Agents[:1]
	cfg.Agents[0].Cwd = "elsewhere"
	if code := workspace.ErrorCode(cfg.Validate()); code != "worktree_conflicts_with_cwd" {
		t.Fatalf("cwd conflict code = %q", code)
	}
	cfg.Agents[0].Cwd = ""
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	encoded, err := MarshalProjectConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := ParseProjectConfig("launch.json", encoded)
	if err != nil || decoded.Agents[0].Worktree == nil || decoded.Agents[0].Worktree.Path != ".worktrees/shared" {
		t.Fatalf("worktree declaration did not round-trip: %+v, %v", decoded.Agents, err)
	}
}

func TestWorktreeBesideNamedRole(t *testing.T) {
	root := t.TempDir()
	declareDir := filepath.Join(root, ".amq")
	if err := os.MkdirAll(filepath.Join(declareDir, "roles"), 0o700); err != nil {
		t.Fatal(err)
	}
	role := []byte(`{"schema":1,"adapter":"claude","command":["claude"],"resume_policy":"fresh"}`)
	if err := os.WriteFile(filepath.Join(declareDir, "roles", "lead.json"), role, 0o600); err != nil {
		t.Fatal(err)
	}
	data := []byte(`{"schema":1,"agents":[{"handle":"lead","role":"lead","worktree":{"path":".worktrees/lead","base":"HEAD"}}]}`)
	cfg, err := ParseProjectConfig(filepath.Join(declareDir, "launch.json"), data)
	if err != nil || cfg.Agents[0].Worktree == nil || cfg.Agents[0].Worktree.Path != ".worktrees/lead" {
		t.Fatalf("named-role worktree = %+v, %v", cfg.Agents, err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestWorktreeFactsDoNotChangePlanDigest(t *testing.T) {
	repo := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "repo"))
	declared := &WorktreeDeclaration{Path: ".worktrees/coder"}
	prepared, err := workspace.Prepare(context.Background(), repo.Dir, declared)
	if err != nil {
		t.Fatal(err)
	}
	applied, err := workspace.Verify(context.Background(), repo.Dir, declared, prepared)
	if err != nil {
		t.Fatal(err)
	}
	plan := Plan{Version: PlanVersion, Agents: []AgentPlan{{
		Handle: "coder", Argv: []string{"claude"}, Cwd: applied.Path, AdapterMode: AdapterModeMint,
		ResumePolicy: ResumeFresh, Worktree: &applied,
	}}}
	before, err := plan.SemanticDigest()
	if err != nil {
		t.Fatal(err)
	}
	plan.Agents[0].Worktree.GitIgnored = true
	plan.Agents[0].Worktree.Facts.Branch = "refs/heads/seat/task"
	plan.Agents[0].Worktree.Facts.Dirty = true
	after, err := plan.SemanticDigest()
	if err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("mutable worktree facts changed plan digest: %s -> %s", before, after)
	}
}

func TestReconcileCreatesWorktreeBeforeBackendCreate(t *testing.T) {
	repo := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "repo"))
	backend := &reconcileBackend{name: "worktree-test"}
	req := reconcileFixture(t, backend)
	projectRoot, err := filepath.EvalSymlinks(repo.Dir)
	if err != nil {
		t.Fatal(err)
	}
	req.ProjectRoot = projectRoot
	req.Config.Agents[0].Worktree = &WorktreeDeclaration{Path: ".worktrees/coder"}
	path := filepath.Join(projectRoot, ".worktrees", "coder")
	backend.createCheck = func(create CreateRequest) error {
		if len(create.Plan.Agents) != 1 || create.Plan.Agents[0].Cwd != path || create.Plan.Agents[0].Worktree == nil {
			return fmt.Errorf("backend plan has the wrong worktree: %+v", create.Plan.Agents)
		}
		if _, err := os.Stat(filepath.Join(path, "task.txt")); err != nil {
			return fmt.Errorf("worktree was not present at backend create: %w", err)
		}
		return nil
	}
	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != OutcomeCreated || backend.creates != 1 || len(result.Agents) != 1 || result.Plan == nil || len(result.Plan.Agents) != 1 || result.Plan.Agents[0].Cwd != path {
		t.Fatalf("worktree reconcile = %+v, creates = %d", result, backend.creates)
	}
	if result.Plan == nil || len(result.Plan.Agents) != 1 || result.Plan.Agents[0].Worktree == nil || result.Plan.Agents[0].Worktree.Facts == nil {
		t.Fatalf("worktree result lost its observed facts: %+v", result.Plan)
	}
}

func newWorktreeTestRepo(t *testing.T, dir string) testenv.GitRepo {
	t.Helper()
	return testenv.NewGitRepo(t, dir, workspace.StableGitEnvironment(os.Environ()), func(args ...string) *exec.Cmd {
		return exec.Command("git", args...)
	})
}

// Review found that a worktree refusal for a later seat still started the first seat.
func TestReconcileRefusesWholeLaunchWhenSeatWorktreeIsUnavailable(t *testing.T) {
	repo := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "repo"))
	backend := &reconcileBackend{name: "worktree-test"}
	req := reconcileFixture(t, backend)
	req.ProjectRoot = repo.Dir
	req.Config.Agents[0].Worktree = &WorktreeDeclaration{Path: "first"}
	second := req.Config.Agents[0]
	second.Handle, second.Worktree = "second", &WorktreeDeclaration{Path: "existing"}
	req.Config.Agents = append(req.Config.Agents, second)
	if err := os.Mkdir(filepath.Join(repo.Dir, "existing"), 0700); err != nil {
		t.Fatal(err)
	}
	_, err := Reconcile(req)
	if workspace.ErrorCode(err) != "worktree_foreign_path" || backend.creates != 0 {
		t.Errorf("Reconcile err = %v, backend creates = %d", err, backend.creates)
	}
	if _, err := os.Stat(filepath.Join(repo.Dir, "first")); !os.IsNotExist(err) {
		t.Errorf("first worktree was touched: %v", err)
	}
}
