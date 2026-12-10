package source_test

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
)

func TestLaunchRolesReachFloorStations(t *testing.T) {
	now := time.Date(2026, 12, 8, 20, 0, 0, 0, time.UTC)
	capture := source.AMQCapture{
		Env:         []byte(`{"schema_version":1,"root":"/q","base_root":"/q","project":"example","me":"user"}`),
		SessionList: []byte(`{"sessions":[{"name":"live","path":"/q/live","kind":"canonical","agents":["lead","coder","user"]}]}`),
		Who:         []byte(`[{"name":"live","agents":[{"handle":"lead","active":true,"presence_source":"notifier_live","identity":{"harness":"pi","launch":{"role":"lead"}}},{"handle":"coder","active":true,"presence_source":"notifier_live","identity":{"harness":"pi","launch":{"role":"coder"}}}]}]`),
		Doctor:      map[string][]byte{"live": []byte(`{"ops":{"agents":[{"handle":"lead","unread_count":0,"presence_status":"active","presence_source":"notifier_live"},{"handle":"coder","unread_count":0,"presence_status":"active","presence_source":"notifier_live"}]}}`)},
		ClosePreview: map[string][]byte{
			"live": []byte(`{"schema":"amq/launch-close/v1","session":"live","generation":"g-live","dry_run":true,"outcome":"action_required","reason":"seat_live_or_unverified","exit_code":6}`),
		},
		ThreadOpen: []byte(`{"schema":"amq/thread-open/v1","items":[]}`),
		ObservedAt: now,
	}
	result := source.BuildAMQ(capture)
	nonHuman := 0
	for _, entry := range result.Roster {
		if !entry.Human {
			nonHuman++
		}
	}
	if result.Status != board.StatusOK || nonHuman != 2 {
		t.Fatalf("role fixture did not read: %+v", result)
	}
	snapshot := board.Snapshot{Schema: board.SnapshotSchema, Input: board.Input{Dir: "/q", Results: []board.NamedResult{{Name: "amq", Result: result}}, Now: now}}
	model := snapshot.Project(board.DefaultConfig(), now, "test")
	roles := map[string]string{}
	for _, station := range model.Stations {
		roles[station.Handle] = station.Role
	}
	if len(model.Stations) != 2 || roles["lead"] != "lead" || roles["coder"] != "coder" {
		t.Fatalf("Floor stations do not carry declared roles: %+v; roster = %+v", model.Stations, model.Roster)
	}
}

func TestBuildAMQPublishesCloseTime(t *testing.T) {
	closedAt := time.Date(2026, 12, 10, 2, 45, 0, 0, time.UTC)
	capture := source.AMQCapture{
		Env:          []byte(`{"root":"/q","base_root":"/q","project":"example"}`),
		SessionList:  []byte(`{"sessions":[{"name":"closed","path":"/q/closed","kind":"canonical","agents":["user"],"conversations":[{"handle":"worker","id":"saved","state":"ready","source":"launch"}]}]}`),
		Who:          []byte(`[]`),
		Doctor:       map[string][]byte{"closed": []byte(`{"ops":{"agents":[]}}`)},
		ClosePreview: map[string][]byte{"closed": []byte(`{"schema":"amq/launch-close/v1","session":"closed","dry_run":true,"outcome":"already_closed","binding":"absent","closed_at":"2026-12-10T02:45:00Z","exit_code":0}`)},
		ThreadOpen:   []byte(`{"schema":"amq/thread-open/v1","items":[]}`),
		ObservedAt:   closedAt.Add(time.Second),
	}
	result := source.BuildAMQ(capture)
	if result.Status != board.StatusOK || len(result.AMQ.Sessions) != 1 {
		t.Fatalf("closed-time publication = %+v", result)
	}
	close := result.AMQ.Sessions[0].Close
	if close == nil || close.ClosedAt == nil || !close.ClosedAt.Equal(closedAt) {
		t.Fatalf("closed_at did not survive source parsing: %+v", close)
	}
}
