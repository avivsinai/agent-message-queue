package board

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

func retroDeliveryAddGitHub(t *testing.T, state *Snapshot, created time.Time, commits []CommitChecks) {
	t.Helper()
	alpha := state.ModelAt(usage.RosterKey{Session: "alpha", Handle: "alpha-1"}, created.Add(30*time.Minute))
	if alpha.Repo == nil {
		t.Fatal("delivery fixture has no declared alpha repository")
	}
	state.Input.Results = append(state.Input.Results, NamedResult{Name: "github", Result: Result{
		Status: StatusOK, RepositoryRoots: map[string]string{*alpha.Repo: "octo-org/demo"}, CommitChecks: commits,
	}})
}

func retroDeliveryFixture(t *testing.T) (Snapshot, time.Time, RetroDeliveryReport) {
	t.Helper()
	state, created := modelHistoryFixture(t)
	shaA, shaB, shaC, shaD := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	modelHistoryEvent(t, &state, created, "d-alpha", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-alpha", shaA, "S"), "task:t-alpha")
	modelHistoryEvent(t, &state, created, "r-alpha", "alpha", "alpha-lead", "review_response", 31, modelHistoryReview("t-alpha", "fix", 1, false), "task:t-alpha")
	modelHistoryEvent(t, &state, created, "d-beta", "alpha", "alpha-1", "handoff", 34, modelHistoryDelivery("t-beta", shaB, "M"), "task:t-beta")
	modelHistoryEvent(t, &state, created, "r-beta-fix", "alpha", "alpha-lead", "review_response", 35, modelHistoryReview("t-beta", "fix", 1, false), "task:t-beta")
	modelHistoryEvent(t, &state, created, "r-beta-pass", "alpha", "alpha-lead", "review_response", 36, modelHistoryReview("t-beta", "pass", 2, false), "task:t-beta")
	modelHistoryEvent(t, &state, created, "d-alpha-fix", "alpha", "alpha-1", "handoff", 40, modelHistoryDelivery("t-alpha", shaC, "M"), "task:t-alpha")
	modelHistoryEvent(t, &state, created, "r-alpha-final", "alpha", "alpha-lead", "review_response", 41, modelHistoryReview("t-alpha", "pass", 1, false), "task:t-alpha")
	modelHistoryEvent(t, &state, created, "d-gamma", "beta", "beta-1", "handoff", 50, modelHistoryDelivery("t-gamma", shaD, "L"), "task:t-gamma")
	modelHistoryEvent(t, &state, created, "r-gamma", "beta", "beta-lead", "review_response", 51, modelHistoryReview("t-gamma", "pass", 1, false), "task:t-gamma")
	retroDeliveryAddGitHub(t, &state, created, []CommitChecks{
		{Repository: "octo-org/demo", SHA: shaA, Verdict: "SUCCESS", Runs: []CheckRun{
			{ID: 101, Name: "test", Conclusion: "FAILURE", StartedAt: created.Add(29 * time.Minute), Workflow: "ci.yml", App: "github-actions"},
			{ID: 102, Name: "test", Conclusion: "SUCCESS", StartedAt: created.Add(35 * time.Minute), Workflow: "ci.yml", App: "github-actions"},
		}},
		{Repository: "octo-org/demo", SHA: shaB, Verdict: "FAILURE", Runs: []CheckRun{{ID: 201, Name: "test", Conclusion: "FAILURE", StartedAt: created}}},
		{Repository: "octo-org/demo", SHA: shaC, Verdict: "PENDING", Runs: []CheckRun{{ID: 301, Name: "test", StartedAt: created}}},
	})
	since, until := created.Add(10*time.Minute), created.Add(90*time.Minute)
	return state, created, state.deliveryHistory(since, until, until)
}

func retroDeliveryRow(t *testing.T, report RetroDeliveryReport, eventID string) RetroDeliveryRow {
	t.Helper()
	for _, row := range report.Rows {
		if row.DeliveryEventID == eventID {
			return row
		}
	}
	t.Fatalf("delivery event %q is absent from %#v", eventID, report.Rows)
	return RetroDeliveryRow{}
}

func TestRetroDeliveryJoinsPerDeliveryCIAndReviews(t *testing.T) {
	state, created, report := retroDeliveryFixture(t)
	if report.Schema != 1 || !report.HistoryCovered || len(report.Rows) != 4 {
		t.Fatalf("delivery report = %+v", report)
	}
	first := retroDeliveryRow(t, report, "d-alpha")
	if first.CI == nil || first.CI.Verdict != "SUCCESS" || first.CI.Retries == nil || *first.CI.Retries != 1 {
		t.Fatalf("first delivery CI = %+v, want one retry followed by success", first.CI)
	}
	if first.Review == nil || first.Review.Verdict != "fix" || !slices.Equal(first.Review.EventIDs, []string{"r-alpha"}) {
		t.Fatalf("first delivery review = %+v", first.Review)
	}
	if first.Repository == nil || *first.Repository != "octo-org/demo" || first.RepoLabel == nil || *first.RepoLabel == "" {
		t.Fatalf("first delivery repository = %v, label = %v", first.Repository, first.RepoLabel)
	}
	second := retroDeliveryRow(t, report, "d-alpha-fix")
	if second.CI == nil || second.CI.Verdict != "PENDING" || second.Review == nil || second.Review.Verdict != "pass" {
		t.Fatalf("second delivery CI/review = %+v/%+v", second.CI, second.Review)
	}
	beta := retroDeliveryRow(t, report, "d-beta")
	if beta.CI == nil || beta.CI.Verdict != "FAILURE" || beta.Review == nil || beta.Review.Verdict != "pass" || beta.Review.Round != 2 {
		t.Fatalf("beta CI/review = %+v/%+v", beta.CI, beta.Review)
	}
	if !slices.Equal(beta.Review.EventIDs, []string{"r-beta-pass"}) {
		t.Fatalf("latest review event IDs = %v", beta.Review.EventIDs)
	}
	gamma := retroDeliveryRow(t, report, "d-gamma")
	if gamma.CI != nil || !slices.Contains(gamma.Reasons, "repo_not_tracked") || gamma.Review == nil {
		t.Fatalf("untracked delivery = %+v", gamma)
	}
	if len(report.Seats) != 2 {
		t.Fatalf("seat coverage = %+v", report.Seats)
	}
	alphaSeat, betaSeat := report.Seats[0], report.Seats[1]
	if alphaSeat.CI.Matched != 3 || alphaSeat.CI.Total != 3 || alphaSeat.Reviews.Matched != 3 || alphaSeat.Reviews.Total != 3 || len(alphaSeat.CI.Reasons) != 0 || len(alphaSeat.Reviews.Reasons) != 0 {
		t.Fatalf("alpha coverage = %+v", alphaSeat)
	}
	if betaSeat.CI.Matched != 0 || betaSeat.CI.Total != 1 || betaSeat.Reviews.Matched != 1 || betaSeat.Reviews.Total != 1 || betaSeat.CI.Reasons["repo_not_tracked"] != 1 {
		t.Fatalf("beta coverage = %+v", betaSeat)
	}
	data, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("cost")) {
		t.Fatalf("slice 1 unexpectedly includes cost: %s", data)
	}
	before, err := state.ModelHistory(created.Add(10*time.Minute), created.Add(90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	beforeJSON, err := json.Marshal(before)
	if err != nil {
		t.Fatal(err)
	}
	_ = state.deliveryHistory(created.Add(10*time.Minute), created.Add(90*time.Minute), created.Add(90*time.Minute))
	after, err := state.ModelHistory(created.Add(10*time.Minute), created.Add(90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	afterJSON, err := json.Marshal(after)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeJSON, afterJSON) {
		t.Fatal("delivery projection changed existing model history JSON")
	}
}

func TestRetroDeliveryCountsChangeRequestsPerReviewedDelivery(t *testing.T) {
	state, created := modelHistoryFixture(t)
	mergeSHA := strings.Repeat("a", 40)
	heads := []string{strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)}
	delivery := modelHistoryDelivery("t-cr", mergeSHA, "S")
	delivery["head"] = heads[2]
	modelHistoryEvent(t, &state, created, "d-cr", "alpha", "alpha-1", "handoff", 30, delivery, "task:t-cr")
	modelHistoryEvent(t, &state, created, "r-cr-final", "alpha", "alpha-lead", "review_response", 33, modelHistoryReview("t-cr", "pass", 3, false), "task:t-cr")
	modelHistoryEvent(t, &state, created, "d-open", "alpha", "alpha-1", "handoff", 40, modelHistoryDelivery("t-open", mergeSHA, "S"), "task:t-open")
	// The land-time model record carries only a final pass. The two typed
	// changes-requested replies still belong to this exact reviewed PR.
	if state.Tasks == nil {
		state.Tasks = map[string]Task{}
	}
	state.Tasks["t-cr"] = Task{ID: "t-cr", Title: "typed replies", Aliases: []string{"t-cr", "beads:/work/.beads/embeddeddolt:t-cr"}, Fact: Item{State: StateDone, UpdatedAt: created}}
	for i, id := range []string{"req-typed-1", "req-typed-2"} {
		round := i + 1
		state.Messages["models#"+id] = Message{
			Namespace: "models", Key: "models#" + id, Root: state.BaseRoot, ID: id,
			Session: "alpha", From: "alpha-1", To: []string{"alpha-lead"}, Kind: "review_request",
			Thread: "p2p/alpha-1__alpha-lead", Created: created.Add(time.Duration(30+round) * time.Minute).Format(time.RFC3339Nano),
			Copies:  []MessageCopy{{Session: "alpha", Agents: []string{"alpha-1", "alpha-lead"}}},
			Context: map[string]any{"handoff": map[string]any{"commit": heads[i], "reviewer": "alpha-lead"}, "task_ref": "t-cr"},
		}
		response := "resp-typed-" + string(rune('0'+round))
		state.Messages["models#"+response] = Message{
			Namespace: "models", Key: "models#" + response, Root: state.BaseRoot, ID: response,
			Session: "alpha", From: "alpha-lead", To: []string{"alpha-1"}, Kind: "review_response",
			Thread: "p2p/alpha-1__alpha-lead", Refs: []string{id}, Created: created.Add(time.Duration(31+round) * time.Minute).Format(time.RFC3339Nano),
			Copies:  []MessageCopy{{Session: "alpha", Agents: []string{"alpha-1", "alpha-lead"}}},
			Context: map[string]any{"review_verdict": map[string]any{"verdict": "changes_requested", "commit": heads[i]}},
		}
	}
	until := created.Add(90 * time.Minute)
	report := state.deliveryHistory(created.Add(10*time.Minute), until, until)
	if row := retroDeliveryRow(t, report, "d-cr"); row.ChangesRequested == nil || *row.ChangesRequested != 2 {
		t.Fatalf("reviewed delivery changes_requested = %d, want 2; review=%+v reasons=%v", *row.ChangesRequested, row.Review, row.Reasons)
	}
	if row := retroDeliveryRow(t, report, "d-open"); row.ChangesRequested != nil {
		t.Fatalf("unreviewed delivery changes_requested = %v, want unknown", *row.ChangesRequested)
	}
	if got := report.ChangeRequests; got.Count == nil || *got.Count != 2 || got.Covered != 1 || got.Total != 2 {
		t.Fatalf("change request coverage count=%d covered=%d total=%d", *got.Count, got.Covered, got.Total)
	}
}

func TestRetroDeliveryChangeRequestsStayInTheirDeliveryWindow(t *testing.T) {
	for _, tc := range []struct {
		name           string
		review         int
		sha            bool
		multiRecipient bool
	}{{"legacy", 31, false, false}, {"exact_sha", 31, true, false}, {"exact_sha_before_delivery", 19, true, false}, {"multi_recipient", 31, true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			state, created := modelHistoryFixture(t)
			d1 := modelHistoryDelivery("t-window", strings.Repeat("a", 40), "S")
			d1["head"] = strings.Repeat("b", 40)
			d2 := modelHistoryDelivery("t-window", strings.Repeat("c", 40), "S")
			d2["head"] = strings.Repeat("d", 40)
			modelHistoryEvent(t, &state, created, "d-window-1", "alpha", "alpha-1", "handoff", 20, d1, "task:t-window")
			review1 := modelHistoryReview("t-window", "pass", 1, false)
			if tc.sha {
				review1["sha"] = strings.Repeat("a", 40)
			}
			modelHistoryEvent(t, &state, created, "r-window-1", "alpha", "alpha-lead", "review_response", tc.review, review1, "task:t-window")
			modelHistoryEvent(t, &state, created, "d-window-2", "alpha", "alpha-1", "handoff", 50, d2, "task:t-window")
			modelHistoryEvent(t, &state, created, "r-window-2", "alpha", "alpha-lead", "review_response", 61, modelHistoryReview("t-window", "pass", 1, false), "task:t-window")
			if state.Tasks == nil {
				state.Tasks = map[string]Task{}
			}
			state.Tasks["t-window"] = Task{ID: "t-window", Title: "two deliveries", Aliases: []string{"t-window"}, Fact: Item{State: StateDone, UpdatedAt: created}}
			state.Messages["models#req-window"] = Message{
				Namespace: "models", Key: "models#req-window", Root: state.BaseRoot, ID: "req-window",
				Session: "alpha", From: "alpha-1", To: []string{"alpha-lead", "beta-lead"}, Kind: "review_request",
				Thread: "review/window", Created: created.Add(10 * time.Minute).Format(time.RFC3339Nano),
				Copies:  []MessageCopy{{Session: "alpha", Agents: []string{"alpha-1", "alpha-lead", "beta-lead"}}},
				Context: map[string]any{"handoff": map[string]any{"commit": strings.Repeat("b", 40), "reviewer": "alpha-lead"}, "task_ref": "t-window"},
			}
			state.Messages["models#resp-window"] = Message{
				Namespace: "models", Key: "models#resp-window", Root: state.BaseRoot, ID: "resp-window",
				Session: "alpha", From: "alpha-lead", To: []string{"alpha-1"}, Kind: "review_response",
				Thread: "review/window", Refs: []string{"req-window"}, Created: created.Add(12 * time.Minute).Format(time.RFC3339Nano),
				Copies:  []MessageCopy{{Session: "alpha", Agents: []string{"alpha-1", "alpha-lead", "beta-lead"}}},
				Context: map[string]any{"review_verdict": map[string]any{"verdict": "changes_requested", "commit": strings.Repeat("b", 40)}},
			}
			if tc.multiRecipient {
				second := state.Messages["models#resp-window"]
				second.From, second.ID, second.Key = "beta-lead", "resp-second", "models#resp-second"
				state.Messages[second.Key] = second
			}
			until := created.Add(90 * time.Minute)
			report := state.deliveryHistory(created.Add(time.Minute), until, until)
			if len(report.Rows) != 2 {
				t.Fatalf("rows = %d, want 2", len(report.Rows))
			}
			for i, want := range []int{1, 0} {
				if got := report.Rows[i].ChangesRequested; got == nil || *got != want {
					t.Fatalf("delivery %d changes_requested = %v, want %d", i+1, got, want)
				}
			}
			if got := report.ChangeRequests.Count; got == nil || *got != 1 {
				t.Fatalf("report changes_requested = %v, want 1", got)
			}
			windowed := state.deliveryHistory(created.Add(40*time.Minute), until, until)
			if len(windowed.Rows) != 1 {
				t.Fatalf("windowed rows = %d, want 1", len(windowed.Rows))
			}
			if got := windowed.Rows[0].ChangesRequested; got == nil || *got != 0 {
				t.Fatalf("windowed delivery 2 changes_requested = %v, want 0", got)
			}
			if got := windowed.ChangeRequests.Count; got == nil || *got != 0 {
				t.Fatalf("windowed report changes_requested = %v, want 0", got)
			}
			historical := state.deliveryHistory(created.Add(time.Minute), created.Add(40*time.Minute), until)
			if len(historical.Rows) != 1 {
				t.Fatalf("historical rows = %d, want 1", len(historical.Rows))
			}
			if got := historical.Rows[0].ChangesRequested; got == nil || *got != 1 {
				t.Fatalf("historical delivery 1 changes_requested = %v, want 1", got)
			}
			if got := historical.ChangeRequests.Count; got == nil || *got != 1 {
				t.Fatalf("historical report changes_requested = %v, want 1", got)
			}
		})
	}
}

func TestRetroDeliveryRejectsWrongTaskNamespaceAndAmbiguousReviews(t *testing.T) {
	state, created := modelHistoryFixture(t)
	sha := strings.Repeat("a", 40)
	modelHistoryEvent(t, &state, created, "d-scope", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-scope", sha, "S"), "task:t-scope")
	modelHistoryEvent(t, &state, created, "r-other-task", "alpha", "alpha-lead", "review_response", 31, modelHistoryReview("t-other", "pass", 1, false), "task:t-other")
	modelHistoryEvent(t, &state, created, "r-other-namespace", "alpha", "alpha-lead", "review_response", 32, modelHistoryReview("t-scope", "pass", 1, false), "task:t-scope")
	message := state.Messages[state.BaseRoot+"#r-other-namespace"]
	message.Namespace = "another-native-root"
	state.Messages[message.Key] = message
	modelHistoryEvent(t, &state, created, "d-ambiguous", "alpha", "alpha-1", "handoff", 40, modelHistoryDelivery("t-ambiguous", sha, "S"), "task:t-ambiguous")
	modelHistoryEvent(t, &state, created, "r-ambiguous-pass", "alpha", "alpha-lead", "review_response", 41, modelHistoryReview("t-ambiguous", "pass", 1, false), "task:t-ambiguous")
	modelHistoryEvent(t, &state, created, "r-ambiguous-fix", "alpha", "alpha-lead", "review_response", 42, modelHistoryReview("t-ambiguous", "fix", 1, false), "task:t-ambiguous")
	modelHistoryEvent(t, &state, created, "d-no-label", "alpha", "alpha-1", "handoff", 50, modelHistoryDelivery("t-no-label", sha, "S"))
	modelHistoryEvent(t, &state, created, "r-no-label", "alpha", "alpha-lead", "review_response", 51, modelHistoryReview("t-no-label", "pass", 1, false))
	modelHistoryEvent(t, &state, created, "d-no-verdict", "alpha", "alpha-1", "handoff", 60, modelHistoryDelivery("t-no-verdict", sha, "S"), "task:t-no-verdict")
	modelHistoryEvent(t, &state, created, "r-no-verdict", "alpha", "alpha-lead", "review_response", 61, map[string]any{"event": "reviewed", "task": "t-no-verdict", "round": 1, "false_done": false, "findings": []any{}}, "task:t-no-verdict")
	until := created.Add(90 * time.Minute)
	report := state.deliveryHistory(created.Add(10*time.Minute), until, until)
	if len(report.Rows) != 4 {
		t.Fatalf("rows = %d, want four valid delivery facts", len(report.Rows))
	}
	for _, test := range []struct{ id, reason string }{
		{"d-scope", "not_reviewed"}, {"d-ambiguous", "ambiguous_review"},
		{"d-no-label", "task_link_unavailable"}, {"d-no-verdict", "not_reviewed"},
	} {
		row := retroDeliveryRow(t, report, test.id)
		if row.Review != nil || !slices.Contains(row.Reasons, test.reason) {
			t.Errorf("%s review/reasons = %+v/%v, want null/%s", test.id, row.Review, row.Reasons, test.reason)
		}
	}
	if report.HistoryCovered || report.HistoryReason != "invalid_event" {
		t.Fatalf("missing verdict did not remain an invalid event: %+v", report)
	}
	if len(report.Seats) != 1 || report.Seats[0].Reviews.Reasons["not_reviewed"] != 2 || report.Seats[0].Reviews.Reasons["ambiguous_review"] != 1 || report.Seats[0].Reviews.Reasons["task_link_unavailable"] != 1 {
		t.Fatalf("review reason coverage = %+v", report.Seats)
	}
	if report.Seats[0].HistoryReason != "invalid_event" || report.Seats[0].CI.Reasons["repo_not_tracked"] != 4 {
		t.Fatalf("seat history/CI reason coverage = %+v", report.Seats[0])
	}
}

func TestRetroDeliveryCanonicalizesRepositoryCase(t *testing.T) {
	state, created := modelHistoryFixture(t)
	sha := strings.Repeat("a", 40)
	modelHistoryEvent(t, &state, created, "d-case", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-case", sha, "S"), "task:t-case")
	alpha := state.ModelAt(usage.RosterKey{Session: "alpha", Handle: "alpha-1"}, created.Add(30*time.Minute))
	state.Input.Results = append(state.Input.Results, NamedResult{Name: "github", Result: Result{
		Status: StatusOK, RepositoryRoots: map[string]string{*alpha.Repo: "Octo-Org/Demo"},
		CommitChecks: []CommitChecks{{Repository: "octo-org/demo", SHA: sha, Verdict: "SUCCESS", Runs: []CheckRun{{ID: 1, Name: "test", Conclusion: "SUCCESS"}}}},
	}})
	until := created.Add(90 * time.Minute)
	row := retroDeliveryRow(t, state.deliveryHistory(created.Add(10*time.Minute), until, until), "d-case")
	if row.CI == nil || row.Repository == nil || *row.Repository != "octo-org/demo" {
		t.Fatalf("mixed-case repository did not join canonical CI: %+v", row)
	}
}

func TestRetroDeliverySeatsIncludeSession(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "d-session-a", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-session-a", strings.Repeat("a", 40), "S"), "task:t-session-a")
	modelHistoryEvent(t, &state, created, "d-session-b", "beta", "alpha-1", "handoff", 31, modelHistoryDelivery("t-session-b", strings.Repeat("b", 40), "S"), "task:t-session-b")
	until := created.Add(90 * time.Minute)
	report := state.deliveryHistory(created.Add(10*time.Minute), until, until)
	if len(report.Seats) != 2 || report.Seats[0].Session != "alpha" || report.Seats[1].Session != "beta" {
		t.Fatalf("same handle in two sessions merged: %+v", report.Seats)
	}
	if report.Rows[0].Session != "alpha" || report.Rows[1].Session != "beta" {
		t.Fatalf("delivery rows lost session identity: %+v", report.Rows)
	}
}

func TestRetroDeliveryPreservesMissingCIEvidence(t *testing.T) {
	state, created := modelHistoryFixture(t)
	shas := []string{strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40), strings.Repeat("e", 40), strings.Repeat("f", 40)}
	missingSHA := modelHistoryDelivery("t-missing-sha", "short", "S")
	modelHistoryEvent(t, &state, created, "d-missing-sha", "alpha", "alpha-1", "handoff", 30, missingSHA, "task:t-missing-sha")
	modelHistoryEvent(t, &state, created, "r-missing-sha", "alpha", "alpha-lead", "review_response", 31, modelHistoryReview("t-missing-sha", "pass", 1, false), "task:t-missing-sha")
	for i, name := range []string{"wrong-sha", "no-checks", "truncated", "legacy"} {
		modelHistoryEvent(t, &state, created, "d-"+name, "alpha", "alpha-1", "handoff", 32+i*2, modelHistoryDelivery("t-"+name, shas[i], "S"), "task:t-"+name)
	}
	modelHistoryEvent(t, &state, created, "d-untracked", "beta", "beta-1", "handoff", 50, modelHistoryDelivery("t-untracked", shas[4], "S"), "task:t-untracked")
	retroDeliveryAddGitHub(t, &state, created, []CommitChecks{
		{Repository: "octo-org/another", SHA: shas[0], Verdict: "SUCCESS", Runs: []CheckRun{{ID: 1, Name: "test", Conclusion: "SUCCESS"}}},
		{Repository: "octo-org/demo", SHA: shas[1], Runs: []CheckRun{}},
		{Repository: "octo-org/demo", SHA: shas[2], Verdict: "PENDING", Truncated: true, Runs: []CheckRun{}},
		{Repository: "octo-org/demo", SHA: shas[3], Verdict: "SUCCESS", Runs: []CheckRun{{Context: "build", Conclusion: "SUCCESS", CreatedAt: created}}},
	})
	until := created.Add(90 * time.Minute)
	report := state.deliveryHistory(created.Add(10*time.Minute), until, until)
	if len(report.Rows) != 6 {
		t.Fatalf("rows = %d, want six including the invalid-SHA delivery", len(report.Rows))
	}
	missing := retroDeliveryRow(t, report, "d-missing-sha")
	if missing.SHA != nil || missing.CI != nil || !slices.Contains(missing.Reasons, "sha_unavailable") || missing.Review == nil {
		t.Fatalf("missing-SHA row = %+v", missing)
	}
	data, err := json.Marshal(missing)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte(`"sha":null`)) || !bytes.Contains(data, []byte(`"ci":null`)) {
		t.Fatalf("missing evidence is not explicit JSON null: %s", data)
	}
	for _, test := range []struct{ id, reason string }{
		{"d-wrong-sha", "sha_not_observed"}, {"d-no-checks", "no_checks"},
		{"d-truncated", "checks_truncated"}, {"d-untracked", "repo_not_tracked"},
	} {
		row := retroDeliveryRow(t, report, test.id)
		if row.CI != nil || !slices.Contains(row.Reasons, test.reason) {
			t.Errorf("%s CI/reasons = %+v/%v, want null/%s", test.id, row.CI, row.Reasons, test.reason)
		}
	}
	legacy := retroDeliveryRow(t, report, "d-legacy")
	if legacy.CI == nil || legacy.CI.Verdict != "SUCCESS" || legacy.CI.Retries != nil || !slices.Contains(legacy.Reasons, "check_run_id_unavailable") {
		t.Fatalf("legacy status context = %+v, reasons %v", legacy.CI, legacy.Reasons)
	}
}

func TestRetroDeliveryClosedCohortRetainsLaterEvidence(t *testing.T) {
	state, created := modelHistoryFixture(t)
	sha := strings.Repeat("a", 40)
	modelHistoryEvent(t, &state, created, "d-cohort", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-cohort", sha, "S"), "task:t-cohort")
	modelHistoryEvent(t, &state, created, "r-cohort-later", "alpha", "alpha-lead", "review_response", 50, modelHistoryReview("t-cohort", "pass", 1, false), "task:t-cohort")
	modelHistoryEvent(t, &state, created, "d-next-cohort", "alpha", "alpha-1", "handoff", 60, modelHistoryDelivery("t-next-cohort", sha, "S"), "task:t-next-cohort")
	retroDeliveryAddGitHub(t, &state, created, []CommitChecks{{Repository: "octo-org/demo", SHA: sha, Verdict: "SUCCESS", Runs: []CheckRun{{ID: 1, Name: "test", Conclusion: "SUCCESS", StartedAt: created.Add(45 * time.Minute)}}}})
	report := state.deliveryHistory(created.Add(10*time.Minute), created.Add(40*time.Minute), created.Add(90*time.Minute))
	if len(report.Rows) != 1 {
		t.Fatalf("closed cohort has %d rows, want one", len(report.Rows))
	}
	row := retroDeliveryRow(t, report, "d-cohort")
	if row.CI == nil || row.CI.Verdict != "SUCCESS" || row.Review == nil || !row.Review.ReviewedAt.Equal(created.Add(50*time.Minute)) {
		t.Fatalf("later evidence was detached from cohort: %+v", row)
	}
}

func TestRetroDeliveryReviewMustPostdateDelivery(t *testing.T) {
	state, created := modelHistoryFixture(t)
	sha := strings.Repeat("a", 40)
	modelHistoryEvent(t, &state, created, "d-same-time", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-same-time", sha, "S"), "task:t-same-time")
	modelHistoryEvent(t, &state, created, "r-same-time", "alpha", "alpha-lead", "review_response", 30, modelHistoryReview("t-same-time", "pass", 1, false), "task:t-same-time")
	until := created.Add(90 * time.Minute)
	report := state.deliveryHistory(created.Add(10*time.Minute), until, until)
	if row := retroDeliveryRow(t, report, "d-same-time"); row.Review != nil {
		t.Fatalf("same-instant review joined its delivery: %+v", row.Review)
	}
}

func TestRetroDeliveryRefusesAmbiguousSameTimeDeliveries(t *testing.T) {
	state, created := modelHistoryFixture(t)
	shaA, shaB := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for _, claim := range []struct{ id, sha string }{{"d-claim-a", shaA}, {"d-claim-b", shaB}} {
		modelHistoryEvent(t, &state, created, claim.id, "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-claim", claim.sha, "S"), "task:t-claim")
	}
	modelHistoryEvent(t, &state, created, "r-claim", "alpha", "alpha-lead", "review_response", 31, modelHistoryReview("t-claim", "pass", 1, false), "task:t-claim")
	retroDeliveryAddGitHub(t, &state, created, []CommitChecks{
		{Repository: "octo-org/demo", SHA: shaA, Verdict: "SUCCESS", Runs: []CheckRun{{ID: 1, Name: "test", Conclusion: "SUCCESS"}}},
		{Repository: "octo-org/demo", SHA: shaB, Verdict: "SUCCESS", Runs: []CheckRun{{ID: 2, Name: "test", Conclusion: "SUCCESS"}}},
	})
	until := created.Add(90 * time.Minute)
	report := state.deliveryHistory(created.Add(10*time.Minute), until, until)
	if len(report.Rows) != 2 {
		t.Fatalf("same-time claims produced %d rows, want two", len(report.Rows))
	}
	for _, id := range []string{"d-claim-a", "d-claim-b"} {
		row := retroDeliveryRow(t, report, id)
		if row.CI == nil || row.Review != nil || !slices.Contains(row.Reasons, "ambiguous_delivery") {
			t.Errorf("%s CI/review/reasons = %+v/%+v/%v", id, row.CI, row.Review, row.Reasons)
		}
	}
	if len(report.Seats) != 1 || report.Seats[0].Reviews.Matched != 0 || report.Seats[0].Reviews.Total != 2 || report.Seats[0].Reviews.Reasons["ambiguous_delivery"] != 2 {
		t.Fatalf("ambiguous review coverage = %+v", report.Seats)
	}
}

func TestRetroDeliveryMarksTruncatedHistory(t *testing.T) {
	state, created, complete := retroDeliveryFixture(t)
	if !complete.HistoryCovered {
		t.Fatal("fixture history is unexpectedly incomplete")
	}
	state.HistoryBaseline = created.Add(45 * time.Minute)
	until := created.Add(90 * time.Minute)
	report := state.deliveryHistory(created.Add(10*time.Minute), until, until)
	if report.HistoryCovered || report.HistoryReason != "history_incomplete" || len(report.Rows) != 4 {
		t.Fatalf("truncated history report = %+v", report)
	}
	for _, seat := range report.Seats {
		if seat.HistoryReason != "history_incomplete" || seat.CI.Reasons == nil || seat.Reviews.Reasons == nil {
			t.Errorf("seat hides truncated history: %+v", seat)
		}
	}
	if len(report.Seats) == 2 && report.Seats[1].CI.Reasons["repo_not_tracked"] != 1 {
		t.Fatalf("seat CI reason counts = %+v", report.Seats[1])
	}
}

func TestRetroDeliveryStaleCacheHitAndMiss(t *testing.T) {
	state, created := modelHistoryFixture(t)
	cachedSHA, newSHA := strings.Repeat("e", 40), strings.Repeat("a", 40)
	modelHistoryEvent(t, &state, created, "d-cached", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-cached", cachedSHA, "S"), "task:t-cached")
	modelHistoryEvent(t, &state, created, "d-new-sha", "alpha", "alpha-1", "handoff", 31, modelHistoryDelivery("t-new-sha", newSHA, "S"), "task:t-new-sha")
	alpha := state.ModelAt(usage.RosterKey{Session: "alpha", Handle: "alpha-1"}, created.Add(30*time.Minute))
	state.Input.Results = append(state.Input.Results, NamedResult{Name: "github", Result: Result{
		Status: StatusDegraded, ReadFailed: true, RepositoryRoots: map[string]string{*alpha.Repo: "octo-org/demo"},
		CommitChecks: []CommitChecks{{Repository: "octo-org/demo", SHA: cachedSHA, Verdict: "SUCCESS", Runs: []CheckRun{{ID: 1, Name: "test", Conclusion: "SUCCESS"}}}},
	}})
	until := created.Add(90 * time.Minute)
	report := state.deliveryHistory(created.Add(10*time.Minute), until, until)
	cached := retroDeliveryRow(t, report, "d-cached")
	if cached.CI == nil || cached.CI.Verdict != "SUCCESS" || !slices.Contains(cached.Reasons, "ci_stale") {
		t.Fatalf("cached CI lacks stale evidence: %+v", cached)
	}
	missing := retroDeliveryRow(t, report, "d-new-sha")
	if missing.CI != nil || !slices.Contains(missing.Reasons, "ci_unavailable") {
		t.Fatalf("new SHA used stale cache as a current observation: %+v", missing)
	}
	if len(report.Seats) != 1 || report.Seats[0].CI.Matched != 1 || report.Seats[0].CI.Total != 2 || report.Seats[0].CI.Reasons["ci_stale"] != 1 || report.Seats[0].CI.Reasons["ci_unavailable"] != 1 {
		t.Fatalf("stale CI seat coverage = %+v", report.Seats)
	}
}

func TestRetroDeliveryReportsUnavailableCIRead(t *testing.T) {
	state, created := modelHistoryFixture(t)
	sha := strings.Repeat("a", 40)
	modelHistoryEvent(t, &state, created, "d-ci-gap", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-ci-gap", sha, "S"), "task:t-ci-gap")
	alpha := state.ModelAt(usage.RosterKey{Session: "alpha", Handle: "alpha-1"}, created.Add(30*time.Minute))
	state.Input.Results = append(state.Input.Results, NamedResult{Name: "github", Result: Result{
		Status: StatusDegraded, ReadFailed: true, RepositoryRoots: map[string]string{*alpha.Repo: "octo-org/demo"},
	}})
	until := created.Add(90 * time.Minute)
	report := state.deliveryHistory(created.Add(10*time.Minute), until, until)
	row := retroDeliveryRow(t, report, "d-ci-gap")
	if row.CI != nil || !slices.Contains(row.Reasons, "ci_unavailable") {
		t.Fatalf("failed CI read = %+v", row)
	}
}
