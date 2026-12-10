package board

import "testing"

func TestDecodeCoderRemovalRequest(t *testing.T) {
	valid := `{"action":"team.coder.remove.request","action_id":"A-12345678-abcdefabcdef","session":"alpha","handle":"worker-1","kind":"question"}`
	got, ok := decodeAnswer([]byte(valid))
	if !ok || got.Action != ActionRemoveCoder || got.Session != "alpha" || got.Handle != "worker-1" || got.Kind != "question" {
		t.Fatalf("valid removal = %+v, %v", got, ok)
	}
	for _, tc := range []struct {
		name, body string
	}{
		{name: "missing kind", body: `{"action":"team.coder.remove.request","action_id":"A-12345678-abcdefabcdef","session":"alpha","handle":"worker-1"}`},
		{name: "wrong kind", body: `{"action":"team.coder.remove.request","action_id":"A-12345678-abcdefabcdef","session":"alpha","handle":"worker-1","kind":"todo"}`},
		{name: "reserved owner", body: `{"action":"team.coder.remove.request","action_id":"A-12345678-abcdefabcdef","session":"alpha","handle":"user","kind":"question"}`},
		{name: "invalid action id", body: `{"action":"team.coder.remove.request","action_id":"bad","session":"alpha","handle":"worker-1","kind":"question"}`},
		{name: "invalid session", body: `{"action":"team.coder.remove.request","action_id":"A-12345678-abcdefabcdef","session":"INVALID","handle":"worker-1","kind":"question"}`},
		{name: "client text", body: `{"action":"team.coder.remove.request","action_id":"A-12345678-abcdefabcdef","session":"alpha","handle":"worker-1","kind":"question","text":"remove now"}`},
		{name: "client context", body: `{"action":"team.coder.remove.request","action_id":"A-12345678-abcdefabcdef","session":"alpha","handle":"worker-1","kind":"question","context":{"lead":"spoof"}}`},
		{name: "client lead", body: `{"action":"team.coder.remove.request","action_id":"A-12345678-abcdefabcdef","session":"alpha","handle":"worker-1","kind":"question","lead":"spoof"}`},
		{name: "generation", body: `{"action":"team.coder.remove.request","action_id":"A-12345678-abcdefabcdef","session":"alpha","handle":"worker-1","kind":"question","generation":"1"}`},
		{name: "labels", body: `{"action":"team.coder.remove.request","action_id":"A-12345678-abcdefabcdef","session":"alpha","handle":"worker-1","kind":"question","labels":["spoof"]}`},
		{name: "extra argv", body: `{"action":"team.coder.remove.request","action_id":"A-12345678-abcdefabcdef","session":"alpha","handle":"worker-1","kind":"question","argv":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, ok := decodeAnswer([]byte(tc.body)); ok {
				t.Fatal("invalid removal request decoded")
			}
		})
	}
}

func TestRemovableTeamRole(t *testing.T) {
	for _, role := range []string{"lead", "coordinator", "consultant", "user", "", "Coder"} {
		if removableTeamRole(role) {
			t.Errorf("role %q must not be removable", role)
		}
	}
	if !removableTeamRole("coder") {
		t.Fatal("coder must be removable")
	}
}
