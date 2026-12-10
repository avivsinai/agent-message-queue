package source

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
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

type declaredRepoRunner struct {
	t        *testing.T
	worktree string
}

func (r declaredRepoRunner) Run(ctx context.Context, dir string, argv []string) ([]byte, error) {
	r.t.Helper()
	switch argv[1] {
	case "remote":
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
	repos, roots := (GitHub{Repos: []string{"octo-org/another"}}).repositorySet(t.Context(), env)
	if want := []string{"octo-org/another", "octo-org/demo"}; !reflect.DeepEqual(repos, want) {
		t.Fatalf("repos = %v, want %v", repos, want)
	}
	wantRoots := map[string]string{alias: "octo-org/demo", realRoot: "octo-org/demo", realOther: "octo-org/demo"}
	if !reflect.DeepEqual(roots, wantRoots) {
		t.Fatalf("repository roots = %#v, want %#v", roots, wantRoots)
	}
}
