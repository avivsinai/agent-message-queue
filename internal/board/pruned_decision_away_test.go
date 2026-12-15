package board

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestPrunedDecisionAndSurvivingReplyKeepAwayPeriod(t *testing.T) {
	store, project := acquisitionTestStore(t)
	ctx := t.Context()
	created := time.Now().UTC().Add(-36 * time.Hour)
	id := func(at time.Time, name string) string { return at.Format("2006-01-02T15-04-05.000Z") + "_pid1_" + name }
	decisionID := id(created, "decision")
	replyID := id(created.Add(time.Minute), "reply")
	oldReplyID := id(created.Add(2*time.Minute), "old-reply")
	oldStatusID := id(created.Add(3*time.Minute), "old-status")
	context := map[string]any{"decision": map[string]any{"options": []any{map[string]any{"label": "A"}, map[string]any{"label": "B"}}, "decided": "A", "door": "two-way"}}
	entries := []thread.Entry{
		{ID: decisionID, Thread: "p2p/lead__user", From: "lead", To: []string{"user"}, Kind: "decision", Priority: "low", Notify: "passive", Subject: "Decision", Body: "chose A", Created: created.Format(time.RFC3339Nano), Context: context},
		{ID: replyID, Thread: "p2p/lead__user", From: "user", To: []string{"lead"}, Kind: "answer", Subject: "Re: Decision", Body: "fine", Created: created.Add(time.Minute).Format(time.RFC3339Nano), Refs: []string{decisionID}},
		{ID: oldReplyID, Thread: "p2p/lead__user", From: "user", To: []string{"lead"}, Kind: "status", Subject: "Re: Decision", Body: "old note", Created: created.Add(2 * time.Minute).Format(time.RFC3339Nano)},
		{ID: oldStatusID, Thread: "p2p/lead__user", From: "lead", To: []string{"user"}, Kind: "status", Subject: "Old status", Created: created.Add(3 * time.Minute).Format(time.RFC3339Nano)},
	}
	acquisition := Acquisition{ProjectID: project, Input: Input{Config: DefaultConfig(), Results: []NamedResult{{Name: "amq", Result: Result{Status: StatusOK, AMQ: &AMQContext{Project: "proj"}}}, {Name: "amq-history", Result: Result{Status: StatusOK}}}}}
	for _, entry := range entries {
		wire, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		acquisition.Messages = append(acquisition.Messages, MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, evidenceDigest(wire)))
		acquisition.Evidence = append(acquisition.Evidence, wire)
	}
	if err := store.Commit(ctx, acquisition); err != nil {
		t.Fatal(err)
	}
	if err := store.update(ctx, func(state *Snapshot) error {
		state.AwayPeriods = []AwayPeriod{{ID: "needed", StartedAt: created.Add(-time.Hour), Until: time.Now().UTC()}}
		state.Input.Config.DecidedWindow = 24 * time.Hour
		if !state.pruneHistory(1<<30, func(Message) int { return 2 }) {
			t.Fatal("full prune removed no history")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	state, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	indexed := state
	indexed.Messages = nil
	history := newMockWatchHistory(state.Messages, nil)
	held, err := indexed.heldMessagesWithHistory(ctx, metadataOnlyHistory{history})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{decisionID, replyID} {
		if !held[store.BaseRoot+"#"+id] {
			t.Fatalf("indexed history did not hold %s: %v", id, held)
		}
	}
	for _, id := range []string{oldReplyID, oldStatusID} {
		if held[store.BaseRoot+"#"+id] {
			t.Fatalf("indexed history held unrelated message %s", id)
		}
	}
	withoutAway := indexed
	withoutAway.AwayPeriods = nil
	held, err = withoutAway.heldMessagesWithHistory(ctx, history)
	if err != nil {
		t.Fatal(err)
	}
	if held[store.BaseRoot+"#"+decisionID] || held[store.BaseRoot+"#"+replyID] {
		t.Fatalf("indexed history held an expired decision without away: %v", held)
	}
	base := map[string]Message{}
	for key, message := range state.Messages {
		base[key] = message
	}
	overlayDecision := base[store.BaseRoot+"#"+decisionID]
	overlayDecision.Context = map[string]any{"decision": map[string]any{
		"options": []any{map[string]any{"label": "A"}, map[string]any{"label": "B"}},
		"decided": "A", "door": "two-way",
	}}
	overlaid := indexed
	overlaid.Messages = map[string]Message{overlayDecision.Key: overlayDecision}
	if err := overlaid.retainAwayPeriods(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if len(overlaid.AwayPeriods) != 1 {
		t.Fatalf("overlaid decision lost its away period before indexed pruning: %+v", overlaid.AwayPeriods)
	}
	overlaidHistory := newMockWatchHistory(base, nil)
	changed, err := overlaid.pruneWithHistory(ctx, metadataOnlyHistory{overlaidHistory}, 1<<30, func(Message) int { return 2 })
	if err != nil {
		t.Fatal(err)
	}
	_ = changed
	if overlaidHistory.dropped[overlayDecision.Key] || overlaidHistory.dropped[store.BaseRoot+"#"+replyID] {
		t.Fatalf("indexed prune dropped the overlaid decision or its reply: %v", overlaidHistory.dropped)
	}
	if _, ok := state.Messages[store.BaseRoot+"#"+decisionID]; !ok {
		t.Fatal("decision was pruned while its away-paused overrule window was live")
	}
	if _, ok := state.Messages[store.BaseRoot+"#"+replyID]; !ok {
		t.Fatal("the decision's direct owner reply was pruned")
	}
	if _, ok := state.Messages[store.BaseRoot+"#"+oldReplyID]; ok {
		t.Fatal("an unrelated owner reply was retained")
	}
	if _, ok := state.Messages[store.BaseRoot+"#"+oldStatusID]; ok {
		t.Fatal("an unrelated status was retained")
	}
	if err := store.Commit(ctx, acquisition); err != nil {
		t.Fatal(err)
	}
	state, err = store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := state.Messages[store.BaseRoot+"#"+decisionID]; !ok {
		t.Fatal("decision was lost after the second full commit")
	}
	if _, ok := state.Messages[store.BaseRoot+"#"+replyID]; !ok {
		t.Fatal("the decision's direct owner reply was lost after the second full commit")
	}
	if len(state.AwayPeriods) != 1 {
		t.Fatalf("full commit dropped away period with pruned decision and surviving reply: %+v", state.AwayPeriods)
	}
	now := time.Now().UTC()
	model := state.Project(state.Input.Config, now, "review")
	var found bool
	for _, item := range model.Inbox.Decided {
		if item.messageKey != store.BaseRoot+"#"+decisionID {
			continue
		}
		found = true
		deadline := pausedDeadline(created, created.Add(decidedWindow(state.Input.Config)), state.AwayPeriods)
		if !deadline.After(now) {
			t.Fatalf("paused overrule deadline = %s, now = %s; want a live paused deadline", deadline, now)
		}
	}
	if !found {
		t.Fatal("pruned decision left the paused overrule view")
	}
}

// metadataOnlyHistory matches the real watch index: thread metadata has no
// refs, so reply discovery must load the owner envelope.
type metadataOnlyHistory struct{ *mockWatchHistory }

func (h metadataOnlyHistory) HistoryThread(thread string, yield func(Message) bool) {
	h.mockWatchHistory.HistoryThread(thread, func(m Message) bool {
		m.Refs = nil
		return yield(m)
	})
}
