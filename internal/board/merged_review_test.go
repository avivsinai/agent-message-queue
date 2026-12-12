package board

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

func mergedReviewFixturePR(repo string, number int, head, mergeSHA, base, defaultBranch string, defaultBaseMerge bool, mergedAt time.Time, useReasonFallback bool, relations ...Relation) Item {
	num := strconv.Itoa(number)
	refID := "github.com/" + repo + "#" + num
	ev := []Evidence{
		{Field: "type", Value: ForgePullRequest, Text: "PR #" + num, URL: "https://github.com/" + repo + "/pull/" + num},
		{Field: "headRefOid", Value: head},
		{Field: "merge_sha", Value: mergeSHA},
		{Field: "baseRefName", Value: base},
		{Field: "defaultBranch", Value: defaultBranch},
		{Field: "default_base_merge", Value: strconv.FormatBool(defaultBaseMerge)},
	}
	var reason Reason
	if useReasonFallback {
		reason = Reason{Field: "mergedAt", Since: mergedAt}
	} else {
		ev = append(ev, Evidence{Field: "mergedAt", Value: mergedAt.UTC().Format(time.RFC3339)})
	}
	return Item{
		Ref:       Ref{Kind: RefForge, ID: refID},
		Source:    "github",
		State:     StateDone,
		Title:     "Merged change",
		Evidence:  ev,
		Reason:    reason,
		Relations: relations,
		UpdatedAt: mergedAt,
	}
}

func mergedReviewSnapshot(now time.Time, githubRes Result, beadsRes *Result, msgs ...Message) Snapshot {
	s := requestSnapshot(msgs...)
	s.PublishedAt = now
	s.Input.Results = append(s.Input.Results, NamedResult{Name: "github", Result: githubRes})
	if beadsRes != nil {
		s.Input.Results = append(s.Input.Results, NamedResult{Name: "beads", Result: *beadsRes})
	}
	// Make the reviewer look silent on open work so any unsuppressed request
	// produces seat_silent_on_work plus the owner withdrawal remedy.
	s.Input.Results = append(s.Input.Results, NamedResult{Name: "amq", Result: Result{
		Status:     StatusOK,
		ObservedAt: now,
		AMQ:        &AMQContext{Sessions: []SessionInfo{{Name: "s1", Path: "/base/s1"}}},
		Roster: []RosterEntry{
			{Session: "s1", Handle: "amit", ValidHandle: true, Counted: true, PresenceSource: "notifier_live", LastReadAt: now},
			{Session: "s1", Handle: "claude", ValidHandle: true, Counted: true, PresenceSource: "notifier_live", LastReadAt: now.Add(-3 * time.Hour)},
		},
	}})
	return s
}

func checkFullAndWatch(t *testing.T, s Snapshot, now time.Time) ([]Problem, []Problem) {
	t.Helper()
	cfg := DefaultConfig()
	fullModel := s.ProjectCheck(cfg, now, Freshness{})
	fullProblems, err := Check(fullModel, cfg, now)
	if err != nil {
		t.Fatalf("Check(full): %v", err)
	}
	obs := NewObligationState()
	watchModel := s.ProjectCheckWith(cfg, now, Freshness{}, obs)
	watchProblems, err := Check(watchModel, cfg, now)
	if err != nil {
		t.Fatalf("Check(watch): %v", err)
	}
	return fullProblems, watchProblems
}

func hasProblemKindForRequest(problems []Problem, kind ProblemKind, key string) (Problem, bool) {
	for _, p := range problems {
		if p.Kind == kind && (key == "" || p.Request == key || strings.Contains(p.Request, key)) {
			return p, true
		}
	}
	return Problem{}, false
}

// Happy path for agent-message-queue-7p97: when a review request's exact bound
// head merges onto the default branch, the floor stops nudging the reviewer
// and stops offering owner withdrawal, shows the requester one stale-resolved
// command line (matching between full and watch projections), and allows only
// that verified merged-head review to be settled by its requester.
func TestMergedPRReviewSuppressesNudgeAndNotifiesRequester(t *testing.T) {
	now := time.Date(2026, 12, 11, 15, 40, 0, 0, time.UTC)
	mergedAt := time.Date(2026, 12, 11, 14, 41, 54, 0, time.UTC)
	head := strings.Repeat("a", 40)
	mergeSHA := strings.Repeat("b", 40)

	ask := requestMessage("req-merged", format.KindReviewRequest, "p2p/amit__claude", "amit", []string{"claude"}, "s1", now.Add(-3*time.Hour))
	ask.Root = "/base/s1"
	ask.Copies = []MessageCopy{{Root: "/base/s1", Session: "s1", Agents: []string{"amit", "claude"}}}
	ask.Context = map[string]any{
		format.HandoffKey: map[string]any{"commit": head, "reviewer": "claude@s1"},
		format.TaskRefKey: "agent-message-queue-zfuj",
	}
	// An unrelated done todo from the same requester must not become requester-settleable.
	doneTodo := requestMessage("todo-done", format.KindTodo, "p2p/amit__claude", "amit", []string{"claude"}, "s1", now.Add(-2*time.Hour))
	doneTodo.Root = "/base/s1"
	doneTodo.Copies = []MessageCopy{{Root: "/base/s1", Session: "s1", Agents: []string{"amit", "claude"}}}
	doneTodo.Context = map[string]any{format.TaskRefKey: "agent-message-queue-other"}

	pr := mergedReviewFixturePR("example/project", 2268, head, mergeSHA, "main", "main", true, mergedAt, true)
	ghRes := Result{Status: StatusOK, ObservedAt: now, Items: []Item{pr}}
	beadsRes := &Result{Status: StatusOK, ObservedAt: now, BeadIDs: map[string]string{
		"agent-message-queue-zfuj":  "in_progress",
		"agent-message-queue-other": "closed",
	}}
	s := mergedReviewSnapshot(now, ghRes, beadsRes, ask, doneTodo)

	fullProblems, watchProblems := checkFullAndWatch(t, s, now)
	for label, problems := range map[string][]Problem{"full": fullProblems, "watch": watchProblems} {
		if p, found := hasProblemKindForRequest(problems, ProblemSeatSilentOnWork, ask.Key); found {
			t.Fatalf("%s emitted reviewer silence nudge for merged head: %+v", label, p)
		}
		for _, p := range problems {
			if strings.Contains(p.Text, "amq thread settle --me user") {
				t.Fatalf("%s offered owner withdrawal for merged head: %+v", label, p)
			}
		}
		p, found := hasProblemKindForRequest(problems, ProblemMergedPRReviewOpen, ask.Key)
		if !found {
			t.Fatalf("%s missing merged_pr_review_open requester line: %+v", label, problems)
		}
		if p.Handle != "amit" || p.Session != "s1" || !strings.Contains(p.Text, "amq thread settle --stale-resolved --me amit") || !strings.Contains(p.Text, "example/project#2268") {
			t.Fatalf("%s merged_pr_review_open = %+v", label, p)
		}
	}

	view := s.RequestView(now)
	selected := SettledRequests(view, "amit", "s1", "/base/s1", nil)
	var sawReview, sawTodo bool
	for _, cand := range selected {
		switch cand.Request.Message.ID {
		case "req-merged":
			sawReview = true
			if cand.NotYours || cand.Settlement == nil || cand.Settlement.Requester != "amit" || cand.Settlement.OwedBy != "claude" {
				t.Fatalf("merged review candidate for requester = %+v", cand)
			}
		case "todo-done":
			sawTodo = true
			if !cand.NotYours || (cand.Settlement != nil && cand.Settlement.Requester != "") {
				t.Fatalf("unrelated done todo became requester-settleable: %+v", cand)
			}
		}
	}
	if !sawReview || !sawTodo {
		t.Fatalf("missing expected candidates: review=%v todo=%v selected=%+v", sawReview, sawTodo, selected)
	}

	// Verify Notify delivers the merged_pr_review_open line strictly to the requester,
	// never nudging the reviewer or escalating to the owner.
	store := noticeStore(t)
	runner := &noticeRunner{}
	rep := Notify(context.Background(), NotifyPlan{
		Sender:     "board",
		Session:    "s1",
		Recipients: []string{"claude"},
		Roster: []RosterEntry{
			{Session: "s1", Handle: "board", ValidHandle: true},
			{Session: "s1", Handle: "claude", ValidHandle: true},
			{Session: "s1", Handle: "amit", ValidHandle: true},
		},
		Env:       Env{Run: runner},
		Store:     store,
		Config:    DefaultConfig(),
		Now:       func() time.Time { return now },
		Projected: func(_ Snapshot, at time.Time) Model { return s.ProjectCheck(DefaultConfig(), at, Freshness{}) },
	})
	if rep.Err != nil || rep.NoticeErr != nil {
		t.Fatalf("Notify: err=%v noticeErr=%v", rep.Err, rep.NoticeErr)
	}
	var mergedCalls []noticeCall
	for _, call := range runner.calls {
		args := strings.Join(call.argv, " ")
		if strings.Contains(args, "seat_silent_on_work") || strings.Contains(args, "--to user") {
			t.Fatalf("Notify emitted reviewer nudge or owner notice for merged head: %+v", call)
		}
		if strings.Contains(args, "merged_pr_review_open") {
			mergedCalls = append(mergedCalls, call)
		}
	}
	if len(mergedCalls) != 1 || !strings.Contains(strings.Join(mergedCalls[0].argv, " "), "--to amit") || !strings.Contains(mergedCalls[0].body, "amq thread settle --stale-resolved --me amit") {
		t.Fatalf("Notify merged_pr_review_open calls = %+v, want one notice to amit with stale-resolved command", mergedCalls)
	}
}

// Regression test for agent-message-queue-7p97 (PR #2268, gap 4):
// a review request whose bound head equals the default-branch merged head
// stops reviewer nudges and owner withdrawal offers and shows the requester
// one stale-resolved line, while a request on an older head (even for the same
// already-closed bead), a non-default-branch merge, stale/partial GitHub data,
// or a mismatched PR/task link keeps today's alerts unchanged across both full
// and watch projections.
func TestMergedPRReviewKeepsOlderHeadAndUnverifiedMergesOpen(t *testing.T) {
	now := time.Date(2026, 12, 11, 15, 40, 0, 0, time.UTC)
	mergedAt := time.Date(2026, 12, 11, 14, 41, 54, 0, time.UTC)
	mergedHead := "0393436255f87bf516415071514abb95aebbebbc"
	olderHead := "22803325564ee6118b76abe9a9ecd9b4150d7848"
	mergeSHA := "53b1bdf9a42d0b4c181a1bdf1055e744d7342a6d"

	cases := []struct {
		name              string
		recipients        []string
		reqCommit         string
		reqPR             string
		defaultBase       bool
		ghStatus          SourceStatus
		ghObservedAt      time.Time
		prRelations       []Relation
		wantSuppressed    bool
		wantStaleResolved bool
	}{
		{
			name:              "exact merged head settles even with closed bead",
			reqCommit:         mergedHead,
			defaultBase:       true,
			ghStatus:          StatusOK,
			ghObservedAt:      now,
			wantSuppressed:    true,
			wantStaleResolved: true,
		},
		{
			// Multi-recipient exact-head review_request cannot be executed by
			// the requester via --stale-resolved, so full and watch keep the
			// existing alert and owner remedy instead of prescribing a dead command.
			name:              "multi-recipient merged head keeps alerts when requester cannot execute",
			recipients:        []string{"claude", "agy"},
			reqCommit:         mergedHead,
			defaultBase:       true,
			ghStatus:          StatusOK,
			ghObservedAt:      now,
			wantSuppressed:    false,
			wantStaleResolved: true,
		},
		{
			name:              "older head stays open even with same already-closed bead",
			reqCommit:         olderHead,
			defaultBase:       true,
			ghStatus:          StatusOK,
			ghObservedAt:      now,
			wantSuppressed:    false,
			wantStaleResolved: false,
		},
		{
			name:              "non-default-branch merge stays open",
			reqCommit:         mergedHead,
			defaultBase:       false,
			ghStatus:          StatusOK,
			ghObservedAt:      now,
			wantSuppressed:    false,
			wantStaleResolved: false,
		},
		{
			name:              "stale github source does not suppress alerts",
			reqCommit:         mergedHead,
			defaultBase:       true,
			ghStatus:          StatusOK,
			ghObservedAt:      now.Add(-2 * time.Hour),
			wantSuppressed:    false,
			wantStaleResolved: false,
		},
		{
			name:              "degraded github source does not suppress alerts",
			reqCommit:         mergedHead,
			defaultBase:       true,
			ghStatus:          StatusDegraded,
			ghObservedAt:      now,
			wantSuppressed:    false,
			wantStaleResolved: false,
		},
		{
			name:              "mismatched handoff pull_request stays open",
			reqCommit:         mergedHead,
			reqPR:             "https://github.com/example/project/pull/9999",
			defaultBase:       true,
			ghStatus:          StatusOK,
			ghObservedAt:      now,
			wantSuppressed:    false,
			wantStaleResolved: false,
		},
		{
			name:              "conflicting explicit bead link on PR stays open",
			reqCommit:         mergedHead,
			defaultBase:       true,
			ghStatus:          StatusOK,
			ghObservedAt:      now,
			prRelations:       []Relation{{Kind: RelationSameWork, To: Ref{Kind: RefBead, ID: "agent-message-queue-different"}}},
			wantSuppressed:    false,
			wantStaleResolved: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recipients := tc.recipients
			if len(recipients) == 0 {
				recipients = []string{"claude"}
			}
			agents := append([]string{"amit"}, recipients...)
			ask := requestMessage("req-2268", format.KindReviewRequest, "work/zfuj", "amit", recipients, "s1", now.Add(-3*time.Hour))
			ask.Root = "/base/s1"
			ask.Copies = []MessageCopy{{Root: "/base/s1", Session: "s1", Agents: agents}}
			handoff := map[string]any{"commit": tc.reqCommit, "reviewer": "claude@s1"}
			if tc.reqPR != "" {
				handoff["pull_request"] = tc.reqPR
			}
			ask.Context = map[string]any{
				format.HandoffKey: handoff,
				format.TaskRefKey: "agent-message-queue-zfuj",
			}

			base := "main"
			if !tc.defaultBase {
				base = "stack/base"
			}
			pr := mergedReviewFixturePR("example/project", 2268, mergedHead, mergeSHA, base, "main", tc.defaultBase, mergedAt, false, tc.prRelations...)
			ghRes := Result{Status: tc.ghStatus, ObservedAt: tc.ghObservedAt, Items: []Item{pr}}
			// Same already-closed bead in every row so the older-head row proves
			// closed-bead suppression never hides an older reviewed head.
			beadsRes := &Result{Status: StatusOK, ObservedAt: now, BeadIDs: map[string]string{
				"agent-message-queue-zfuj": "closed",
			}}
			s := mergedReviewSnapshot(now, ghRes, beadsRes, ask)

			fullProblems, watchProblems := checkFullAndWatch(t, s, now)
			for label, problems := range map[string][]Problem{"full": fullProblems, "watch": watchProblems} {
				silent, hasSilent := hasProblemKindForRequest(problems, ProblemSeatSilentOnWork, ask.Key)
				_, hasMerged := hasProblemKindForRequest(problems, ProblemMergedPRReviewOpen, ask.Key)
				if tc.wantSuppressed {
					if hasSilent || !hasMerged {
						t.Fatalf("%s: want suppressed + merged_pr_review_open, got silent=%v merged=%v problems=%+v", label, hasSilent, hasMerged, problems)
					}
				} else {
					if !hasSilent || hasMerged || !strings.Contains(silent.Text, "amq thread settle --me user") {
						t.Fatalf("%s: want unchanged silence+withdrawal alert, got silent=%v (%q) merged=%v", label, hasSilent, silent.Text, hasMerged)
					}
				}
			}

			view := s.RequestView(now)
			if len(view.Recent) != 1 || view.Recent[0].StaleResolved != tc.wantStaleResolved {
				t.Fatalf("RequestView StaleResolved = %+v, want %v", view.Recent, tc.wantStaleResolved)
			}
			selected := SettledRequests(view, "amit", "s1", "/base/s1", nil)
			executable := false
			for _, cand := range selected {
				if !cand.NotYours && cand.Settlement != nil && cand.Settlement.Requester == "amit" {
					executable = true
				}
			}
			if executable != tc.wantSuppressed {
				t.Fatalf("SettledRequests executable for requester = %v, want %v (selected=%+v)", executable, tc.wantSuppressed, selected)
			}
		})
	}
}
