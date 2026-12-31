package board

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Managed launch publishes an explicit declaration without inventing team history.
func TestDeclaredModelUsesExplicitManagedLaunchDeclaration(t *testing.T) {
	started := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	seat := usage.RosterKey{Session: "session1", Handle: "builder"}
	root := filepath.Join(t.TempDir(), ".agent-mail")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{Version: 1}, false); err != nil {
		t.Fatal(err)
	}
	state := Snapshot{BaseRoot: root, Input: Input{Results: []NamedResult{{Result: Result{
		Roster: []RosterEntry{{Session: seat.Session, Handle: seat.Handle, Model: "provider/model-a", StartedAt: started}},
		AMQ:    &AMQContext{Conversations: []Conversation{{Session: seat.Session, Handle: seat.Handle, Provider: usage.Pi, ID: "native-1", State: "ready"}}},
	}}}}}
	if got, _ := state.declaredModelAt(state.newModelAttributionContext(), seat, started.Add(-time.Second)); got.Status != ModelUnknown || got.Reason != "seat_not_declared" {
		t.Fatalf("before launch declaration = %#v", got)
	}
	if got, _ := state.declaredModelAt(state.newModelAttributionContext(), seat, started); got.Model != "provider/model-a" || got.Status != ModelDeclaredUnconfirmed {
		t.Fatalf("at launch declaration = %#v", got)
	}
}

func TestDeclaredModelManagedLaunchDeclarationFailsClosed(t *testing.T) {
	started := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	seat := usage.RosterKey{Session: "session1", Handle: "builder"}
	root := filepath.Join(t.TempDir(), ".agent-mail")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{Version: 1}, false); err != nil {
		t.Fatal(err)
	}
	base := Result{AMQ: &AMQContext{Conversations: []Conversation{{Session: seat.Session, Handle: seat.Handle, Provider: usage.Pi, ID: "native-1", State: "ready"}}}}
	for _, test := range []struct {
		name   string
		roster []RosterEntry
		at     time.Time
	}{
		{name: "missing start", roster: []RosterEntry{{Session: seat.Session, Handle: seat.Handle, Model: "provider/model-a"}}, at: started},
		{name: "before start", roster: []RosterEntry{{Session: seat.Session, Handle: seat.Handle, Model: "provider/model-a", StartedAt: started}}, at: started.Add(-time.Second)},
		{name: "missing model", roster: []RosterEntry{{Session: seat.Session, Handle: seat.Handle, StartedAt: started}}, at: started},
		{name: "conflicting start", roster: []RosterEntry{{Session: seat.Session, Handle: seat.Handle, Model: "provider/model-a", StartedAt: started}, {Session: seat.Session, Handle: seat.Handle, Model: "provider/model-a", StartedAt: started.Add(time.Second)}}, at: started.Add(time.Minute)},
		{name: "conflicting model at same start", roster: []RosterEntry{{Session: seat.Session, Handle: seat.Handle, Model: "provider/model-a", StartedAt: started}, {Session: seat.Session, Handle: seat.Handle, Model: "provider/model-b", StartedAt: started}}, at: started.Add(time.Minute)},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := base
			result.Roster = test.roster
			state := Snapshot{BaseRoot: root, Input: Input{Results: []NamedResult{{Result: result}}}}
			if got, _ := state.declaredModelAt(state.newModelAttributionContext(), seat, test.at); got.Status != ModelUnknown || got.Model != "" || got.Reason != "seat_not_declared" {
				t.Fatalf("uncertain launch declaration = %#v", got)
			}
		})
	}

	// An unreadable team record can hold another declaration than the launch.
	dir := filepath.Join(root, "extensions", "amq-team", "teams")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "session1.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	result := base
	result.Roster = []RosterEntry{{Session: seat.Session, Handle: seat.Handle, Model: "provider/model-a", StartedAt: started}}
	state := Snapshot{BaseRoot: root, Input: Input{Results: []NamedResult{{Result: result}}}}
	if got, _ := state.declaredModelAt(state.newModelAttributionContext(), seat, started); got.Reason != "team_record_unreadable" {
		t.Fatalf("unreadable team record = %#v", got)
	}
}
