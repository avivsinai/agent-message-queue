package board

import (
	"context"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

func TestPublishPassKeepsModelEvidenceDuringUsageHold(t *testing.T) {
	st, projectID := acquisitionTestStore(t)
	empty, err := st.Read()
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	seat := usage.RosterKey{Session: "fixture-coop", Handle: "fixture-coop-1"}
	created := at.Add(-time.Hour)
	writeTeamRecordAt(t, empty.BaseRoot, seat.Session, "", created.UTC().Format(time.RFC3339))
	conversationID := "private-hold-native-conversation"
	input := Input{Now: at, Results: []NamedResult{{Name: "amq", Result: Result{
		Status: StatusOK, ObservedAt: at,
		Roster: []RosterEntry{{Session: seat.Session, Handle: seat.Handle, StartedAt: created}},
		AMQ: &AMQContext{Conversations: []Conversation{{
			Session: seat.Session, Handle: seat.Handle, Provider: usage.Pi, ID: conversationID, State: "ready",
		}}},
	}}}}
	observations := []usage.ModelObservation{{
		Session: seat.Session, Handle: seat.Handle, Harness: usage.Pi,
		ConversationID: conversationID, At: at.Add(-time.Minute), Model: "provider/shared-model",
	}}
	heldUsage := &UsageView{
		Fleet:    []Usage{{Window: usage.Window5h, Fresh: 80}},
		Accounts: []AccountUsage{{Key: "pi:fixture", Other: []Usage{{Fresh: 80}}}},
	}
	seed, err := st.PublishPass(context.Background(), Acquisition{
		ProjectID: projectID, Input: input, Usage: heldUsage, ModelObservations: observations,
		ModelUses: usage.ModelUses{seat.UseKey(): {{Harness: usage.Pi, ConversationID: conversationID, Model: "provider/shared-model",
			From: at.Add(-time.Minute), To: at.Add(-time.Minute), Uses: 1}}},
	}, Snapshot{}, func() time.Time { return at })
	if err != nil {
		t.Fatal(err)
	}
	if got := seed.ModelAt(seat, at).Status; got != ModelConfirmed {
		t.Fatalf("seed attribution = %q, want %q", got, ModelConfirmed)
	}

	partial := Acquisition{
		ProjectID: projectID, Input: seed.Input, UsageState: seed.UsageState,
		Usage: &UsageView{
			Fleet:    []Usage{{Window: usage.Window5h, Fresh: 1}},
			Accounts: []AccountUsage{{Key: "pi:fixture", Other: []Usage{{Fresh: 1}}, Partial: true}},
		},
	}
	partial.Input.Now = at.Add(time.Minute)
	held, err := st.PublishPass(context.Background(), partial, seed, func() time.Time { return partial.Input.Now })
	if err != nil {
		t.Fatal(err)
	}
	if len(held.Usage.Fleet) != 1 || held.Usage.Fleet[0].Fresh != 80 || held.Usage.HeldSince.IsZero() {
		t.Fatalf("fixture did not take the usage hold: %+v", held.Usage)
	}
	if got := held.ModelAt(seat, partial.Input.Now).Status; got != ModelConfirmed {
		t.Fatalf("attribution after usage hold = %q, want %q", got, ModelConfirmed)
	}

	clear := Acquisition{ProjectID: projectID, Input: held.Input, UsageState: "off"}
	clear.Input.Now = at.Add(LimitsStaleAfter + time.Hour)
	cleared, err := st.PublishPass(context.Background(), clear, held, func() time.Time { return clear.Input.Now })
	if err != nil {
		t.Fatal(err)
	}
	if cleared.Usage != nil {
		t.Fatal("fixture did not clear usage")
	}
	if len(cleared.ModelObservations) != 0 {
		t.Fatalf("usage clear retained %d native observations", len(cleared.ModelObservations))
	}
	// The uses are history: neither a held read nor a cleared one drops them.
	if uses := cleared.ModelUses[seat.UseKey()]; len(uses) != 1 || uses[0].Uses != 1 {
		t.Fatalf("model uses after a usage clear = %+v", cleared.ModelUses)
	}
}
