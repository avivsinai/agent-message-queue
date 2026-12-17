package board

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Native-only observations are display evidence, never dispatch confirmation.
func TestObservedModelIsBoardEvidenceOnly(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	started := at.Add(-time.Hour)
	seat := usage.RosterKey{Session: "session1", Handle: "builder"}
	root := filepath.Join(t.TempDir(), ".agent-mail")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{Version: 1}, false); err != nil {
		t.Fatal(err)
	}
	state := Snapshot{BaseRoot: root, ModelObservations: []usage.ModelObservation{{
		Session: seat.Session, Handle: seat.Handle, Harness: usage.Pi, ConversationID: "native-1", At: at.Add(-time.Minute), Model: "provider/model-a",
	}}, Input: Input{Results: []NamedResult{{Result: Result{
		Status: StatusOK, ObservedAt: at,
		Roster: []RosterEntry{{Session: seat.Session, Handle: seat.Handle, Role: "coder", StartedAt: started}},
		AMQ: &AMQContext{Sessions: []SessionInfo{{Name: seat.Session}}, Conversations: []Conversation{{
			Session: seat.Session, Handle: seat.Handle, Provider: usage.Pi, ID: "native-1", State: "ready",
		}}},
	}}}}}
	observed, ok := state.ObservedModel(seat, at)
	if !ok || observed.Model != "provider/model-a" || observed.Source != "native_observation" || !observed.At.Equal(at.Add(-time.Minute)) {
		t.Fatalf("observed model = %#v, %t", observed, ok)
	}
	if got := state.ModelAt(seat, at); got.Status != ModelUnknown || got.Reason != "seat_not_declared" {
		t.Fatalf("native-only display changed land confirmation: %#v", got)
	}

	model := Model{GeneratedAt: at, Roster: []RosterSession{{Session: seat.Session, Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: seat.Session, Handle: seat.Handle, Role: "coder", StartedAt: started}}}}}}
	writeLaunchedTeamTicketsForModel(t, state.BaseRoot, model)
	state.prepareCoders(&model)
	if model.Coders == nil || len(model.Coders.Rows) != 1 {
		t.Fatalf("coders = %+v", model.Coders)
	}
	row := model.Coders.Rows[0]
	if row.ModelAlias != "" || row.ObservedModel == nil || row.ObservedModel.Source != "native_observation" || !row.ObservedModel.At.Equal(at.Add(-time.Minute)) {
		t.Fatalf("coder observation = %+v", row)
	}
	var text strings.Builder
	writeCoders(&text, *model.Coders)
	if !strings.Contains(text.String(), "observed provider/model-a · native_observation ·") {
		t.Fatalf("coder text lacks source and time: %s", text.String())
	}
	state.fillTeam(&model)
	if len(model.TeamPage.Sessions) != 1 || len(model.TeamPage.Sessions[0].Agents) != 1 || model.TeamPage.Sessions[0].Agents[0].ObservedModel == nil {
		t.Fatalf("team observation = %+v", model.TeamPage)
	}
}

func TestObservedModelUncertainBindingStaysUnknown(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	seat := usage.RosterKey{Session: "session1", Handle: "builder"}
	conversation := Conversation{Session: seat.Session, Handle: seat.Handle, Provider: usage.Pi, ID: "native-1", State: "ready"}
	for _, test := range []struct {
		name         string
		start        time.Time
		conversation Conversation
		observations []usage.ModelObservation
	}{
		{name: "missing start", conversation: conversation, observations: []usage.ModelObservation{{Session: seat.Session, Handle: seat.Handle, Harness: usage.Pi, ConversationID: "native-1", At: at.Add(-time.Minute), Model: "provider/model-a"}}},
		{name: "revoked binding", start: at.Add(-time.Hour), conversation: Conversation{Session: seat.Session, Handle: seat.Handle, Provider: usage.Pi, ID: "native-1", State: "revoked"}, observations: []usage.ModelObservation{{Session: seat.Session, Handle: seat.Handle, Harness: usage.Pi, ConversationID: "native-1", At: at.Add(-time.Minute), Model: "provider/model-a"}}},
		{name: "same-time conflict", start: at.Add(-time.Hour), conversation: conversation, observations: []usage.ModelObservation{{Session: seat.Session, Handle: seat.Handle, Harness: usage.Pi, ConversationID: "native-1", At: at.Add(-time.Minute), Model: "provider/model-a"}, {Session: seat.Session, Handle: seat.Handle, Harness: usage.Pi, ConversationID: "native-1", At: at.Add(-time.Minute), Model: "provider/model-b"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var roster []RosterEntry
			if !test.start.IsZero() {
				roster = []RosterEntry{{Session: seat.Session, Handle: seat.Handle, StartedAt: test.start}}
			}
			state := Snapshot{ModelObservations: test.observations, Input: Input{Results: []NamedResult{{Result: Result{
				Roster: roster, AMQ: &AMQContext{Conversations: []Conversation{test.conversation}},
			}}}}}
			if observed, ok := state.ObservedModel(seat, at); ok {
				t.Fatalf("uncertain observation = %+v", observed)
			}
		})
	}
}
