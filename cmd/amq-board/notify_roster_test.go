package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

type notifyFixtureRunner struct{ root, session, otherRoot string }

func (r notifyFixtureRunner) Run(_ context.Context, _ string, argv []string) ([]byte, error) {
	switch fmt.Sprint(argv) {
	case "[amq env --json]":
		return json.Marshal(map[string]string{"root": r.root, "root_id": "id", "base_root": r.root, "base_root_id": "baseid", "session_name": r.session, "me": "floor"})
	case "[amq who --json]":
		return json.Marshal([]map[string]any{{"name": "", "scope": "base", "root": r.root, "agents": []map[string]string{{"handle": "floor"}, {"handle": "lead"}, {"handle": "alt"}, {"handle": "-invalid"}}}, {"name": "other", "scope": "session", "root": r.otherRoot, "agents": []map[string]string{{"handle": "foreign"}}}})
	default:
		return nil, fmt.Errorf("unexpected notify source command: %v", argv)
	}
}
func (r notifyFixtureRunner) RunLimited(ctx context.Context, dir string, argv []string, _ int) ([]byte, error) {
	return r.Run(ctx, dir, argv)
}

// amq who returns an array, including a base scope when no session is active.
func TestNotifyRosterBaseOnlyProject(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	otherRoot := filepath.Join(root, "other")
	if err := os.Mkdir(otherRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	roster, err := notifyRoster(context.Background(), board.Env{Run: notifyFixtureRunner{root: root, otherRoot: otherRoot}})
	if err != nil {
		t.Fatal(err)
	}
	if len(roster) != 4 {
		t.Fatalf("base roster = %+v", roster)
	}
	if len(roster) != 4 || roster[3].Session != "other" || roster[3].Handle != "foreign" {
		t.Fatalf("session-qualified review roster = %+v", roster)
	}
	for _, entry := range roster[:3] {
		if entry.Session != "" || !entry.ValidHandle {
			t.Fatalf("base scope = %+v", entry)
		}
	}
}

type remoteOpenDialogStubRunner struct {
	out []byte
	err error
}

func (r remoteOpenDialogStubRunner) Run(_ context.Context, _ string, _ []string) ([]byte, error) {
	return r.out, r.err
}

func (r remoteOpenDialogStubRunner) RunLimited(_ context.Context, _ string, _ []string, _ int) ([]byte, error) {
	return r.out, r.err
}

func TestFloorRemoteOpenDialogsParsesRunningProjectionAndFailsClosed(t *testing.T) {
	t.Parallel()
	id := "d-0123456789abcdef0123456789abcdef"
	pid := "550e8400-e29b-41d4-a716-446655440000"
	payload := `{"schema":"amq/remote-open-dialogs/v1","machine":"running","dialogs":[{"id":"` + id + `","prompt_id":"` + pid + `","root":"/tmp/r/s1","handle":"claude","tool":"Bash","channel_name":"claude · demo/s1 @ host","answer_hint":"React ✅ = 1, ❌ = Deny, or reply a number / yes / no"}]}`
	rows, err := floorRemoteOpenDialogs(board.Env{Run: remoteOpenDialogStubRunner{out: []byte(payload)}})(context.Background())
	if err != nil || len(rows) != 1 || rows[0].ID != id || rows[0].PromptID != pid || rows[0].ChannelName != "claude · demo/s1 @ host" {
		t.Fatalf("running projection = %+v, %v", rows, err)
	}
	offline := `{"schema":"amq/remote-open-dialogs/v1","machine":"offline","dialogs":[{"id":"` + id + `","root":"/tmp/r/s1","handle":"claude","channel_name":"ch","answer_hint":"hint"}]}`
	rows, err = floorRemoteOpenDialogs(board.Env{Run: remoteOpenDialogStubRunner{out: []byte(offline)}})(context.Background())
	if err != nil || len(rows) != 0 {
		t.Fatalf("offline projection = %+v, %v; want nil, nil", rows, err)
	}
	truncated := `{"schema":"amq/remote-open-dialogs/v1","machine":"running","truncated":true,"dialogs":[{"id":"` + id + `","prompt_id":"` + pid + `","root":"/tmp/r/s1","handle":"claude","channel_name":"ch","answer_hint":"hint"}]}`
	rows, err = floorRemoteOpenDialogs(board.Env{Run: remoteOpenDialogStubRunner{out: []byte(truncated)}})(context.Background())
	if err != nil || len(rows) != 0 {
		t.Fatalf("truncated projection = %+v, %v; want nil, nil", rows, err)
	}
}
