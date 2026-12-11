package board

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// Review defect: GitHub counts an author's own comments as submitted reviews,
// while discarding a distinct review seat's attributed same-login review.
// AMQ exact-head evidence distinguishes those cases without changing forge
// approval or merge readiness.
func TestSharedLoginReviewNeedsAttributionAtExactHead(t *testing.T) {
	head := "4d1bfdf2d59a20fe58c9992fba32930c1d722bc5"
	now := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	ref, ok := ForgeItem("github.com", "demo", "project", 2088)
	if !ok {
		t.Fatal("invalid fixture ref")
	}
	build := func(evidence ...Evidence) Model {
		item := Item{Ref: ref, State: StateActive, Structural: true, Owner: Owner{Kind: OwnerContributor}, Evidence: append([]Evidence{
			{Field: "type", Value: "pull_request", URL: "https://github.com/demo/project/pull/2088"},
			{Field: "isDraft", Value: "false"},
			{Field: "headRefOid", Value: head},
			{Field: "reviewDecision", Value: "REVIEW_REQUIRED"},
			{Field: "checks", Value: "SUCCESS"},
			{Field: "mergeable", Value: "MERGEABLE"},
			{Field: "createdAt", Value: now.Add(-24 * time.Hour).Format(time.RFC3339Nano)},
			{Field: "reviewRequests", Value: "0"},
			{Field: "submittedReviews", Value: "0"},
			{Field: "headReview", Value: "unreviewed"},
			{Field: "previousReviewCommit", Value: "9999999999999999999999999999999999999999"},
		}, evidence...)}
		s := requestSnapshot()
		s.Input.Results[0].Name = "github"
		s.Input.Results[0].Result.Items = []Item{item}
		cfg := DefaultConfig()
		cfg.ReviewRoutes = map[string]string{"demo/project": "codex-lead"}
		return s.Project(cfg, now, "test")
	}

	for _, row := range []struct {
		name     string
		want     bool
		evidence []Evidence
	}{
		{name: "unattributed", want: true},
		{name: "attributed at another head", want: true, evidence: []Evidence{{Field: "sharedLoginReview", Value: "9999999999999999999999999999999999999999", Text: "reviewer"}}},
		{name: "attributed at exact head", evidence: []Evidence{{Field: "sharedLoginReview", Value: head, Text: "reviewer"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			m := build(row.evidence...)
			m.requestedPRs = nil
			got := radarProblems(m, m.Config, now)
			if slices.ContainsFunc(got, func(problem Problem) bool { return problem.Kind == ProblemPRUnreviewed }) != row.want {
				t.Fatalf("pr_unreviewed = %+v, want %t", got, row.want)
			}
		})
	}

	// A builder's own attributed same-login review is self-review: the
	// exact-head/different-seat filter in radar rejects it even though the
	// evidence names the current head.
	pr := radarPR{repo: "demo/project", number: 2088, head: head,
		builder:            Owner{Kind: OwnerAgent, Handle: "builder", Session: "s1"},
		sharedLoginReviews: map[string]string{"builder": head, "reviewer": head, "old-seat": "9999999999999999999999999999999999999999"}}
	accepted := map[string]bool{}
	for seat, commit := range pr.sharedLoginReviews {
		if strings.EqualFold(commit, pr.head) && pr.builder.Handle != seat {
			accepted[seat] = true
		}
	}
	if len(accepted) != 1 || !accepted["reviewer"] {
		t.Fatalf("accepted seats = %v, want only reviewer", accepted)
	}
}
