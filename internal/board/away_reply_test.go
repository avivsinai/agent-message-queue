package board

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestAwayRowKeepsOwnerReplyInServedBoard(t *testing.T) {
	store, project := acquisitionTestStore(t)
	now := time.Now().UTC()
	if err := store.startAway(t.Context(), now.Add(-2*time.Hour), now.Add(time.Hour), now); err != nil {
		t.Fatal(err)
	}
	decisionContext := map[string]any{"decision": map[string]any{
		"options": []any{map[string]any{"label": "A"}, map[string]any{"label": "B"}},
		"decided": "A", "door": "two-way",
	}}
	entries := []thread.Entry{
		{ID: "decision-1", Thread: "p2p/lead__user", From: "lead", To: []string{"user"}, Kind: "decision", Priority: "low", Notify: "passive", Subject: "Pick A", Body: "chose A", Created: now.Add(-time.Hour).Format(time.RFC3339Nano), Context: decisionContext},
		{ID: "reply-1", Thread: "p2p/lead__user", From: "user", To: []string{"lead"}, Kind: "answer", Subject: "Re: Pick A", Body: "fine by me", Created: now.Add(-30 * time.Minute).Format(time.RFC3339Nano), Refs: []string{"decision-1"}},
	}
	acquisition := Acquisition{ProjectID: project, Input: Input{Dir: store.BaseRoot, Config: DefaultConfig(), Results: []NamedResult{{Name: "amq", Result: Result{Status: StatusOK, AMQ: &AMQContext{Project: "proj"}}}, {Name: "amq-history", Result: Result{Status: StatusOK}}}}}
	for _, entry := range entries {
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		acquisition.Evidence = append(acquisition.Evidence, raw)
		acquisition.Messages = append(acquisition.Messages, MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, evidenceDigest(raw)))
	}
	if err := store.Commit(t.Context(), acquisition); err != nil {
		t.Fatal(err)
	}
	before, err := store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.returnAway(t.Context(), before.AwayPeriods[0].ID, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	state, err := store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	model := state.Project(DefaultConfig(), time.Now().UTC(), "test")
	if err := state.FillModel(t.Context(), &model, false); err != nil {
		t.Fatal(err)
	}
	if len(model.Inbox.Decided) != 1 || !model.Inbox.Decided[0].Away || model.Inbox.Decided[0].Replied == "" {
		t.Fatalf("away row lost its owner reply: %+v", model.Inbox.Decided)
	}
}
