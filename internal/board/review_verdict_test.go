package board

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
)

func TestBoardProjectsReviewerVerdictOnRequestsAndLinkedPRCards(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	const (
		commitA = "80ef0901ad9a7ab0ac288422437bb300270e846f"
		commitB = "9f7e405f00228fefb83c12b3c1b73995fd97a2e3"
	)

	build := func(prHead string, extraMsgs map[string]Message) Model {
		t.Helper()
		msgs := map[string]Message{
			"s1#req-exact": {
				Key: "s1#req-exact", Namespace: "s1", ID: "req-exact",
				Kind: format.KindReviewRequest, From: "bob", To: []string{"carol", "dave"},
				Thread: "p2p/bob__carol", Subject: "Review PR #42", Created: now.Add(-10 * time.Minute).Format(time.RFC3339),
				Copies: []MessageCopy{{Session: "s1", Agents: []string{"bob", "carol", "dave"}}},
				Context: map[string]any{
					boardcontract.HandoffKey: map[string]any{"commit": commitA, "reviewer": "carol", "bead": "demo-42"},
					format.TaskRefKey:        "demo-42",
				},
			},
			"s1#resp-go": {
				Key: "s1#resp-go", Namespace: "s1", ID: "resp-go",
				Kind: format.KindReviewResponse, From: "carol", To: []string{"bob"},
				Thread: "p2p/bob__carol", Refs: []string{"req-exact"}, Created: now.Add(-5 * time.Minute).Format(time.RFC3339),
				Copies: []MessageCopy{{Session: "s1", Agents: []string{"bob", "carol"}}},
				Context: map[string]any{
					boardcontract.ReviewVerdictKey: map[string]any{"verdict": boardcontract.ReviewVerdictGo, "commit": commitA},
				},
			},
			"s1#resp-legacy": {
				Key: "s1#resp-legacy", Namespace: "s1", ID: "resp-legacy",
				Kind: format.KindReviewResponse, From: "dave", To: []string{"bob"},
				Thread: "p2p/bob__carol", Refs: []string{"req-exact"}, Created: now.Add(-4 * time.Minute).Format(time.RFC3339),
				Copies: []MessageCopy{{Session: "s1", Agents: []string{"bob", "dave"}}},
			},
		}
		for k, v := range extraMsgs {
			msgs[k] = v
		}
		s := Snapshot{
			Messages: msgs,
			Tasks: map[string]Task{
				"demo-42": {
					ID: "demo-42", Title: "Demo feature", Authority: "beads:demo-42",
					Fact: Item{State: StateActive, UpdatedAt: now},
				},
			},
		}
		prItem := Item{
			Source: "github",
			Ref:    Ref{Kind: RefForge, ID: "github.com/octo/demo#42"},
			State:  StateActive,
			Evidence: []Evidence{
				{Field: "type", Value: string(ForgePullRequest), URL: "https://github.com/octo/demo/pull/42"},
				{Field: "reviewDecision", Value: "REVIEW_REQUIRED"},
				{Field: "mergeable", Value: "MERGEABLE"},
				{Field: "checks", Value: "SUCCESS"},
				{Field: "headRefOid", Value: prHead},
			},
		}
		beadItem := Item{Source: "beads", Ref: Ref{Kind: RefBead, ID: "demo-42"}, State: StateActive, UpdatedAt: now}
		m := Model{
			GeneratedAt: now,
			PublishedAt: now,
			Generation:  1,
			Requests:    s.requestViewWithMemo(now, map[string]bool{}, nil, true, nil),
			Columns: []ColumnView{{
				ID: ColumnInFlight,
				Cards: []Card{{
					ID: "demo-42", Title: "Demo feature", current: true,
					Items: []Item{beadItem, prItem},
				}},
			}},
		}
		buildFlow(&m, []Item{prItem}, Input{Now: now, Config: DefaultConfig()}, nil)
		attachCardReviewVerdicts(&m)
		return m
	}

	// 1. Current head matches commitA: Requests shows structured verdict for carol and
	// "replied, verdict unspecified" for legacy dave; linked PR card shows AMQ verdict
	// beside forge REVIEW_REQUIRED without treating AMQ verdict as forge approval.
	m := build(commitA, nil)
	if len(m.Requests.Recent) != 1 {
		t.Fatalf("recent requests = %d, want 1", len(m.Requests.Recent))
	}
	facts := requestFacts(m.Requests.Recent[0])
	var factTexts []string
	for _, f := range facts {
		factTexts = append(factTexts, f.Text)
	}
	if !slices.ContainsFunc(factTexts, func(s string) bool {
		return strings.Contains(s, "reviewer verdict (AMQ): go on "+commitA[:10]+" (msg resp-go)")
	}) {
		t.Fatalf("missing structured request fact in %v", factTexts)
	}
	if !slices.ContainsFunc(factTexts, func(s string) bool {
		return strings.Contains(s, "dave in s1: replied, verdict unspecified")
	}) {
		t.Fatalf("missing legacy unspecified fact in %v", factTexts)
	}

	card := m.Columns[0].Cards[0]
	if len(card.ReviewVerdicts) != 1 || card.ReviewVerdicts[0].Historical || card.ReviewVerdicts[0].Verdict != boardcontract.ReviewVerdictGo {
		t.Fatalf("card verdicts = %+v", card.ReviewVerdicts)
	}
	if !slices.ContainsFunc(card.Facts, func(s string) bool { return strings.Contains(s, "PR #42 ● review requested ● CI green") }) ||
		!slices.ContainsFunc(card.Facts, func(s string) bool {
			return strings.Contains(s, "reviewer verdict (AMQ): go by carol in s1 on "+commitA[:10]+" (msg resp-go)")
		}) {
		t.Fatalf("card facts = %v", card.Facts)
	}
	// AMQ GO establishes fleet readiness without changing forge reviewDecision.
	problems, err := Check(m, DefaultConfig(), now)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if slices.ContainsFunc(problems, func(p Problem) bool { return p.Kind == ProblemPRGreenNeedsApproval }) {
		t.Fatalf("check problems = %+v, want no approval request after exact-head GO", problems)
	}
	if !slices.ContainsFunc(problems, func(p Problem) bool { return p.Kind == ProblemPRReadyToMerge }) {
		t.Fatalf("check problems = %+v, want pr_ready_to_merge after exact-head GO", problems)
	}
	if got := evidenceValue(card.Items[1], "reviewDecision"); got != "REVIEW_REQUIRED" {
		t.Fatalf("AMQ GO changed forge reviewDecision to %q", got)
	}

	// 2. Contradictory current evidence: dave reports changes_requested on commitA -> both shown.
	mConflict := build(commitA, map[string]Message{
		"s1#resp-changes": {
			Key: "s1#resp-changes", Namespace: "s1", ID: "resp-changes",
			Kind: format.KindReviewResponse, From: "dave", To: []string{"bob"},
			Thread: "p2p/bob__carol", Refs: []string{"req-exact"}, Created: now.Add(-2 * time.Minute).Format(time.RFC3339),
			Copies: []MessageCopy{{Session: "s1", Agents: []string{"bob", "dave"}}},
			Context: map[string]any{
				boardcontract.ReviewVerdictKey: map[string]any{"verdict": boardcontract.ReviewVerdictChangesRequested, "commit": commitA},
			},
		},
		// Mismatched commit is ignored and does not overwrite valid verdicts.
		"s1#resp-forged": {
			Key: "s1#resp-forged", Namespace: "s1", ID: "resp-forged",
			Kind: format.KindReviewResponse, From: "dave", To: []string{"bob"},
			Thread: "p2p/bob__carol", Refs: []string{"req-exact"}, Created: now.Add(-1 * time.Minute).Format(time.RFC3339),
			Copies: []MessageCopy{{Session: "s1", Agents: []string{"bob", "dave"}}},
			Context: map[string]any{
				boardcontract.ReviewVerdictKey: map[string]any{"verdict": boardcontract.ReviewVerdictGo, "commit": commitB},
			},
		},
	})
	conflictCard := mConflict.Columns[0].Cards[0]
	if len(conflictCard.ReviewVerdicts) != 2 {
		t.Fatalf("contradictory verdicts = %+v, want 2", conflictCard.ReviewVerdicts)
	}
	if !slices.ContainsFunc(conflictCard.Facts, func(s string) bool { return strings.Contains(s, "reviewer verdict (AMQ): go by carol in s1") }) ||
		!slices.ContainsFunc(conflictCard.Facts, func(s string) bool {
			return strings.Contains(s, "reviewer verdict (AMQ): changes_requested by dave in s1")
		}) {
		t.Fatalf("contradictory card facts = %v", conflictCard.Facts)
	}

	// 3. Head advances to commitB: prior verdict on commitA becomes historical.
	mHist := build(commitB, nil)
	histCard := mHist.Columns[0].Cards[0]
	if len(histCard.ReviewVerdicts) != 1 || !histCard.ReviewVerdicts[0].Historical {
		t.Fatalf("historical verdicts = %+v, want Historical=true", histCard.ReviewVerdicts)
	}
	if !slices.ContainsFunc(histCard.Facts, func(s string) bool {
		return strings.Contains(s, "historical reviewer verdict (AMQ): go by carol in s1 on "+commitA[:10])
	}) {
		t.Fatalf("historical card facts = %v", histCard.Facts)
	}
}

// Review finding (agent-message-queue-owpy): a verdict must require exact task
// or PR identity before matching a commit SHA so unrelated PRs sharing a commit
// never inherit another task's verdict, while an unlinked contributor PR bound
// by handoff.pull_request stays associated across head advances.
func TestReviewVerdictStaysBoundToItsTaskOrPullRequest(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	const (
		commitA = "80ef0901ad9a7ab0ac288422437bb300270e846f"
		commitB = "9f7e405f00228fefb83c12b3c1b73995fd97a2e3"
	)

	prItem := func(repo string, num int, head string) Item {
		ref, _ := ForgeItem("github.com", strings.Split(repo, "/")[0], strings.Split(repo, "/")[1], num)
		return Item{
			Source: "github",
			Ref:    ref,
			State:  StateActive,
			Evidence: []Evidence{
				{Field: "type", Value: string(ForgePullRequest), URL: "https://github.com/" + repo + "/pull/" + strings.TrimPrefix(ref.ID, "github.com/"+repo+"#")},
				{Field: "reviewDecision", Value: "REVIEW_REQUIRED"},
				{Field: "headRefOid", Value: head},
			},
		}
	}

	build := func(contribHead string) Model {
		s := Snapshot{
			Messages: map[string]Message{
				// Task-bound opener on demo-1.
				"s1#req-task": {
					Key: "s1#req-task", Namespace: "s1", ID: "req-task",
					Kind: format.KindReviewRequest, From: "bob", To: []string{"carol"},
					Thread: "p2p/bob__carol", Created: now.Add(-10 * time.Minute).Format(time.RFC3339),
					Copies: []MessageCopy{{Session: "s1", Agents: []string{"bob", "carol"}}},
					Context: map[string]any{
						boardcontract.HandoffKey: map[string]any{"commit": commitA, "reviewer": "carol", "bead": "demo-1"},
						format.TaskRefKey:        "demo-1",
					},
				},
				"s1#resp-task": {
					Key: "s1#resp-task", Namespace: "s1", ID: "resp-task",
					Kind: format.KindReviewResponse, From: "carol", To: []string{"bob"},
					Thread: "p2p/bob__carol", Refs: []string{"req-task"}, Created: now.Add(-9 * time.Minute).Format(time.RFC3339),
					Copies: []MessageCopy{{Session: "s1", Agents: []string{"bob", "carol"}}},
					Context: map[string]any{
						boardcontract.ReviewVerdictKey: map[string]any{"verdict": boardcontract.ReviewVerdictGo, "commit": commitA},
					},
				},
				// Unassociated opener (neither task nor pull_request).
				"s1#req-unlinked": {
					Key: "s1#req-unlinked", Namespace: "s1", ID: "req-unlinked",
					Kind: format.KindReviewRequest, From: "bob", To: []string{"dave"},
					Thread: "p2p/bob__dave", Created: now.Add(-8 * time.Minute).Format(time.RFC3339),
					Copies: []MessageCopy{{Session: "s1", Agents: []string{"bob", "dave"}}},
					Context: map[string]any{
						boardcontract.HandoffKey: map[string]any{"commit": commitA, "reviewer": "dave"},
					},
				},
				"s1#resp-unlinked": {
					Key: "s1#resp-unlinked", Namespace: "s1", ID: "resp-unlinked",
					Kind: format.KindReviewResponse, From: "dave", To: []string{"bob"},
					Thread: "p2p/bob__dave", Refs: []string{"req-unlinked"}, Created: now.Add(-7 * time.Minute).Format(time.RFC3339),
					Copies: []MessageCopy{{Session: "s1", Agents: []string{"bob", "dave"}}},
					Context: map[string]any{
						boardcontract.ReviewVerdictKey: map[string]any{"verdict": boardcontract.ReviewVerdictHold, "commit": commitA},
					},
				},
				// Contributor PR opener bound by handoff.pull_request with no bead.
				"s1#req-pr": {
					Key: "s1#req-pr", Namespace: "s1", ID: "req-pr",
					Kind: format.KindReviewRequest, From: "board", To: []string{"erin"},
					Thread: "review/ext/contrib/7", Created: now.Add(-6 * time.Minute).Format(time.RFC3339),
					Copies: []MessageCopy{{Session: "s1", Agents: []string{"board", "erin"}}},
					Context: map[string]any{
						boardcontract.HandoffKey: map[string]any{"commit": commitA, "reviewer": "erin", "pull_request": "https://github.com/ext/contrib/pull/7"},
					},
				},
				"s1#resp-pr": {
					Key: "s1#resp-pr", Namespace: "s1", ID: "resp-pr",
					Kind: format.KindReviewResponse, From: "erin", To: []string{"board"},
					Thread: "review/ext/contrib/7", Refs: []string{"req-pr"}, Created: now.Add(-5 * time.Minute).Format(time.RFC3339),
					Copies: []MessageCopy{{Session: "s1", Agents: []string{"board", "erin"}}},
					Context: map[string]any{
						boardcontract.ReviewVerdictKey: map[string]any{"verdict": boardcontract.ReviewVerdictChangesRequested, "commit": commitA},
					},
				},
			},
			Tasks: map[string]Task{
				"demo-1":  {ID: "demo-1", Title: "First", Authority: "beads:demo-1", Fact: Item{State: StateActive, UpdatedAt: now}},
				"other-2": {ID: "other-2", Title: "Second", Authority: "beads:other-2", Fact: Item{State: StateActive, UpdatedAt: now}},
			},
		}
		m := Model{
			GeneratedAt: now,
			PublishedAt: now,
			Generation:  1,
			Requests:    s.requestViewWithMemo(now, map[string]bool{}, nil, true, nil),
			Columns: []ColumnView{{
				ID: ColumnInFlight,
				Cards: []Card{
					{ID: "demo-1", Title: "First", current: true, Items: []Item{{Source: "beads", Ref: Ref{Kind: RefBead, ID: "demo-1"}, State: StateActive}, prItem("octo/a", 1, commitA)}},
					{ID: "other-2", Title: "Second", current: true, Items: []Item{{Source: "beads", Ref: Ref{Kind: RefBead, ID: "other-2"}, State: StateActive}, prItem("octo/b", 2, commitA)}},
				},
			}},
			Forge: []Card{
				{ID: "github.com/ext/contrib#7", Title: "Contributor PR", current: true, Items: []Item{prItem("ext/contrib", 7, contribHead)}},
			},
		}
		attachCardReviewVerdicts(&m)
		return m
	}

	m := build(commitA)
	// demo-1 receives only carol's task-bound GO, never dave's unlinked HOLD or erin's PR #7 verdict.
	if got := m.Columns[0].Cards[0].ReviewVerdicts; len(got) != 1 || got[0].ResponseID != "resp-task" || got[0].Historical {
		t.Fatalf("demo-1 verdicts = %+v, want only current resp-task", got)
	}
	// other-2 shares commitA but belongs to another task/repo/PR: must receive no verdict.
	if got := m.Columns[0].Cards[1].ReviewVerdicts; len(got) != 0 {
		t.Fatalf("unrelated other-2 verdicts = %+v, want none", got)
	}
	// Contributor PR #7 receives only erin's handoff.pull_request verdict as current on commitA.
	if got := m.Forge[0].ReviewVerdicts; len(got) != 1 || got[0].ResponseID != "resp-pr" || got[0].Historical {
		t.Fatalf("contrib PR #7 verdicts at commitA = %+v, want current resp-pr", got)
	}
	// When contributor PR #7 advances to commitB, the PR association remains and marks resp-pr historical.
	mNext := build(commitB)
	if got := mNext.Forge[0].ReviewVerdicts; len(got) != 1 || got[0].ResponseID != "resp-pr" || !got[0].Historical {
		t.Fatalf("contrib PR #7 verdicts at commitB = %+v, want historical resp-pr", got)
	}
}

// Review finding (agent-message-queue-owpy): when one task card carries two
// open PRs at the same commit, a reviewer's HOLD on PR 1 and GO on PR 2 must
// both remain on the card with each PR identified.
func TestSharedTaskCardRetainsDistinctPRVerdictsAtSameCommit(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	const commitA = "80ef0901ad9a7ab0ac288422437bb300270e846f"

	pr1Ref, _ := ForgeItem("github.com", "octo", "repo-a", 1)
	pr2Ref, _ := ForgeItem("github.com", "octo", "repo-b", 2)
	s := Snapshot{
		Messages: map[string]Message{
			"s1#req-pr1": {
				Key: "s1#req-pr1", Namespace: "s1", ID: "req-pr1",
				Kind: format.KindReviewRequest, From: "bob", To: []string{"carol"},
				Thread: "review/octo/repo-a/1", Created: now.Add(-10 * time.Minute).Format(time.RFC3339),
				Copies: []MessageCopy{{Session: "s1", Agents: []string{"bob", "carol"}}},
				Context: map[string]any{
					boardcontract.HandoffKey: map[string]any{"commit": commitA, "reviewer": "carol", "pull_request": "https://github.com/octo/repo-a/pull/1"},
					format.TaskRefKey:        "demo-shared",
				},
			},
			"s1#resp-pr1": {
				Key: "s1#resp-pr1", Namespace: "s1", ID: "resp-pr1",
				Kind: format.KindReviewResponse, From: "carol", To: []string{"bob"},
				Thread: "review/octo/repo-a/1", Refs: []string{"req-pr1"}, Created: now.Add(-8 * time.Minute).Format(time.RFC3339),
				Copies: []MessageCopy{{Session: "s1", Agents: []string{"bob", "carol"}}},
				Context: map[string]any{
					boardcontract.ReviewVerdictKey: map[string]any{"verdict": boardcontract.ReviewVerdictHold, "commit": commitA},
				},
			},
			"s1#req-pr2": {
				Key: "s1#req-pr2", Namespace: "s1", ID: "req-pr2",
				Kind: format.KindReviewRequest, From: "bob", To: []string{"carol"},
				Thread: "review/octo/repo-b/2", Created: now.Add(-6 * time.Minute).Format(time.RFC3339),
				Copies: []MessageCopy{{Session: "s1", Agents: []string{"bob", "carol"}}},
				Context: map[string]any{
					boardcontract.HandoffKey: map[string]any{"commit": commitA, "reviewer": "carol", "pull_request": "https://github.com/octo/repo-b/pull/2"},
					format.TaskRefKey:        "demo-shared",
				},
			},
			"s1#resp-pr2": {
				Key: "s1#resp-pr2", Namespace: "s1", ID: "resp-pr2",
				Kind: format.KindReviewResponse, From: "carol", To: []string{"bob"},
				Thread: "review/octo/repo-b/2", Refs: []string{"req-pr2"}, Created: now.Add(-4 * time.Minute).Format(time.RFC3339),
				Copies: []MessageCopy{{Session: "s1", Agents: []string{"bob", "carol"}}},
				Context: map[string]any{
					boardcontract.ReviewVerdictKey: map[string]any{"verdict": boardcontract.ReviewVerdictGo, "commit": commitA},
				},
			},
		},
		Tasks: map[string]Task{
			"demo-shared": {ID: "demo-shared", Title: "Shared task", Authority: "beads:demo-shared", Fact: Item{State: StateActive, UpdatedAt: now}},
		},
	}
	m := Model{
		GeneratedAt: now,
		PublishedAt: now,
		Generation:  1,
		Requests:    s.requestViewWithMemo(now, map[string]bool{}, nil, true, nil),
		Columns: []ColumnView{{
			ID: ColumnInFlight,
			Cards: []Card{{
				ID: "demo-shared", Title: "Shared task", current: true,
				Items: []Item{
					{Source: "beads", Ref: Ref{Kind: RefBead, ID: "demo-shared"}, State: StateActive},
					{Source: "github", Ref: pr1Ref, State: StateActive, Evidence: []Evidence{
						{Field: "type", Value: string(ForgePullRequest), URL: "https://github.com/octo/repo-a/pull/1"},
						{Field: "headRefOid", Value: commitA},
					}},
					{Source: "github", Ref: pr2Ref, State: StateActive, Evidence: []Evidence{
						{Field: "type", Value: string(ForgePullRequest), URL: "https://github.com/octo/repo-b/pull/2"},
						{Field: "headRefOid", Value: commitA},
					}},
				},
			}},
		}},
	}
	attachCardReviewVerdicts(&m)
	card := m.Columns[0].Cards[0]
	if len(card.ReviewVerdicts) != 2 {
		t.Fatalf("shared card verdicts = %+v, want 2 (hold on PR #1 and go on PR #2)", card.ReviewVerdicts)
	}
	if !slices.ContainsFunc(card.Facts, func(s string) bool {
		return strings.Contains(s, "reviewer verdict (AMQ): hold by carol in s1") && strings.Contains(s, "PR #1") && strings.Contains(s, "octo/repo-a#1")
	}) {
		t.Fatalf("shared card facts missing labeled HOLD on PR #1: %v", card.Facts)
	}
	if !slices.ContainsFunc(card.Facts, func(s string) bool {
		return strings.Contains(s, "reviewer verdict (AMQ): go by carol in s1") && strings.Contains(s, "PR #2") && strings.Contains(s, "octo/repo-b#2")
	}) {
		t.Fatalf("shared card facts missing labeled GO on PR #2: %v", card.Facts)
	}
}
