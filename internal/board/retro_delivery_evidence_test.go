package board

import (
	"encoding/json"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

func TestRetroDeliveryRequiresExactFullSHA(t *testing.T) {
	for _, test := range []struct {
		name, delivered, observed string
	}{
		{name: "shared prefix", delivered: strings.Repeat("a", 39) + "1", observed: strings.Repeat("a", 39) + "2"},
		{name: "replaced head", delivered: strings.Repeat("a", 40), observed: strings.Repeat("b", 40)},
	} {
		t.Run(test.name, func(t *testing.T) {
			state, created := modelHistoryFixture(t)
			modelHistoryEvent(t, &state, created, "d-exact-sha", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-exact-sha", test.delivered, "S"), "task:t-exact-sha")
			retroDeliveryAddGitHub(t, &state, created, []CommitChecks{{Repository: "octo-org/demo", SHA: test.observed, Verdict: "SUCCESS", Runs: []CheckRun{{ID: 1, Name: "test", Conclusion: "SUCCESS"}}}})
			until := created.Add(90 * time.Minute)
			row := retroDeliveryRow(t, state.deliveryHistory(created.Add(10*time.Minute), until, until), "d-exact-sha")
			if row.CI != nil || !slices.Contains(row.Reasons, "sha_not_observed") {
				t.Fatalf("different full SHA inherited CI: %+v", row)
			}
		})
	}
}

func TestRetroDeliveryRetriesAreOrderIndependent(t *testing.T) {
	sha := strings.Repeat("c", 40)
	base := time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)
	runs := []CheckRun{
		{ID: 101, Name: "test", Conclusion: "FAILURE", StartedAt: base, Workflow: "ci.yml", App: "github-actions"},
		{ID: 102, Name: "test", Conclusion: "FAILURE", StartedAt: base.Add(time.Minute), Workflow: "ci.yml", App: "github-actions"},
		{ID: 103, Name: "test", Conclusion: "SUCCESS", StartedAt: base.Add(2 * time.Minute), Workflow: "ci.yml", App: "github-actions"},
		{ID: 201, Name: "lint", Conclusion: "SUCCESS", StartedAt: base, Workflow: "ci.yml", App: "github-actions"},
		{ID: 301, Name: "test", Conclusion: "SUCCESS", StartedAt: base, Workflow: "other.yml", App: "github-actions"},
	}
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 40; i++ {
		first, second := slices.Clone(runs), slices.Clone(runs)
		rng.Shuffle(len(first), func(i, j int) { first[i], first[j] = first[j], first[i] })
		rng.Shuffle(len(second), func(i, j int) { second[i], second[j] = second[j], second[i] })
		index := newRetroDeliveryCIIndex([]NamedResult{{Name: "github", Result: Result{
			RepositoryRoots: map[string]string{"/fixture/repository": "octo-org/demo"},
			CommitChecks: []CommitChecks{
				{Repository: "octo-org/demo", SHA: sha, Verdict: "SUCCESS", Runs: first},
				{Repository: "octo-org/demo", SHA: sha, Verdict: "SUCCESS", Runs: second},
			},
		}}})
		result := index.lookup("octo-org/demo", sha)
		if result.ci == nil || result.ci.Verdict != "SUCCESS" || result.ci.Retries == nil || *result.ci.Retries != 2 {
			t.Fatalf("shuffle %d changed CI or retry identity: %+v", i, result)
		}
	}
}

func TestRetroDeliveryCIConflictsAndCoverage(t *testing.T) {
	sha, started := strings.Repeat("d", 40), time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name        string
		commits     []CommitChecks
		wantVerdict string
		wantRetries int
		wantReason  string
	}{
		{
			name: "expected is pending", wantVerdict: "PENDING", wantRetries: 0,
			commits: []CommitChecks{{Repository: "octo-org/demo", SHA: sha, Verdict: "EXPECTED", Runs: []CheckRun{{ID: 1, Name: "test"}}}},
		},
		{
			name: "same run has conflicting conclusions", wantRetries: -1, wantReason: "ambiguous_checks",
			commits: []CommitChecks{
				{Repository: "octo-org/demo", SHA: sha, Verdict: "SUCCESS", Runs: []CheckRun{{ID: 1, Name: "test", Conclusion: "FAILURE", StartedAt: started}}},
				{Repository: "octo-org/demo", SHA: sha, Verdict: "SUCCESS", Runs: []CheckRun{{ID: 1, Name: "test", Conclusion: "SUCCESS", StartedAt: started}}},
			},
		},
		{
			name: "commit verdicts conflict", wantRetries: -1, wantReason: "ambiguous_checks",
			commits: []CommitChecks{
				{Repository: "octo-org/demo", SHA: sha, Verdict: "SUCCESS"},
				{Repository: "octo-org/demo", SHA: sha, Verdict: "PENDING"},
			},
		},
		{
			name: "truncation makes retries unknown", wantVerdict: "SUCCESS", wantRetries: -1, wantReason: "checks_truncated",
			commits: []CommitChecks{{Repository: "octo-org/demo", SHA: sha, Verdict: "SUCCESS", Truncated: true, Runs: []CheckRun{
				{ID: 1, Name: "test", Conclusion: "FAILURE", StartedAt: started},
				{ID: 2, Name: "test", Conclusion: "SUCCESS", StartedAt: started.Add(time.Minute)},
			}}},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			index := newRetroDeliveryCIIndex([]NamedResult{{Name: "github", Result: Result{
				RepositoryRoots: map[string]string{"/fixture/repository": "octo-org/demo"}, CommitChecks: test.commits,
			}}})
			result := index.lookup("octo-org/demo", sha)
			if test.wantVerdict == "" {
				if result.ci != nil || !slices.Contains(result.reasons, test.wantReason) {
					t.Fatalf("conflicting evidence produced CI: %+v", result)
				}
				return
			}
			if result.ci == nil || result.ci.Verdict != test.wantVerdict {
				t.Fatalf("CI verdict = %+v, want %s", result, test.wantVerdict)
			}
			if test.wantRetries < 0 {
				if result.ci.Retries != nil || !slices.Contains(result.reasons, test.wantReason) {
					t.Fatalf("unknown retries/reasons = %+v/%v", result.ci.Retries, result.reasons)
				}
			} else if result.ci.Retries == nil || *result.ci.Retries != test.wantRetries {
				t.Fatalf("retries = %v, want %d", result.ci.Retries, test.wantRetries)
			}
		})
	}
}

func TestRetroDeliveryFailedCachedCIWithoutRoots(t *testing.T) {
	cachedSHA, newSHA := strings.Repeat("e", 40), strings.Repeat("a", 40)
	index := newRetroDeliveryCIIndex([]NamedResult{{Name: "github", Result: Result{
		ReadFailed:   true,
		CommitChecks: []CommitChecks{{Repository: "octo-org/demo", SHA: cachedSHA, Verdict: "SUCCESS", Runs: []CheckRun{{ID: 1, Name: "test", Conclusion: "SUCCESS"}}}},
	}}})
	cached := index.lookup("octo-org/demo", cachedSHA)
	if cached.ci == nil || !slices.Contains(cached.reasons, "ci_stale") {
		t.Fatalf("cached commit without roots lost its failed-read state: %+v", cached)
	}
	missing := index.lookup("octo-org/demo", newSHA)
	if missing.ci != nil || !slices.Contains(missing.reasons, "ci_unavailable") {
		t.Fatalf("new SHA without roots was not unavailable: %+v", missing)
	}
}

func TestRetroDeliveryDoesNotReadEvidenceAfterCallerClock(t *testing.T) {
	for _, test := range []struct {
		name   string
		minute int
	}{{name: "at caller clock", minute: 90}, {name: "after caller clock", minute: 95}} {
		t.Run(test.name, func(t *testing.T) {
			state, created := modelHistoryFixture(t)
			modelHistoryEvent(t, &state, created, "delivery-future-clock", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("task-future-clock", strings.Repeat("a", 40), "S"), "task:task-future-clock")
			modelHistoryEvent(t, &state, created, "review-future-clock", "alpha", "alpha-lead", "review_response", test.minute, modelHistoryReview("task-future-clock", "pass", 1, false), "task:task-future-clock")
			report := state.deliveryHistory(created.Add(10*time.Minute), created.Add(90*time.Minute), created.Add(90*time.Minute))
			row := retroDeliveryRow(t, report, "delivery-future-clock")
			if row.Review != nil || row.Reasons[0] != "not_reviewed" {
				t.Fatalf("review at or after the caller clock escaped: %+v", row)
			}
		})
	}
}

func TestRetroDeliveryReviewDoesNotCrossSession(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "d-session-a", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-session", strings.Repeat("a", 40), "S"), "task:t-session")
	modelHistoryEvent(t, &state, created, "r-session-b", "beta", "beta-lead", "review_response", 31, modelHistoryReview("t-session", "pass", 1, false), "task:t-session")
	until := created.Add(90 * time.Minute)
	row := retroDeliveryRow(t, state.deliveryHistory(created.Add(10*time.Minute), until, until), "d-session-a")
	if row.Review != nil || !slices.Contains(row.Reasons, "not_reviewed") {
		t.Fatalf("beta review joined alpha delivery: %+v", row)
	}
}

func TestRetroDeliveryLaterSessionDoesNotStealReview(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "d-owner-a", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-owner", strings.Repeat("a", 40), "S"), "task:t-owner")
	modelHistoryEvent(t, &state, created, "d-owner-b", "beta", "beta-1", "handoff", 31, modelHistoryDelivery("t-owner", strings.Repeat("b", 40), "M"), "task:t-owner")
	modelHistoryEvent(t, &state, created, "r-owner-a", "alpha", "alpha-lead", "review_response", 32, modelHistoryReview("t-owner", "fix", 1, false), "task:t-owner")
	until := created.Add(90 * time.Minute)
	report := state.deliveryHistory(created.Add(10*time.Minute), until, until)
	a, b := retroDeliveryRow(t, report, "d-owner-a"), retroDeliveryRow(t, report, "d-owner-b")
	if a.Review == nil || a.Review.Verdict != "fix" {
		t.Fatalf("alpha lost its own review: %+v", a)
	}
	if b.Review != nil {
		t.Fatalf("alpha review moved to beta delivery: %+v", b)
	}
}

func TestRetroDeliveryCopiedReviewSettlesOneDeliveryInStableOrder(t *testing.T) {
	for _, test := range []struct {
		name   string
		copies []string
	}{{name: "alpha first", copies: []string{"gamma", "alpha", "beta"}}, {name: "beta first", copies: []string{"beta", "gamma", "alpha"}}} {
		t.Run(test.name, func(t *testing.T) {
			state, created := modelHistoryFixture(t)
			modelHistoryEvent(t, &state, created, "d-copy-alpha", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-copy", strings.Repeat("a", 40), "S"), "task:t-copy")
			modelHistoryEvent(t, &state, created, "d-copy-beta", "beta", "beta-1", "handoff", 31, modelHistoryDelivery("t-copy", strings.Repeat("b", 40), "M"), "task:t-copy")
			modelHistoryEvent(t, &state, created, "r-copy", "gamma", "alpha-lead", "review_response", 32, modelHistoryReview("t-copy", "pass", 1, false), "task:t-copy")
			review := state.Messages[state.BaseRoot+"#r-copy"]
			for _, session := range test.copies {
				review.Copies = append(review.Copies, MessageCopy{Root: state.BaseRoot, Session: session})
			}
			state.Messages[review.Key] = review
			until := created.Add(90 * time.Minute)
			report := state.deliveryHistory(created.Add(10*time.Minute), until, until)
			joined := 0
			for _, row := range report.Rows {
				if row.Review != nil {
					joined++
				}
			}
			if joined != 1 || retroDeliveryRow(t, report, "d-copy-alpha").Review == nil || retroDeliveryRow(t, report, "d-copy-beta").Review != nil {
				t.Fatalf("copied review join is not stable and singular: %+v", report.Rows)
			}
		})
	}
}

func TestRetroDeliveryIncompleteSHAKeepsSessionScope(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "d-incomplete-a", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-incomplete", "short", "S"), "task:t-incomplete")
	modelHistoryEvent(t, &state, created, "r-incomplete-b", "beta", "beta-lead", "review_response", 31, modelHistoryReview("t-incomplete", "pass", 1, false), "task:t-incomplete")
	until := created.Add(90 * time.Minute)
	row := retroDeliveryRow(t, state.deliveryHistory(created.Add(10*time.Minute), until, until), "d-incomplete-a")
	if row.SHA != nil || row.Review != nil || !slices.Contains(row.Reasons, "sha_unavailable") || !slices.Contains(row.Reasons, "not_reviewed") {
		t.Fatalf("invalid-SHA delivery crossed sessions: %+v", row)
	}
}

func TestRetroDeliveryOutOfCohortScopeOwnsReview(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "d-before-alpha", "alpha", "alpha-1", "handoff", 20, modelHistoryDelivery("t-before", strings.Repeat("a", 40), "S"), "task:t-before")
	modelHistoryEvent(t, &state, created, "d-inside-beta", "beta", "beta-1", "handoff", 40, modelHistoryDelivery("t-before", strings.Repeat("b", 40), "M"), "task:t-before")
	modelHistoryEvent(t, &state, created, "r-before", "gamma", "alpha-lead", "review_response", 50, modelHistoryReview("t-before", "pass", 1, false), "task:t-before")
	review := state.Messages[state.BaseRoot+"#r-before"]
	review.Copies = []MessageCopy{{Root: state.BaseRoot, Session: "beta"}, {Root: state.BaseRoot, Session: "alpha"}}
	state.Messages[review.Key] = review
	until := created.Add(90 * time.Minute)
	report := state.deliveryHistory(created.Add(30*time.Minute), until, until)
	if len(report.Rows) != 1 || retroDeliveryRow(t, report, "d-inside-beta").Review != nil {
		t.Fatalf("out-of-cohort alpha did not retain review ownership: %+v", report.Rows)
	}
}

func TestRetroDeliveryUnjoinableScopeOwnsReview(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "d-unlinked-alpha", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-unlinked", strings.Repeat("a", 40), "S"))
	modelHistoryEvent(t, &state, created, "d-linked-beta", "beta", "beta-1", "handoff", 31, modelHistoryDelivery("t-unlinked", strings.Repeat("b", 40), "M"), "task:t-unlinked")
	modelHistoryEvent(t, &state, created, "r-unlinked", "gamma", "alpha-lead", "review_response", 32, modelHistoryReview("t-unlinked", "pass", 1, false), "task:t-unlinked")
	review := state.Messages[state.BaseRoot+"#r-unlinked"]
	review.Copies = []MessageCopy{{Root: state.BaseRoot, Session: "beta"}, {Root: state.BaseRoot, Session: "alpha"}}
	state.Messages[review.Key] = review
	until := created.Add(90 * time.Minute)
	report := state.deliveryHistory(created.Add(10*time.Minute), until, until)
	alpha, beta := retroDeliveryRow(t, report, "d-unlinked-alpha"), retroDeliveryRow(t, report, "d-linked-beta")
	if alpha.Review != nil || beta.Review != nil || !slices.Contains(alpha.Reasons, "task_link_unavailable") {
		t.Fatalf("unjoinable alpha did not retain review ownership: alpha=%+v beta=%+v", alpha, beta)
	}
}

func TestRetroDeliveryExcludesDeliveryAtUntil(t *testing.T) {
	state, created := modelHistoryFixture(t)
	until := created.Add(90 * time.Minute)
	modelHistoryEvent(t, &state, created, "d-before-until", "alpha", "alpha-1", "handoff", 89, modelHistoryDelivery("t-before-until", strings.Repeat("a", 40), "S"), "task:t-before-until")
	modelHistoryEvent(t, &state, created, "d-at-until", "alpha", "alpha-1", "handoff", 90, modelHistoryDelivery("t-at-until", strings.Repeat("b", 40), "S"), "task:t-at-until")
	report := state.deliveryHistory(created.Add(10*time.Minute), until, until.Add(time.Hour))
	if len(report.Rows) != 1 || report.Rows[0].DeliveryEventID != "d-before-until" {
		t.Fatalf("delivery at until entered the closed cohort: %+v", report.Rows)
	}
}

func TestRetroDeliverySameInstantNewDeliveryBlocksPriorReview(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "d-old", "alpha", "alpha-1", "handoff", 20, modelHistoryDelivery("t-same-instant", strings.Repeat("a", 40), "S"), "task:t-same-instant")
	modelHistoryEvent(t, &state, created, "d-new", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-same-instant", strings.Repeat("b", 40), "M"), "task:t-same-instant")
	modelHistoryEvent(t, &state, created, "r-same-instant", "alpha", "alpha-lead", "review_response", 30, modelHistoryReview("t-same-instant", "pass", 1, false), "task:t-same-instant")
	until := created.Add(90 * time.Minute)
	report := state.deliveryHistory(created.Add(10*time.Minute), until, until)
	for _, row := range report.Rows {
		if row.Review != nil {
			t.Fatalf("same-instant review joined a delivery: %+v", report.Rows)
		}
	}
}

func TestRetroDeliverySameMessageIDAcrossNamespaces(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "shared-delivery", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("task-shared-a", strings.Repeat("a", 40), "S"), "task:task-shared-a")
	modelHistoryEvent(t, &state, created, "shared-review", "alpha", "alpha-lead", "review_response", 31, modelHistoryReview("task-shared-a", "pass", 1, false), "task:task-shared-a")
	rootB := state.BaseRoot + "-other"
	deliveryB := state.Messages[state.BaseRoot+"#shared-delivery"]
	deliveryB.Key, deliveryB.Root, deliveryB.Namespace = rootB+"#shared-delivery", rootB, "other"
	deliveryB.Session, deliveryB.From = "beta", "beta-1"
	deliveryB.Context = modelHistoryDelivery("task-shared-b", strings.Repeat("b", 40), "M")
	deliveryB.Labels = []string{"task:task-shared-b"}
	state.Messages[deliveryB.Key] = deliveryB
	reviewB := state.Messages[state.BaseRoot+"#shared-review"]
	reviewB.Key, reviewB.Root, reviewB.Namespace = rootB+"#shared-review", rootB, "other"
	reviewB.Session, reviewB.From = "beta", "beta-lead"
	reviewB.Context = modelHistoryReview("task-shared-b", "fix", 1, false)
	reviewB.Labels = []string{"task:task-shared-b"}
	state.Messages[reviewB.Key] = reviewB

	until := created.Add(90 * time.Minute)
	report := state.deliveryHistory(created.Add(10*time.Minute), until, until)
	rows := map[string]RetroDeliveryRow{}
	for _, row := range report.Rows {
		rows[row.Task] = row
	}
	if len(rows) != 2 {
		t.Fatalf("same native ID in another namespace lost a delivery: %+v", report.Rows)
	}
	if rows["task-shared-a"].Review == nil || rows["task-shared-a"].Review.Verdict != "pass" {
		t.Fatalf("session A review = %+v, want pass", rows["task-shared-a"].Review)
	}
	if rows["task-shared-b"].Review == nil || rows["task-shared-b"].Review.Verdict != "fix" {
		t.Fatalf("session B review = %+v, want fix", rows["task-shared-b"].Review)
	}
}

func TestRetroDeliveryDeduplicatesIdenticalClaims(t *testing.T) {
	state, created := modelHistoryFixture(t)
	sha := strings.Repeat("a", 40)
	for _, id := range []string{"d-duplicate-a", "d-duplicate-b"} {
		modelHistoryEvent(t, &state, created, id, "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-duplicate", sha, "S"), "task:t-duplicate")
	}
	modelHistoryEvent(t, &state, created, "r-duplicate", "alpha", "alpha-lead", "review_response", 31, modelHistoryReview("t-duplicate", "pass", 1, false), "task:t-duplicate")
	retroDeliveryAddGitHub(t, &state, created, []CommitChecks{{Repository: "octo-org/demo", SHA: sha, Verdict: "SUCCESS", Runs: []CheckRun{{ID: 1, Name: "test", Conclusion: "SUCCESS"}}}})
	until := created.Add(90 * time.Minute)
	report := state.deliveryHistory(created.Add(10*time.Minute), until, until)
	if len(report.Rows) != 1 || report.Rows[0].DeliveryEventID != "d-duplicate-a" || report.Rows[0].Review == nil {
		t.Fatalf("identical claims were not deduplicated: %+v", report.Rows)
	}
	if len(report.Seats) != 1 || report.Seats[0].CI.Total != 1 || report.Seats[0].Reviews.Total != 1 {
		t.Fatalf("duplicate claims inflated coverage: %+v", report.Seats)
	}
}

func TestRetroDeliveryReviewRequiresExactTaskEvidence(t *testing.T) {
	state, created := modelHistoryFixture(t)
	sha := strings.Repeat("a", 40)
	modelHistoryEvent(t, &state, created, "d-linked", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-linked", sha, "S"), "task:t-linked")
	modelHistoryEvent(t, &state, created, "r-unlinked", "alpha", "alpha-lead", "review_response", 31, modelHistoryReview("t-linked", "pass", 1, false))
	until := created.Add(90 * time.Minute)
	row := retroDeliveryRow(t, state.deliveryHistory(created.Add(10*time.Minute), until, until), "d-linked")
	if row.Review != nil || !slices.Contains(row.Reasons, "not_reviewed") {
		t.Fatalf("review without the exact task label joined: %+v", row)
	}
}

func TestRetroDeliveryLaterDeliveryOwnsLaterReview(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "d-in-cohort", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-reset", strings.Repeat("a", 40), "S"), "task:t-reset")
	modelHistoryEvent(t, &state, created, "d-outside-cohort", "alpha", "alpha-1", "handoff", 45, modelHistoryDelivery("t-reset", strings.Repeat("b", 40), "S"), "task:t-reset")
	modelHistoryEvent(t, &state, created, "r-outside-cohort", "alpha", "alpha-lead", "review_response", 50, modelHistoryReview("t-reset", "pass", 1, false), "task:t-reset")
	report := state.deliveryHistory(created.Add(10*time.Minute), created.Add(40*time.Minute), created.Add(90*time.Minute))
	row := retroDeliveryRow(t, report, "d-in-cohort")
	if row.Review != nil {
		t.Fatalf("review of a later delivery joined the cohort delivery: %+v", row.Review)
	}
}

func TestRetroDeliveryRefusesAmbiguousRepository(t *testing.T) {
	state, created := modelHistoryFixture(t)
	sha := strings.Repeat("a", 40)
	modelHistoryEvent(t, &state, created, "d-ambiguous-repo", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-ambiguous-repo", sha, "S"), "task:t-ambiguous-repo")
	alpha := state.ModelAt(usage.RosterKey{Session: "alpha", Handle: "alpha-1"}, created.Add(30*time.Minute))
	for i, repository := range []string{"octo-org/demo", "octo-org/other"} {
		state.Input.Results = append(state.Input.Results, NamedResult{Name: "github-" + repository, Result: Result{
			Status: StatusOK, RepositoryRoots: map[string]string{*alpha.Repo: repository},
			CommitChecks: []CommitChecks{{Repository: repository, SHA: sha, Verdict: "SUCCESS", Runs: []CheckRun{{ID: int64(i + 1), Name: "test", Conclusion: "SUCCESS"}}}},
		}})
	}
	until := created.Add(90 * time.Minute)
	row := retroDeliveryRow(t, state.deliveryHistory(created.Add(10*time.Minute), until, until), "d-ambiguous-repo")
	if row.Repository != nil || row.CI != nil || !slices.Contains(row.Reasons, "repo_ambiguous") {
		t.Fatalf("ambiguous repository declaration joined CI: %+v", row)
	}
}

func TestRetroDeliveryReportsUndeclaredRepository(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "d-undeclared-repo", "alpha", "other-worker", "handoff", 30, modelHistoryDelivery("t-undeclared-repo", strings.Repeat("a", 40), "S"), "task:t-undeclared-repo")
	until := created.Add(90 * time.Minute)
	row := retroDeliveryRow(t, state.deliveryHistory(created.Add(10*time.Minute), until, until), "d-undeclared-repo")
	if row.RepoLabel != nil || row.Repository != nil || row.CI != nil || !slices.Contains(row.Reasons, "repo_unavailable") {
		t.Fatalf("undeclared repository was inferred: %+v", row)
	}
}

func TestRetroDeliveryRejectsCredentialedRepositoryEvidence(t *testing.T) {
	state, created := modelHistoryFixture(t)
	sha := strings.Repeat("a", 40)
	modelHistoryEvent(t, &state, created, "d-private-a", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-private-a", sha, "S"), "task:t-private-a")
	modelHistoryEvent(t, &state, created, "d-private-b", "beta", "beta-1", "handoff", 31, modelHistoryDelivery("t-private-b", sha, "S"), "task:t-private-b")
	alpha := state.ModelAt(usage.RosterKey{Session: "alpha", Handle: "alpha-1"}, created.Add(30*time.Minute))
	remote := "https://usr:fixture-secret-token@github.com/octo-org/demo"
	state.Input.Results = append(state.Input.Results, NamedResult{Name: "github", Result: Result{
		Status: StatusOK, RepositoryRoots: map[string]string{*alpha.Repo: remote, "/fixture/planted-home": "octo-org/demo"},
		CommitChecks: []CommitChecks{{Repository: remote, SHA: sha, Verdict: "SUCCESS"}},
	}})
	until := created.Add(90 * time.Minute)
	data, err := json.Marshal(state.deliveryHistory(created.Add(10*time.Minute), until, until))
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"fixture-secret-token", "user:", "/fixture/planted-home", state.BaseRoot, *alpha.Repo, "native-"} {
		if strings.Contains(string(data), private) {
			t.Errorf("report leaked %q: %s", private, data)
		}
	}
}
