package board

import (
	"encoding/json"
	"fmt"
	"html/template"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func decisionViewMessage(id string, at time.Time, door string) Message {
	m := recordEnvelope(requestMessage(id, format.KindDecision, "work", "lead", nil, "s1", at))
	m.Context = map[string]any{"decision": map[string]any{
		"options": []any{map[string]any{"label": "Decision " + id}, map[string]any{"label": "Other choice"}},
		"decided": "Decision " + id,
		"door":    door,
	}}
	return m
}

func TestDecisionsExcludeStandingOrdersAndWithdrawals(t *testing.T) {
	order := requestMessage("order", format.KindDecision, "standing-orders", reservedHuman, []string{"lead"}, "", requestNow)
	order.Labels = []string{StandingOrderLabel}
	withdrawal := requestMessage("withdrawal", format.KindDecision, "standing-orders", reservedHuman, []string{"lead"}, "", requestNow.Add(time.Minute), "order")
	withdrawal.Labels = []string{WithdrawOrderLabel}
	reply := requestMessage("ack", format.KindDecision, "standing-orders", "lead", nil, "s1", requestNow.Add(2*time.Minute), "order")
	var model Model
	if err := requestSnapshot(order, withdrawal, reply).FillDecisions(&model); err != nil {
		t.Fatal(err)
	}
	if model.Decisions.Total != 0 || len(model.Decisions.Records) != 0 {
		t.Fatalf("orders leaked into decision history: %+v", model.Decisions)
	}
}

func TestDecisionsClassifyOwnerResponsesAndRecords(t *testing.T) {
	twoWay := decisionViewMessage("two", requestNow.Add(-time.Hour), format.DoorTwoWay)
	byOwner := decisionViewMessage("by-owner", requestNow.Add(-90*time.Minute), format.DoorTwoWay)
	byOwner.From = reservedHuman
	answered := decisionViewMessage("answered", requestNow.Add(-3*time.Hour), format.DoorTwoWay)
	overruled := decisionViewMessage("overruled", requestNow.Add(-4*time.Hour), format.DoorTwoWay)
	old := decisionViewMessage("old", requestNow.Add(-48*time.Hour), format.DoorTwoWay)
	plain := recordEnvelope(requestMessage("plain", format.KindDecision, "work", "lead", nil, "s1", requestNow.Add(-96*time.Hour)))
	ownerReply := requestMessage("owner-reply", format.KindAnswer, "work", reservedHuman, nil, "s1", requestNow.Add(-time.Minute), "answered")
	// A reply without --kind inherits kind:decision, but has no decision context.
	ownerReply.Kind = format.KindDecision
	ownerReply.Context = nil
	ordinaryTodo := requestMessage("ordinary-todo", format.KindTodo, "work", reservedHuman, nil, "s1", requestNow.Add(-30*time.Minute), "answered")
	ordinaryTodo.Body = "Finish the documentation"
	overrule := requestMessage("owner-todo", format.KindTodo, "work", reservedHuman, nil, "s1", requestNow.Add(-time.Minute), "overruled")
	overrule.Body = "Overrule: choose Other choice"
	overruledReply := requestMessage("before-overrule", format.KindAnswer, "work", reservedHuman, nil, "s1", requestNow.Add(-2*time.Minute), "overruled")

	state := requestSnapshot(twoWay, byOwner, answered, overruled, old, plain, ownerReply, ordinaryTodo, overrule, overruledReply)
	model := Model{Inbox: Inbox{Decided: []DecidedRecord{{ID: twoWay.Key}}}}
	if err := state.FillDecisions(&model); err != nil {
		t.Fatal(err)
	}
	if model.Decisions.Total != 6 || len(model.Decisions.Records) != 6 {
		t.Fatalf("decision projection = %+v", model.Decisions)
	}
	ids := make([]string, 6)
	byID := map[string]DecisionRecord{}
	for i, row := range model.Decisions.Records {
		ids[i] = row.MessageID
		byID[row.MessageID] = row
		if row.Refs == nil {
			t.Fatalf("nil refs on %s", row.MessageID)
		}
	}
	wantOrder := []string{"two", "by-owner", "answered", "overruled", "old", "plain"}
	for i, id := range wantOrder {
		if ids[i] != id {
			t.Fatalf("order = %v, want %v", ids, wantOrder)
		}
	}
	if row := byID["two"]; row.State != DecisionWithout || row.InboxAnchor != inboxAnchor("decided/"+publicMessageKey(twoWay.Key, testLabelKey)) {
		t.Fatalf("decided row = %+v", row)
	}
	if row := byID["by-owner"]; row.State != DecisionByOwner {
		t.Fatalf("owner-authored row = %+v", row)
	}
	if row := byID["answered"]; row.State != DecisionOwnerAnswer || row.AnsweredAt != ownerReply.Created {
		t.Fatalf("owner response row = %+v", row)
	}
	if row := byID["overruled"]; row.State != DecisionOverruled {
		t.Fatalf("overrule did not take precedence: %+v", row)
	}
	if row := byID["old"]; row.Text != "Decision old" || row.Created != old.Created {
		t.Fatalf("old record lost its full text or raw timestamp: %+v", row)
	}
	if row := byID["plain"]; row.Text == "" || row.Door != "" {
		t.Fatalf("record without door metadata invented a door: %+v", row)
	}
	var text strings.Builder
	writeDecisions(&text, model)
	if strings.Contains(text.String(), " ·  · ") {
		t.Fatalf("an absent door produced an empty text separator: %s", text.String())
	}
}

func TestDecisionsOverruleMatchesDirectParent(t *testing.T) {
	first := decisionViewMessage("first", requestNow.Add(-time.Hour), format.DoorTwoWay)
	second := decisionViewMessage("second", requestNow.Add(-2*time.Hour), format.DoorTwoWay)
	second.Refs = []string{"first"}
	overrule := requestMessage("overrule", format.KindTodo, "work", reservedHuman, []string{"lead"}, "s1", requestNow.Add(-time.Minute), "first", "second")
	overrule.Body = "Overrule: choose Other choice"
	var model Model
	if err := requestSnapshot(first, second, overrule).FillDecisions(&model); err != nil {
		t.Fatal(err)
	}
	states := map[string]string{}
	for _, row := range model.Decisions.Records {
		states[row.MessageID] = row.State
	}
	if states["first"] != DecisionWithout || states["second"] != DecisionOverruled {
		t.Fatalf("direct-parent states = %+v", states)
	}
}

// Published messages have no body in their compact projection. The overrule
// label must come from the evidenced message, not from an in-memory fixture.
func TestDecisionsOverruleReadsBodyFromStoredEvidence(t *testing.T) {
	store, project := acquisitionTestStore(t)
	decision := decisionViewMessage("chosen", requestNow.Add(-time.Hour), format.DoorTwoWay)
	overrule := requestMessage("change", format.KindTodo, "work", reservedHuman, []string{"lead"}, "s1", requestNow, "chosen")
	overrule.Body = "Overrule: choose Other choice"
	acquisition := Acquisition{ProjectID: project, Input: Input{Dir: store.BaseRoot}}
	for _, message := range []Message{decision, overrule} {
		entry := thread.Entry{ID: message.ID, Thread: message.Thread, From: message.From, To: message.To, Subject: message.Subject, Kind: message.Kind, Body: message.Body, Created: message.Created, Refs: message.Refs, Context: message.Context}
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		acquisition.Messages = append(acquisition.Messages, MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, evidenceDigest(raw)))
		acquisition.Evidence = append(acquisition.Evidence, raw)
	}
	if err := store.Commit(t.Context(), acquisition); err != nil {
		t.Fatal(err)
	}
	state, err := store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	key := store.BaseRoot + "#change"
	if got := state.Messages[key].Body; got != "" {
		t.Fatalf("fixture did not reproduce the body-free projection: %q", got)
	}
	model := Model{GeneratedAt: requestNow}
	if _, err := SelectView(t.Context(), "decisions", state, &model, true); err != nil {
		t.Fatal(err)
	}
	if len(model.Decisions.Records) != 1 || model.Decisions.Records[0].State != DecisionOverruled {
		t.Fatalf("stored overrule was not recognized: %+v", model.Decisions)
	}
}

func TestDecisionMetadataRejectsUnknownDoor(t *testing.T) {
	record := decisionViewMessage("legacy", requestNow, format.DoorTwoWay)
	record.Context["decision"].(map[string]any)["door"] = "maybe"
	decision := decisionMetadata(record)
	if decision.Door != "" || decision.Decided != "Decision legacy" {
		t.Fatalf("unknown door was preserved as a claim: %+v", decision)
	}
}

func TestDecisionsTextDoesNotPointToJSONForShortMultiline(t *testing.T) {
	model := Model{Decisions: DecisionView{Total: 1, Records: []DecisionRecord{{MessageID: "short", Text: "Choose deployment\nKeep the fallback"}}}}
	var text strings.Builder
	writeDecisions(&text, model)
	if strings.Contains(text.String(), "full chosen text:") {
		t.Fatalf("short multiline text points to JSON unnecessarily: %s", text.String())
	}
}

func TestDecisionsBoundNewestRecordsAndKeepTotal(t *testing.T) {
	messages := make([]Message, 0, 60)
	for i := 0; i < 60; i++ {
		id := fmt.Sprintf("record-%02d", i)
		messages = append(messages, decisionViewMessage(id, requestNow.Add(-time.Duration(i)*time.Minute), format.DoorTwoWay))
	}
	var model Model
	if err := requestSnapshot(messages...).FillDecisions(&model); err != nil {
		t.Fatal(err)
	}
	if model.Decisions.Total != 60 || len(model.Decisions.Records) != 50 || model.Decisions.Records[0].MessageID != "record-00" || model.Decisions.Records[49].MessageID != "record-49" {
		t.Fatalf("bounded projection = %+v", model.Decisions)
	}
	var text strings.Builder
	writeDecisions(&text, model)
	if !strings.Contains(text.String(), "60 recorded; newest 50") || !strings.Contains(text.String(), "10 older decisions omitted by the 50-record cap") {
		t.Fatalf("text does not explain its bound: %s", text.String())
	}
}

func TestDecisionsShareCleanTextTimesAndReadOnlyLinks(t *testing.T) {
	record := decisionViewMessage("long", requestNow, format.DoorTwoWay)
	record.Subject = "Choice\x1b[2J"
	long := "選択 " + strings.Repeat("🙂", 300)
	record.Context["decision"].(map[string]any)["decided"] = long
	snapshot := requestSnapshot(record)
	model := Model{GeneratedAt: requestNow, Inbox: Inbox{Decided: []DecidedRecord{{ID: record.Key}}}}
	spec, err := SelectView(t.Context(), "decisions", snapshot, &model, true)
	if err != nil {
		t.Fatal(err)
	}
	row := model.Decisions.Records[0]
	if row.Text != long || utf8.RuneCountInString(row.Excerpt()) != 280 || !utf8.ValidString(row.Excerpt()) || !strings.HasSuffix(row.Excerpt(), "…") {
		t.Fatalf("excerpt length = %d", utf8.RuneCountInString(row.Excerpt()))
	}
	raw, err := json.Marshal(decisionFields(model))
	if err != nil || !strings.Contains(string(raw), long) {
		t.Fatalf("JSON did not retain full chosen text: err=%v", err)
	}
	var payload struct {
		Decisions struct {
			Records []struct {
				ID       string   `json:"id"`
				Created  string   `json:"created"`
				Options  []string `json:"options"`
				NotTaken []string `json:"not_taken"`
				Refs     []string `json:"refs"`
			} `json:"records"`
		} `json:"decisions"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	got := payload.Decisions.Records[0]
	if got.ID != "long" || strings.Contains(got.ID, "/base") || got.Created != record.Created || got.Options == nil || got.NotTaken == nil || got.Refs == nil {
		t.Fatalf("machine-facing record = %+v", got)
	}
	var page strings.Builder
	if err := WriteHTML(&page, model, ""); err != nil {
		t.Fatal(err)
	}
	html := page.String()
	_, section, ok := strings.Cut(html, `data-view="decisions"`)
	if !ok {
		t.Fatal("Decisions view is missing from the page")
	}
	section, _, _ = strings.Cut(section, `data-view="flow"`)
	expectedTime := template.HTMLEscapeString(clockWords(row.Since) + " · " + age(model.GeneratedAt.Sub(row.Since)) + " ago")
	if !strings.Contains(section, "Full chosen text") || !strings.Contains(section, strings.TrimSpace(long)) || !strings.Contains(section, `href="#`+row.InboxAnchor+`"`) {
		t.Fatal("page does not disclose the full text and link to the Inbox record")
	}
	if !strings.Contains(section, "<span class=\"nav-count item-state\">decided without owner</span>") || !strings.Contains(section, ">"+expectedTime+"</time>") || !strings.Contains(section, "Choice?[2J") {
		t.Fatalf("page lacks its state pill, local time and age, or clean title; expected time %q", expectedTime)
	}
	for _, forbidden := range []string{"data-answer", "data-overrule", "amq reply", "\x1b[2J"} {
		if strings.Contains(section, forbidden) {
			t.Fatalf("Decisions section contains %q", forbidden)
		}
	}
	var text strings.Builder
	if err := spec.WriteText(&text, model); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "full chosen text: amq-board --view decisions --json") || strings.Count(text.String(), "amq-board --view inbox") != 1 {
		t.Fatalf("text does not point to full JSON and linked Inbox once: %s", text.String())
	}
	model.Inbox = Inbox{}
	fullJSON, err := json.Marshal(model)
	if err != nil || strings.Contains(string(fullJSON), "/base#long") {
		t.Fatalf("full model JSON leaks the original root-qualified ID: err=%v", err)
	}
}

func TestDecisionsEmptyJSONHasNonNullRecords(t *testing.T) {
	records, ok := decisionFields(Model{})["decisions"].(map[string]any)["records"].([]viewDecision)
	if !ok || records == nil || len(records) != 0 {
		t.Fatalf("empty records = %#v", records)
	}
}
