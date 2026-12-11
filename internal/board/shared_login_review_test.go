package board

import (
	"slices"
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
	// build projects a forge card whose PR carries the given attribution
	// evidence. owners sets the joined card's agent owners; an empty owner
	// list leaves the builder unresolved, as on an unjoined card.
	build := func(owners []Owner, evidence ...Evidence) Model {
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
			{Field: "reviewsComplete", Value: "true"},
			{Field: "headReview", Value: "unreviewed"},
			{Field: "previousReviewCommit", Value: "9999999999999999999999999999999999999999"},
		}, evidence...)}
		s := requestSnapshot()
		s.Input.Results[0].Name = "github"
		s.Input.Results[0].Result.Items = []Item{item}
		cfg := DefaultConfig()
		cfg.ReviewRoutes = map[string]string{"demo/project": "codex-lead"}
		m := s.Project(cfg, now, "test")
		m.requestedPRs = nil
		m.Forge = []Card{{ID: "pr:" + ref.ID, Title: "Shared login", Owners: owners,
			Items: []Item{{Source: "github", Ref: ref, Evidence: item.Evidence}}}}
		return m
	}
	unreviewed := func(m Model) bool {
		return slices.ContainsFunc(radarProblems(m, m.Config, now), func(p Problem) bool { return p.Kind == ProblemPRUnreviewed })
	}
	builder := Owner{Kind: OwnerAgent, Handle: "builder", Session: "s1"}
	at := func(seat, commit string) Evidence {
		return Evidence{Field: "sharedLoginReview", Value: commit, Text: seat}
	}

	for _, row := range []struct {
		name     string
		owners   []Owner
		evidence []Evidence
		want     bool
	}{
		{name: "unattributed still needs review", owners: []Owner{builder}, want: true},
		{name: "old-head attribution still needs review", owners: []Owner{builder}, evidence: []Evidence{at("reviewer", "9999999999999999999999999999999999999999")}, want: true},
		{name: "distinct seat at exact head clears", owners: []Owner{builder}, evidence: []Evidence{at("reviewer", head)}},
		{name: "builder's own attribution never clears", owners: []Owner{builder}, evidence: []Evidence{at("builder", head)}, want: true},
		{name: "unresolved builder never clears", evidence: []Evidence{at("reviewer", head)}, want: true},
		{name: "multiple agent owners leave the builder unresolved", owners: []Owner{builder, {Kind: OwnerAgent, Handle: "second", Session: "s1"}}, evidence: []Evidence{at("reviewer", head)}, want: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := unreviewed(build(row.owners, row.evidence...)); got != row.want {
				t.Fatalf("pr_unreviewed = %t, want %t", got, row.want)
			}
		})
	}
}
