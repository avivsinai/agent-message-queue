package board

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/team"
)

func writeRetroDeliveryTeamRecord(t *testing.T, state Snapshot, record team.Record) {
	t.Helper()
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(state.BaseRoot, "extensions", "amq-team", "teams", record.Name+".json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRetroDeliveryRepoRequiresSessionForUndeclaredSeat(t *testing.T) {
	state, created := modelHistoryFixture(t)
	alphaRepo := filepath.Join(filepath.Dir(state.BaseRoot), "repo")
	shaA, shaB := strings.Repeat("a", 40), strings.Repeat("b", 40)
	modelHistoryEvent(t, &state, created, "d-repo-alpha", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-repo-alpha", shaA, "S"), "task:t-repo-alpha")
	modelHistoryEvent(t, &state, created, "d-repo-undeclared", "s2", "alpha-1", "handoff", 31, modelHistoryDelivery("t-repo-undeclared", shaB, "S"), "task:t-repo-undeclared")
	state.Input.Results = append(state.Input.Results, NamedResult{Name: "github", Result: Result{
		Status: StatusOK, RepositoryRoots: map[string]string{alphaRepo: "octo-org/alpha"},
		CommitChecks: []CommitChecks{
			{Repository: "octo-org/alpha", SHA: shaA, Verdict: "SUCCESS", Runs: []CheckRun{{ID: 1, Name: "test", Conclusion: "SUCCESS", StartedAt: created}}},
			{Repository: "octo-org/alpha", SHA: shaB, Verdict: "SUCCESS", Runs: []CheckRun{{ID: 2, Name: "test", Conclusion: "SUCCESS", StartedAt: created}}},
		},
	}})
	until := created.Add(90 * time.Minute)
	view := state.Retro(created.Add(10*time.Minute), until, DefaultConfig())
	alpha := retroDeliveryRow(t, *view.Delivery, "d-repo-alpha")
	if alpha.Repository == nil || *alpha.Repository != "octo-org/alpha" || alpha.CI == nil || alpha.CI.Verdict != "SUCCESS" {
		t.Fatalf("declared seat lost its repo CI: %+v", alpha)
	}
	undeclared := retroDeliveryRow(t, *view.Delivery, "d-repo-undeclared")
	if undeclared.Repository != nil || undeclared.CI != nil || !slices.Contains(undeclared.Reasons, "repo_unavailable") {
		t.Fatalf("undeclared session reused another session's repo CI: %+v", undeclared)
	}
}

func TestRetroDeliveryRepoRequiresActiveTeamAtDeliveryTime(t *testing.T) {
	state, created := modelHistoryFixture(t)
	repo := filepath.Join(filepath.Dir(state.BaseRoot), "repo")
	writeRetroDeliveryTeamRecord(t, state, team.Record{
		Schema: 1, Name: "alpha", Repo: repo, Session: "alpha", State: "closed",
		SubjectDigest: "sha256:" + strings.Repeat("a", 64),
		Lead:          team.Seat{Handle: "alpha-lead", Program: "native-harness", Model: "lead-model", Worktree: repo},
		Coders:        []team.Seat{{Handle: "alpha-1", Program: "native-harness", Model: "model-a", Worktree: repo}},
		CreatedUTC:    created.Format(time.RFC3339), ClosedUTC: created.Add(10 * time.Minute).Format(time.RFC3339),
	})
	sha := strings.Repeat("a", 40)
	modelHistoryEvent(t, &state, created, "d-closed-repo", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-closed-repo", sha, "S"), "task:t-closed-repo")
	state.Input.Results = append(state.Input.Results, NamedResult{Name: "github", Result: Result{
		Status: StatusOK, RepositoryRoots: map[string]string{repo: "octo-org/demo"},
		CommitChecks: []CommitChecks{{Repository: "octo-org/demo", SHA: sha, Verdict: "SUCCESS", Runs: []CheckRun{{ID: 1, Name: "test", Conclusion: "SUCCESS", StartedAt: created}}}},
	}})
	until := created.Add(90 * time.Minute)
	view := state.Retro(created.Add(10*time.Minute), until, DefaultConfig())
	row := retroDeliveryRow(t, *view.Delivery, "d-closed-repo")
	if row.Repository != nil || row.CI != nil || !slices.Contains(row.Reasons, "repo_unavailable") {
		t.Fatalf("closed team supplied repository evidence: %+v", row)
	}
}
