package board

import (
	"encoding/json"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/team"
)

func modelHistoryFixture(t *testing.T) (Snapshot, time.Time) {
	t.Helper()
	state, created := modelAttributionFixture(t, nil, time.Time{})
	state.labelKey = testLabelKey
	repo := filepath.Join(filepath.Dir(state.BaseRoot), "beta-repo")
	record := team.Record{
		Schema: 1, Name: "beta", Repo: repo, Session: "beta", State: "open",
		SubjectDigest: "sha256:" + strings.Repeat("b", 64),
		Lead:          team.Seat{Handle: "beta-lead", Program: "native-harness", Model: "lead-model-b", Worktree: repo},
		Coders:        []team.Seat{{Handle: "beta-1", Program: "native-harness", Model: "model-b", Worktree: repo}},
		CreatedUTC:    created.Format(time.RFC3339),
	}
	if err := team.EnsureRecord(state.BaseRoot, record); err != nil {
		t.Fatal(err)
	}
	state.Input.Results[0].Result.Roster = append(state.Input.Results[0].Result.Roster,
		RosterEntry{Session: "beta", Handle: "beta-1", StartedAt: created},
		RosterEntry{Session: "beta", Handle: "beta-lead", StartedAt: created})
	state.Input.Results[0].Result.AMQ.Conversations = append(state.Input.Results[0].Result.AMQ.Conversations,
		Conversation{Session: "beta", Handle: "beta-1", Provider: "native-harness", ID: "native-beta", State: "ready"})
	state.Input.Results = append(state.Input.Results, NamedResult{Name: "amq-history", Result: Result{Status: StatusOK}})
	state.HistoryBaseline = created
	state.Messages = map[string]Message{}
	state.ModelUses = usage.ModelUses{"alpha/alpha-1": {{
		Harness: "native-harness", ConversationID: "native-1", Model: "model-a", From: created.Add(2 * time.Minute), To: created.Add(time.Hour), Uses: 1,
	}}}
	return state, created
}

func modelHistoryEvent(t *testing.T, state *Snapshot, created time.Time, id, session, from, kind string, minute int, context map[string]any, labels ...string) {
	t.Helper()
	if context["event"] == "delivered" {
		if _, explicit := context["seat"]; !explicit {
			typed := make(map[string]any, len(context)+1)
			for key, value := range context {
				typed[key] = value
			}
			typed["seat"] = from
			context = typed
		}
	}
	key := state.BaseRoot + "#" + id
	if _, exists := state.Messages[key]; exists {
		t.Fatalf("duplicate fixture key %q", key)
	}
	state.Messages[key] = Message{
		Namespace: "models", Key: key, Root: state.BaseRoot, ID: id,
		Session: session, From: from, Kind: kind, Created: created.Add(time.Duration(minute) * time.Minute).Format(time.RFC3339Nano),
		Labels: labels, Context: context, EvidenceHash: id, Body: "unstructured-review-text",
	}
}

func modelHistoryDelivery(task, sha, size string) map[string]any {
	return map[string]any{"event": "delivered", "task": task, "sha": sha, "size": size}
}

func modelHistoryReview(task, verdict string, round int, falseDone bool, tags ...map[string]any) map[string]any {
	findings := make([]any, len(tags))
	for i, tag := range tags {
		findings[i] = tag
	}
	return map[string]any{"event": "reviewed", "task": task, "verdict": verdict, "round": round,
		"false_done": falseDone, "findings": findings}
}

func modelHistoryTag(miss, severity string, inBrief bool) map[string]any {
	return map[string]any{"miss": miss, "sev": severity, "in_brief": inBrief}
}

func populatedModelHistory(t *testing.T) (Snapshot, time.Time, ModelHistory) {
	t.Helper()
	state, created := modelHistoryFixture(t)
	shaA, shaB, shaA2, shaC := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	modelHistoryEvent(t, &state, created, "d-alpha", "alpha", "alpha-1", "handoff", 30,
		modelHistoryDelivery("t-alpha", shaA, "S"), "task:t-alpha")
	modelHistoryEvent(t, &state, created, "r-alpha", "alpha", "alpha-lead", "review_response", 31,
		modelHistoryReview("t-alpha", "fix", 1, false, modelHistoryTag("X1", "high", true)), "task:t-alpha")
	modelHistoryEvent(t, &state, created, "r-alpha-copy", "alpha", "alpha-lead", "review_response", 32,
		modelHistoryReview("t-alpha", "fix", 1, false, modelHistoryTag("X1", "med", false)), "task:t-alpha")
	modelHistoryEvent(t, &state, created, "d-beta", "alpha", "alpha-1", "handoff", 34,
		modelHistoryDelivery("t-beta", shaB, "M"), "task:t-beta")
	modelHistoryEvent(t, &state, created, "r-beta", "alpha", "alpha-lead", "review_response", 35,
		modelHistoryReview("t-beta", "pass", 1, false), "task:t-beta")
	modelHistoryEvent(t, &state, created, "a-beta", "alpha", "auditor", "answer", 36,
		map[string]any{"event": "audited", "task": "t-beta", "sha": shaB})
	fixed := modelHistoryDelivery("t-alpha", shaA2, "M")
	fixed["fix-of"] = "t-alpha"
	modelHistoryEvent(t, &state, created, "d-alpha-fix", "alpha", "alpha-1", "handoff", 40, fixed, "task:t-alpha")
	modelHistoryEvent(t, &state, created, "r-alpha-final", "alpha", "alpha-lead", "review_response", 41,
		modelHistoryReview("t-alpha", "pass", 1, true), "task:t-alpha")
	modelHistoryEvent(t, &state, created, "d-gamma", "beta", "beta-1", "handoff", 50,
		modelHistoryDelivery("t-gamma", shaC, "L"), "task:t-gamma")
	modelHistoryEvent(t, &state, created, "r-gamma", "beta", "beta-lead", "review_response", 51,
		modelHistoryReview("t-gamma", "pass", 1, false, modelHistoryTag("X2", "low", false)), "task:t-gamma")
	modelHistoryEvent(t, &state, created, "unmatched", "alpha", "alpha-lead", "question", 60,
		nil, "task:t-unassigned")
	// The same immutable message can be seen under more than one queue copy.
	original := state.Messages[state.BaseRoot+"#d-alpha"]
	original.Key = state.BaseRoot + "#alternate/d-alpha"
	state.Messages[original.Key] = original
	history, err := state.ModelHistory(created.Add(10*time.Minute), created.Add(90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	return state, created, history
}

func modelHistoryTasksByID(tasks []ModelTask) map[string]ModelTask {
	out := map[string]ModelTask{}
	for _, task := range tasks {
		out[task.Task] = task
	}
	return out
}

func TestModelHistoryNotesUntaggedReviews(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "tagged-delivery", "alpha", "alpha-1", "handoff", 1,
		modelHistoryDelivery("tagged-task", strings.Repeat("a", 40), "S"), "task:tagged-task")
	modelHistoryEvent(t, &state, created, "tagged-review", "alpha", "alpha-lead", "review_response", 2,
		modelHistoryReview("tagged-task", "pass", 1, false), "task:tagged-task")
	modelHistoryEvent(t, &state, created, "untagged-delivery", "alpha", "alpha-1", "handoff", 3,
		modelHistoryDelivery("untagged-task", strings.Repeat("b", 40), "S"), "task:untagged-task")
	modelHistoryEvent(t, &state, created, "untagged-review", "alpha", "alpha-lead", "review_response", 4,
		modelHistoryReview("untagged-task", "pass", 1, false))
	history, err := state.ModelHistory(created, created.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	notes := strings.Join(history.Report.Notes, "\n")
	if !strings.Contains(notes, "untagged_review=1: 1 review response: missing task:<id> metadata") {
		t.Fatalf("model notes = %q", notes)
	}
}

func TestModelHistoryCollectsTypedTasksReviewersAndRates(t *testing.T) {
	state, created, history := populatedModelHistory(t)
	if !history.Report.Window.Covered || history.InvalidEvents != 0 || len(history.Issues) != 0 {
		t.Fatalf("history coverage = %+v, issues = %#v", history.Report.Window, history.Issues)
	}
	if math.Abs(history.Report.UnmatchedRate-1.0/11.0) > 1e-12 {
		t.Fatalf("unmatched rate = %g", history.Report.UnmatchedRate)
	}
	if len(history.Tasks) != 3 || len(history.Findings) != 3 {
		t.Fatalf("tasks = %d, findings = %d", len(history.Tasks), len(history.Findings))
	}
	tasks := modelHistoryTasksByID(history.Tasks)
	alpha := tasks["t-alpha"]
	if alpha.Model != "model-a" || alpha.ModelStatus != ModelConfirmed || alpha.Seat != "alpha-1" || alpha.Team != "alpha" ||
		alpha.DeliveredAt == nil || !alpha.DeliveredAt.Equal(created.Add(30*time.Minute)) || alpha.SHA == nil || *alpha.SHA != strings.Repeat("a", 40) ||
		alpha.FirstVerdict == nil || *alpha.FirstVerdict != "fix" || alpha.FinalVerdict == nil || *alpha.FinalVerdict != "pass" || alpha.Rounds != 2 ||
		alpha.SettledAt == nil || !alpha.SettledAt.Equal(created.Add(41*time.Minute)) ||
		alpha.Escaped == nil || !*alpha.Escaped || !alpha.FalseDone || alpha.Audited || alpha.Size == nil || *alpha.Size != "S" || alpha.Repo == nil || alpha.RepoLabel != "repo" {
		t.Fatalf("alpha task = %#v", alpha)
	}
	if beta := tasks["t-beta"]; !beta.Audited || beta.Escaped == nil || *beta.Escaped || beta.Cost.USD != nil || beta.Cost.Status != "unavailable" {
		t.Fatalf("beta audit/escape/cost = %#v", beta)
	}
	gamma := tasks["t-gamma"]
	if gamma.Model != "model-b" || gamma.ModelStatus != ModelDeclaredUnconfirmed || gamma.Team != "beta" {
		t.Fatalf("gamma attribution = %#v", gamma)
	}
	for _, finding := range history.Findings {
		task := tasks[finding.Task]
		if finding.Model != task.Model || finding.ModelStatus != task.ModelStatus {
			t.Fatalf("finding %s borrowed worker attribution: %#v", finding.MsgID, finding)
		}
		if finding.Task == "t-gamma" && (finding.LeadModel != "lead-model-b" || finding.LeadModelStatus != ModelDeclaredUnconfirmed) {
			t.Fatalf("reviewer attribution = %#v", finding)
		}
	}
	if len(history.Report.Models) != 2 {
		t.Fatalf("model rows = %#v", history.Report.Models)
	}
	alphaRow := history.Report.Models[0]
	if alphaRow.Model != "model-a" || alphaRow.Tasks != (ModelTaskCounts{Delivered: 2, PassFirst: 1, Fix: 1, Escapes: 1, FalseDone: 1}) ||
		alphaRow.ConfirmedN == nil || *alphaRow.ConfirmedN != 2 || alphaRow.DeclaredUnconfirmedN == nil || *alphaRow.DeclaredUnconfirmedN != 0 ||
		alphaRow.Rates.FirstPass == nil || *alphaRow.Rates.FirstPass != 0.5 || alphaRow.Rates.ReworkRoundsMean == nil || *alphaRow.Rates.ReworkRoundsMean != 1.5 ||
		alphaRow.Rates.Escape == nil || *alphaRow.Rates.Escape != 0.5 || alphaRow.CostPerAccepted.Status != "unavailable" || alphaRow.CostPerAccepted.USD != nil {
		t.Fatalf("alpha model metrics = %#v", alphaRow)
	}
	if len(alphaRow.Tagged) != 1 || alphaRow.Tagged[0].Miss != "X1" || alphaRow.Tagged[0].Count != 1 || len(alphaRow.Tagged[0].Examples) != 1 {
		t.Fatalf("deduplicated tagged findings = %#v", alphaRow.Tagged)
	}
	example := alphaRow.Tagged[0].Examples[0]
	if example.MsgID != "r-alpha" || example.LeadVerdict != "fix" || example.Severity != "high" || !example.InBrief || example.Repo == nil || *example.Repo != "repo" {
		t.Fatalf("miss example = %#v", example)
	}
	betaRow := history.Report.Models[1]
	if betaRow.Model != "model-b" || betaRow.ConfirmedN == nil || *betaRow.ConfirmedN != 0 || betaRow.DeclaredUnconfirmedN == nil || *betaRow.DeclaredUnconfirmedN != 1 ||
		betaRow.Tasks.Delivered != 1 || betaRow.Tasks.PassFirst != 1 || len(betaRow.Tagged) != 1 || betaRow.Tagged[0].Examples[0].LeadVerdict != "pass" {
		t.Fatalf("beta metrics = %#v", betaRow)
	}
	data, err := json.Marshal(history.Report)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "unstructured-review-text") || strings.Contains(string(data), state.BaseRoot) {
		t.Fatalf("report leaked prose or a repository path: %s", data)
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatal(err)
	}
	for key := range envelope {
		switch key {
		case "schema", "generated", "window", "unmatched_rate", "models":
		default:
			t.Errorf("unexpected model report field %q", key)
		}
	}
}

func TestModelHistoryWindowIsHalfOpenAndKeepsOlderTaskIdentity(t *testing.T) {
	state, created, _ := populatedModelHistory(t)
	history, err := state.ModelHistory(created.Add(35*time.Minute), created.Add(41*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(history.Report.Models) != 0 || len(history.Tasks) != 2 {
		t.Fatalf("window borrowed an earlier delivery: rows=%#v tasks=%#v", history.Report.Models, history.Tasks)
	}
	alpha := modelHistoryTasksByID(history.Tasks)["t-alpha"]
	if alpha.DeliveredAt == nil || !alpha.DeliveredAt.Equal(created.Add(30*time.Minute)) || alpha.Rounds != 1 {
		t.Fatalf("fixed delivery replaced the original event: %#v", alpha)
	}
	if len(history.Findings) != 2 {
		t.Fatalf("window included a verdict at its exclusive end: %#v", history.Findings)
	}
	if beta := modelHistoryTasksByID(history.Tasks)["t-beta"]; !beta.Audited {
		t.Fatalf("window audit flag was not retained: %#v", beta)
	}
	before, err := state.ModelHistory(created.Add(-24*time.Hour), created.Add(90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if before.Report.Window.Covered || before.Report.Window.UnknownCode != "history_incomplete" {
		t.Fatalf("partial history was marked complete: %+v", before.Report.Window)
	}
	if beta := modelHistoryTasksByID(before.Tasks)["t-beta"]; beta.Escaped != nil {
		t.Fatalf("missing escape evidence became false: %#v", beta.Escaped)
	}
}

func TestModelHistoryLeavesMissingDeliveryAndBadTypedMetadataUnknown(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "r-alone", "alpha", "alpha-lead", "review_response", 10,
		modelHistoryReview("t-unseen", "pass", 1, false, modelHistoryTag("X8", "low", false)))
	modelHistoryEvent(t, &state, created, "bad-delivery", "alpha", "alpha-1", "handoff", 20,
		map[string]any{"event": "delivered", "task": "t-bad", "sha": "head1"})
	history, err := state.ModelHistory(created, created.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if history.Report.Window.Covered || history.Report.Window.UnknownCode != "invalid_event" || history.InvalidEvents != 1 || len(history.Issues) != 1 ||
		!strings.Contains(history.Issues[0], "bad-delivery") {
		t.Fatalf("invalid history was hidden: %+v, %#v", history.Report.Window, history)
	}
	tasks := modelHistoryTasksByID(history.Tasks)
	if _, found := tasks["t-bad"]; found {
		t.Fatal("invalid delivery created task evidence")
	}
	unseen := tasks["t-unseen"]
	if unseen.DeliveredAt != nil || unseen.ModelStatus != ModelUnknown || unseen.ModelReason != "review_before_delivery" || unseen.FirstVerdict != nil {
		t.Fatalf("review without a delivery borrowed a delivery or model: %#v", unseen)
	}
	if len(history.Findings) != 1 || history.Findings[0].Model != unseen.Model || history.Findings[0].ModelStatus != unseen.ModelStatus {
		t.Fatalf("orphan finding and task have inconsistent attribution: %#v", history.Findings)
	}
	if history.Findings[0].LeadModel != "lead-model" || history.Findings[0].LeadModelStatus != ModelDeclaredUnconfirmed || history.Report.UnmatchedRate != 0.5 {
		t.Fatalf("reviewer or unmatched evidence = %#v", history)
	}
	if len(history.Report.Models) != 0 {
		t.Fatalf("unattributed delivery entered model metrics: %#v", history.Report.Models)
	}
}

func TestModelHistoryCountsTakeoverCycle(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "d-takeover", "alpha", "alpha-1", "handoff", 10,
		modelHistoryDelivery("t-takeover", strings.Repeat("e", 40), "S"))
	modelHistoryEvent(t, &state, created, "r-takeover", "alpha", "alpha-lead", "review_response", 11,
		modelHistoryReview("t-takeover", "takeover", 1, false))
	history, err := state.ModelHistory(created, created.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(history.Report.Models) != 1 || history.Report.Models[0].Tasks.Takeover != 1 ||
		history.Report.Models[0].Rates.Takeover == nil || *history.Report.Models[0].Rates.Takeover != 1 {
		t.Fatalf("takeover cycle not counted: %#v", history.Report.Models)
	}
}

func TestModelHistoryJSONHasSnakeCaseFields(t *testing.T) {
	encoded, err := json.Marshal(ModelHistory{})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 3 {
		t.Fatalf("history JSON fields = %v", fields)
	}
	for _, name := range []string{"report", "tasks", "findings"} {
		if _, present := fields[name]; !present {
			t.Errorf("history JSON lacks %q", name)
		}
	}
}

func TestModelHistoryRejectsInvalidWindow(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	if _, err := (Snapshot{}).ModelHistory(now, now); err == nil {
		t.Fatal("zero-length model history window was accepted")
	}
}
