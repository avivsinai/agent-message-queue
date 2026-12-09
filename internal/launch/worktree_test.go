package launch

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

type worktreeTestRepo struct {
	dir string
	env []string
}

func (r worktreeTestRepo) run(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = r.dir
	cmd.Env = r.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newWorktreeTestRepo(t *testing.T, dir string) worktreeTestRepo {
	t.Helper()
	home := t.TempDir()
	env := fsq.StableGitEnvironment(os.Environ(), true)
	env = append(env, "HOME="+home, "GIT_AUTHOR_DATE=2024-01-02T03:04:05Z", "GIT_COMMITTER_DATE=2024-01-02T03:04:05Z")
	cmd := exec.Command("git", "init", "--quiet", "--initial-branch=main", dir)
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	repo := worktreeTestRepo{dir: dir, env: env}
	repo.run(t, "config", "user.name", "Fixture")
	repo.run(t, "config", "user.email", "fixture@example.invalid")
	if err := os.WriteFile(filepath.Join(dir, "task.txt"), []byte("initial\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo.run(t, "add", "task.txt")
	repo.run(t, "commit", "--quiet", "-m", "initial")
	return repo
}

func TestWorktreeDeclarationValidation(t *testing.T) {
	cfg := ProjectConfig{Schema: ProjectConfigSchema, DefaultSession: "collab", Layout: LayoutIntent{Type: LayoutColumns}}
	cfg.Agents = []ProjectAgentConfig{
		{Handle: "lead", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeFresh, Worktree: &WorktreeDeclaration{Path: ".worktrees/shared"}},
		{Handle: "coder", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeFresh, Worktree: &WorktreeDeclaration{Path: ".worktrees/shared"}},
	}
	if code := worktreeCode(cfg.Validate()); code != "worktree_path_duplicate" {
		t.Fatalf("duplicate path code = %q", code)
	}
	cfg.Agents = cfg.Agents[:1]
	cfg.Agents[0].Cwd = "elsewhere"
	if code := worktreeCode(cfg.Validate()); code != "worktree_conflicts_with_cwd" {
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

func TestWorktreeCreateThenReusePreservesSeatWork(t *testing.T) {
	repo := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "repo"))
	repo.run(t, "update-ref", "refs/remotes/origin/main", "HEAD")
	repo.run(t, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	declared := &WorktreeDeclaration{Path: ".worktrees/coder"}
	path := filepath.Join(repo.dir, ".worktrees", "coder")
	ctx := context.Background()

	prepared, err := inspectWorktree(ctx, repo.dir, declared)
	if err != nil {
		t.Fatal(err)
	}
	if prepared.Action != WorktreeCreate || prepared.BaseRef != "refs/remotes/origin/main" || prepared.BaseCommitUTC.IsZero() || prepared.GitIgnored {
		t.Fatalf("create preview = %+v", prepared)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("read-only inspection created %s", path)
	}
	appled, err := applyPreparedWorktree(ctx, repo.dir, declared, prepared)
	if err != nil {
		t.Fatal(err)
	}
	if appled.Facts == nil || appled.Facts.Dirty {
		t.Fatalf("created worktree facts = %+v", appled.Facts)
	}
	if data, err := os.ReadFile(filepath.Join(path, "task.txt")); err != nil || string(data) != "initial\n" {
		t.Fatalf("created worktree checkout = %q, %v", data, err)
	}

	worktree := worktreeTestRepo{dir: path, env: repo.env}
	worktree.run(t, "switch", "--quiet", "-c", "seat/task")
	if err := os.WriteFile(filepath.Join(path, "task.txt"), []byte("committed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	worktree.run(t, "add", "task.txt")
	worktree.run(t, "commit", "--quiet", "-m", "seat progress")
	if err := os.WriteFile(filepath.Join(path, "unfinished.txt"), []byte("keep this\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	reused, err := inspectWorktree(ctx, repo.dir, declared)
	if err != nil {
		t.Fatalf("normal branch and dirty worktree must be reusable: %v", err)
	}
	if reused.Action != WorktreeReuse || reused.Facts == nil || !reused.Facts.Dirty || reused.Facts.Branch != "refs/heads/seat/task" || reused.Facts.Commit == prepared.BaseCommit {
		t.Fatalf("reuse facts = %+v", reused)
	}
	if _, err := applyPreparedWorktree(ctx, repo.dir, declared, reused); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(path, "unfinished.txt")); err != nil || string(data) != "keep this\n" {
		t.Fatalf("seat work changed during reuse: %q, %v", data, err)
	}
	wantDate := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	if !prepared.BaseCommitUTC.Equal(wantDate) {
		t.Fatalf("base date = %s, want %s", prepared.BaseCommitUTC, wantDate)
	}
}

func TestWorktreeFactsDoNotChangePlanDigest(t *testing.T) {
	repo := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "repo"))
	declared := &WorktreeDeclaration{Path: ".worktrees/coder"}
	prepared, err := inspectWorktree(context.Background(), repo.dir, declared)
	if err != nil {
		t.Fatal(err)
	}
	applied, err := applyPreparedWorktree(context.Background(), repo.dir, declared, prepared)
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
	req.ProjectRoot = repo.dir
	req.Config.Agents[0].Worktree = &WorktreeDeclaration{Path: ".worktrees/coder"}
	path := filepath.Join(repo.dir, ".worktrees", "coder")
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

func TestWorktreeRefusesProjectContainedGit(t *testing.T) {
	root := t.TempDir()
	repo := newWorktreeTestRepo(t, filepath.Join(root, "repo"))
	marker := filepath.Join(root, "project-git-ran")
	executable := filepath.Join(repo.dir, "git")
	script := "#!/bin/sh\nprintf ran > " + marker + "\n"
	if err := os.WriteFile(executable, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", repo.dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	_, err := inspectWorktree(context.Background(), repo.dir, &WorktreeDeclaration{Path: ".worktrees/coder"})
	if worktreeCode(err) != "worktree_executable_contained" || !strings.Contains(err.Error(), ProviderProjectContainedCode) {
		t.Fatalf("project-contained git error = %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("project-contained git executable ran")
	}
}

func TestWorktreeRefusesOutsideAndForeignPaths(t *testing.T) {
	projectRoot := t.TempDir()
	repo := newWorktreeTestRepo(t, filepath.Join(projectRoot, "repo"))
	if _, err := inspectWorktree(context.Background(), repo.dir, &WorktreeDeclaration{Path: "../outside"}); worktreeCode(err) != "worktree_outside_project" {
		t.Fatalf("outside path code = %q", worktreeCode(err))
	}
	foreign := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "other"))
	path := filepath.Join(repo.dir, ".worktrees", "foreign")
	foreign.run(t, "worktree", "add", "--detach", path, "HEAD")
	if _, err := inspectWorktree(context.Background(), repo.dir, &WorktreeDeclaration{Path: ".worktrees/foreign"}); worktreeCode(err) != "worktree_foreign_path" {
		t.Fatalf("foreign path code = %q", worktreeCode(err))
	}
}
