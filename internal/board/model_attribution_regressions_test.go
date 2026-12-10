package board

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/team"
)

func TestModelAtIgnoresObservationsBeforeCurrentDeclaration(t *testing.T) {
	changed := time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC)
	state, _ := modelAttributionFixture(t, []team.SeatModel{
		{Model: "model-a", Since: "2026-01-02T03:00:00Z"},
		{Model: "model-b", Since: changed.Format(time.RFC3339)},
	}, time.Time{})
	got := state.ModelAt(usage.RosterKey{Session: "alpha", Handle: "alpha-1"}, changed.Add(30*time.Second))
	if got.Model != "model-b" || got.Status != ModelDeclaredUnconfirmed {
		t.Fatalf("old native model changed the current declaration: %#v", got)
	}
	state.ModelObservations = append(state.ModelObservations, usage.ModelObservation{
		Harness: "native-harness", ConversationID: "native-1", At: changed.Add(time.Second), Model: "model-b",
	})
	got = state.ModelAt(usage.RosterKey{Session: "alpha", Handle: "alpha-1"}, changed.Add(time.Minute))
	if got.Model != "model-b" || got.Status != ModelConfirmed {
		t.Fatalf("current declaration was not confirmed: %#v", got)
	}
}

func TestModelAtNormalizesIDsAndMatchesApprovedAliasFamilies(t *testing.T) {
	if !SameModel(" Example-Model ", " example-model ") {
		t.Fatal("model ID normalization was not applied to both sides")
	}
	for name, test := range map[string]struct {
		declared, native, want string
	}{
		"opus":   {declared: " OpUS ", native: "CLAUDE-OPUS-4-5-20251101", want: "claude-opus-4-5-20251101"},
		"sonnet": {declared: "sonnet", native: "claude-sonnet-4-5-20250929", want: "claude-sonnet-4-5-20250929"},
		"haiku":  {declared: "haiku", native: "claude-haiku-4-5-20251001", want: "claude-haiku-4-5-20251001"},
		"fable":  {declared: "fable", native: "claude-fable-5", want: "claude-fable-5"},
	} {
		t.Run(name, func(t *testing.T) {
			state, created := modelAttributionFixture(t, []team.SeatModel{{Model: test.declared, Since: "2026-01-02T03:00:00Z"}}, time.Time{})
			state.ModelObservations[0].Model = test.native
			got := state.ModelAt(usage.RosterKey{Session: "alpha", Handle: "alpha-1"}, created.Add(time.Hour))
			if got.Model != test.want || got.Status != ModelConfirmed {
				t.Fatalf("family attribution = %#v", got)
			}
		})
	}
	state, created := modelAttributionFixture(t, []team.SeatModel{{Model: "opus", Since: "2026-01-02T03:00:00Z"}}, time.Time{})
	state.ModelObservations[0].Model = "claude-sonnet-4-5-20250929"
	got := state.ModelAt(usage.RosterKey{Session: "alpha", Handle: "alpha-1"}, created.Add(time.Hour))
	if got.Status != ModelUnknown || got.Reason != "model_mismatch" || got.Model != "" {
		t.Fatalf("different model family was accepted: %#v", got)
	}
}

func TestModelAtRejectsAmbiguousNativeBinding(t *testing.T) {
	t.Run("conflicting roster start", func(t *testing.T) {
		state, created := modelAttributionFixture(t, nil, time.Time{})
		state.Input.Results = append(state.Input.Results, NamedResult{Result: Result{Roster: []RosterEntry{{
			Session: "alpha", Handle: "alpha-1", StartedAt: created.Add(time.Second),
		}}}})
		got := state.ModelAt(usage.RosterKey{Session: "alpha", Handle: "alpha-1"}, created.Add(time.Hour))
		if got.Status != ModelDeclaredUnconfirmed {
			t.Fatalf("conflicting roster starts became native proof: %#v", got)
		}
	})
	t.Run("wrong session", func(t *testing.T) {
		state, created := modelAttributionFixture(t, nil, time.Time{})
		state.Input.Results[0].Result.AMQ.Conversations[0].Session = "another-session"
		got := state.ModelAt(usage.RosterKey{Session: "alpha", Handle: "alpha-1"}, created.Add(time.Hour))
		if got.Status != ModelDeclaredUnconfirmed {
			t.Fatalf("another session's native binding was accepted: %#v", got)
		}
	})
	t.Run("two seats on one conversation", func(t *testing.T) {
		state, created := modelAttributionFixture(t, nil, time.Time{})
		context := state.Input.Results[0].Result.AMQ
		context.Conversations = append(context.Conversations, Conversation{
			Session: "alpha", Handle: "alpha-lead", Provider: "native-harness", ID: "native-1", State: "ready",
		})
		for _, seat := range []usage.RosterKey{{Session: "alpha", Handle: "alpha-1"}, {Session: "alpha", Handle: "alpha-lead"}} {
			got := state.ModelAt(seat, created.Add(time.Hour))
			if got.Status != ModelDeclaredUnconfirmed {
				t.Fatalf("ambiguous seat binding became proof for %v: %#v", seat, got)
			}
		}
	})
}

func TestModelAtMakesSameTimeModelConflictUnknown(t *testing.T) {
	state, created := modelAttributionFixture(t, nil, time.Time{})
	state.ModelObservations = append(state.ModelObservations, usage.ModelObservation{
		Harness: "native-harness", ConversationID: "native-1", At: created.Add(2 * time.Minute), Model: "model-b",
	})
	got := state.ModelAt(usage.RosterKey{Session: "alpha", Handle: "alpha-1"}, created.Add(time.Hour))
	if got.Status != ModelUnknown || got.Reason != "model_conflict" || got.Model != "" {
		t.Fatalf("native same-time conflict selected a model: %#v", got)
	}
}

func TestModelAtKeepsFutureInsideAnOpenRecordUnknown(t *testing.T) {
	state, created := modelAttributionFixture(t, []team.SeatModel{{Model: "model-a", Since: "2026-01-02T04:00:00Z"}}, time.Time{})
	got := state.ModelAt(usage.RosterKey{Session: "alpha", Handle: "alpha-1"}, created.Add(30*time.Minute))
	if got.Status != ModelUnknown || got.Reason != "model_history_missing" || got.Team != "alpha" || got.Repo == nil {
		t.Fatalf("future model declaration hid declared seat facts: %#v", got)
	}
}
