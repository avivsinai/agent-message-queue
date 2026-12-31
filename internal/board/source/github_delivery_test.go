package source

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

func TestGitHubBuildRetainsCommitCheckRuns(t *testing.T) {
	sha := strings.Repeat("a", 40)
	response := `{"data":{"r0":{"pullRequests":{"nodes":[{"number":1,"commits":{"nodes":[{"commit":{"oid":"` + sha + `","statusCheckRollup":{"state":"PENDING","contexts":{"pageInfo":{"hasNextPage":false},"nodes":[` +
		`{"name":"test","conclusion":"FAILURE","startedAt":"2026-12-10T01:00:00Z","databaseId":101,"checkSuite":{"app":{"slug":"github-actions"},"workflowRun":{"workflow":{"id":"ci.yml"}}}},` +
		`{"name":"test","startedAt":"2026-12-10T01:05:00Z","databaseId":102,"checkSuite":{"app":{"slug":"github-actions"},"workflowRun":{"workflow":{"id":"ci.yml"}}}}` +
		`]}}}}]}}]}}}}`
	got := (GitHub{}).Build([]byte(response), []string{"octo-org/demo"}, time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC), nil)
	if got.Status != board.StatusOK || len(got.CommitChecks) != 1 {
		t.Fatalf("result status = %s, commit checks = %+v", got.Status, got.CommitChecks)
	}
	want := []board.CommitChecks{{
		Repository: "octo-org/demo", SHA: sha, Verdict: "PENDING",
		Runs: []board.CheckRun{
			{ID: 101, Name: "test", Conclusion: "FAILURE", StartedAt: time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC), Workflow: "ci.yml", App: "github-actions"},
			{ID: 102, Name: "test", StartedAt: time.Date(2026, 12, 10, 1, 5, 0, 0, time.UTC), Workflow: "ci.yml", App: "github-actions"},
		},
	}}
	if !reflect.DeepEqual(got.CommitChecks, want) {
		t.Fatalf("commit checks = %#v, want %#v", got.CommitChecks, want)
	}
	// Source results cross the published-snapshot JSON boundary.
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var restored board.Result
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(restored.CommitChecks, want) {
		t.Fatalf("restored commit checks = %#v, want %#v", restored.CommitChecks, want)
	}
}

func TestGitHubBuildRetainsMergedPRCommitChecks(t *testing.T) {
	sha := strings.Repeat("b", 40)
	response := `{"data":{"r0":{"merged":{"nodes":[{"number":2,"commits":{"nodes":[{"commit":{"oid":"` + sha + `","statusCheckRollup":{"state":"SUCCESS","contexts":{"pageInfo":{"hasNextPage":false},"nodes":[{"name":"test","conclusion":"SUCCESS","databaseId":201}]}}}}]}}]}}}}`
	got := (GitHub{}).Build([]byte(response), []string{"octo-org/demo"}, time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC), nil)
	if got.Status != board.StatusOK || len(got.CommitChecks) != 1 {
		t.Fatalf("merged PR commit checks = %+v, status %s", got.CommitChecks, got.Status)
	}
	checks := got.CommitChecks[0]
	if checks.Repository != "octo-org/demo" || checks.SHA != sha || checks.Verdict != "SUCCESS" || len(checks.Runs) != 1 || checks.Runs[0].ID != 201 {
		t.Fatalf("merged PR checks = %#v", checks)
	}
}

func TestGitHubCommitChecksUseStatusContextState(t *testing.T) {
	sha := strings.Repeat("c", 40)
	response := `{"data":{"r0":{"pullRequests":{"nodes":[{"number":3,"commits":{"nodes":[{"commit":{"oid":"` + sha + `","statusCheckRollup":{"state":"SUCCESS","contexts":{"pageInfo":{"hasNextPage":false},"nodes":[{"context":"build","state":"SUCCESS","conclusion":"FAILURE","createdAt":"2026-12-10T01:00:00Z"}]}}}}]}}]}}}}`
	got := (GitHub{}).Build([]byte(response), []string{"octo-org/demo"}, time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC), nil)
	if len(got.CommitChecks) != 1 || len(got.CommitChecks[0].Runs) != 1 {
		t.Fatalf("status context checks = %+v", got.CommitChecks)
	}
	run := got.CommitChecks[0].Runs[0]
	if run.Context != "build" || run.Conclusion != "SUCCESS" || got.CommitChecks[0].Verdict != "SUCCESS" {
		t.Fatalf("status context used the check-run conclusion: checks=%+v run=%+v", got.CommitChecks[0], run)
	}
}

type declaredRepoRunner struct {
	t        *testing.T
	worktree string
	remote   string
	err      error
}

func (r declaredRepoRunner) Run(ctx context.Context, dir string, argv []string) ([]byte, error) {
	r.t.Helper()
	switch argv[1] {
	case "remote":
		if r.err != nil {
			return nil, r.err
		}
		if r.remote != "" {
			return []byte(r.remote + "\n"), nil
		}
		return []byte("https://github.com/Octo-Org/Demo.git\n"), nil
	case "worktree":
		return []byte(r.worktree), nil
	default:
		r.t.Fatalf("unexpected local git command: %v", argv)
		return nil, nil
	}
}

func (r declaredRepoRunner) RunLimited(ctx context.Context, dir string, argv []string, _ int) ([]byte, error) {
	return r.Run(ctx, dir, argv)
}

func TestGitHubRepositorySetRetainsDeclaredRoots(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	realOther, err := filepath.EvalSymlinks(other)
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	runner := declaredRepoRunner{t: t, worktree: "worktree " + root + "\x00worktree " + other + "\x00"}
	env := board.Env{Dir: alias, Run: runner}
	repos, roots, _, _ := (GitHub{Repos: []string{"octo-org/another"}}).repositorySet(t.Context(), env)
	if want := []string{"octo-org/another", "octo-org/demo"}; !reflect.DeepEqual(repos, want) {
		t.Fatalf("repos = %v, want %v", repos, want)
	}
	wantRoots := map[string]string{alias: "octo-org/demo", realRoot: "octo-org/demo", realOther: "octo-org/demo"}
	if !reflect.DeepEqual(roots, wantRoots) {
		t.Fatalf("repository roots = %#v, want %#v", roots, wantRoots)
	}
}

func TestGitHubRepositorySetCanonicalizesAndValidatesRemotes(t *testing.T) {
	dir := t.TempDir()
	for _, test := range []struct {
		name, remote, want string
		err                error
		absent             bool // the project names no GitHub repository
	}{
		{name: "HTTPS mixed case", remote: "https://github.com/Octo-Org/Demo.git", want: "octo-org/demo"},
		{name: "SSH mixed case", remote: "git@github.com:Octo-Org/Demo.git", want: "octo-org/demo"},
		{name: "credentials refused", remote: "https://usr:fixture-secret-token@github.com/octo-org/demo.git"},
		{name: "other forge refused", remote: "https://gitlab.com/octo-org/demo.git", absent: true},
		{name: "no origin", err: exitcode.WithExitCode(2, errors.New("git: error: No such remote 'origin'")), absent: true},
		{name: "git failed", err: exitcode.WithExitCode(128, errors.New("git: fatal: detected dubious ownership in repository"))},
	} {
		t.Run(test.name, func(t *testing.T) {
			runner := declaredRepoRunner{t: t, remote: test.remote, err: test.err, worktree: "worktree " + dir + "\x00"}
			env := board.Env{Dir: dir, Run: runner}
			repos, roots, _, _ := (GitHub{}).repositorySet(t.Context(), env)
			if test.want == "" {
				if len(repos) != 0 || len(roots) != 0 {
					t.Fatalf("unsafe remote produced repos %v and roots %v", repos, roots)
				}
				if got := (GitHub{}).Read(t.Context(), env); got.Status != board.StatusUnavailable || got.HomeAbsent != test.absent {
					t.Fatalf("GitHub source = %+v, want unavailable with absent %v", got, test.absent)
				}
				// The same project on a computer without gh.
				env.LookPath = func(string) (string, error) { return "", os.ErrNotExist }
				if ok, got := (GitHub{}).Discover(env); ok || got.HomeAbsent != test.absent {
					t.Fatalf("GitHub source without gh = %+v, want unavailable with absent %v", got, test.absent)
				}
				return
			}
			if len(repos) != 1 || repos[0] != test.want {
				t.Fatalf("repos = %v, want %q", repos, test.want)
			}
			for _, repository := range roots {
				if repository != test.want {
					t.Fatalf("root repository = %q, want %q", repository, test.want)
				}
			}
		})
	}
}
