package board

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

const fixtureNativeSessionID = "fixture-private-native-session-6388de17"

func fixtureUsageWithNativeIDs() *UsageView {
	return &UsageView{
		ListedIDs: map[string][]string{usage.Pi: {fixtureNativeSessionID}},
		Accounts: []AccountUsage{{
			Key: "pi:fixture-home", Harness: usage.Pi, Listed: true,
			ListedIDs: []string{fixtureNativeSessionID},
			Workers: []WorkerUsage{{
				Session: "fixture-session", Handle: "fixture-seat",
				Usage: []Usage{{Window: usage.Window7d}}, Sessions: []string{fixtureNativeSessionID},
			}},
		}},
	}
}

// Regresses the native-session-ID exposure found in main's full model and Cost JSON.
func TestPublicJSONExcludesNativeUsageSessionIDs(t *testing.T) {
	model := Model{Usage: fixtureUsageWithNativeIDs()}
	faces := []struct {
		name string
		any  any
	}{{"model", model}}
	for _, view := range boardViews {
		faces = append(faces, struct {
			name string
			any  any
		}{view.ID, view.JSONFields(model)})
	}
	for _, face := range faces {
		data, err := json.Marshal(face.any)
		if err != nil {
			t.Fatalf("marshal %s: %v", face.name, err)
		}
		if bytes.Contains(data, []byte(fixtureNativeSessionID)) {
			t.Errorf("%s exposed a native session ID", face.name)
		}
	}
	if got := model.Usage.Accounts[0].Workers[0].Sessions; !reflect.DeepEqual(got, []string{fixtureNativeSessionID}) {
		t.Fatalf("public projection changed private in-memory IDs: %v", got)
	}
}

func TestPrivateSnapshotRetainsNativeSessionIDsForFloor(t *testing.T) {
	data, err := snapshotBytes(&Snapshot{Usage: fixtureUsageWithNativeIDs()})
	if err != nil {
		t.Fatal(err)
	}
	var restored Snapshot
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(restored.Usage, fixtureUsageWithNativeIDs()) {
		t.Fatalf("snapshot lost private native session IDs")
	}
	seat := RosterAgent{
		RosterEntry:    RosterEntry{Harness: usage.Pi},
		HasReadyRecord: true, ReadyProvider: usage.Pi, ReadySessionID: fixtureNativeSessionID,
	}
	if got := harnessNotMeasuredWhy(seat, restored.Usage); got != "Its session has no usage rows yet." {
		t.Fatalf("Floor lost the private listing after a snapshot round trip: %q", got)
	}
}
