package source

import (
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLaunchDeclarationReview(t *testing.T) {
	at := time.Date(2026, 12, 8, 20, 0, 0, 0, time.UTC)
	root := filepath.Join(t.TempDir(), ".agent-mail")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{Version: 1}, false); err != nil {
		t.Fatal(err)
	}
	capture := AMQCapture{
		SessionList: []byte(`{"sessions":[{"name":"one","path":"/q/one","kind":"canonical","agents":["shared"]}]}`),
		Who:         []byte(`[{"name":"one","agents":[{"handle":"shared","identity":{"harness":"pi","observed_at":"2026-12-08T19:30:00Z","launch":{"model":"model-new"}}}]}]`),
		Doctor:      map[string][]byte{"one": []byte(`{"ops":{"agents":[{"handle":"shared","identity":{"harness":"pi","observed_at":"2026-12-08T19:00:00Z","launch":{"model":"model-old"}}}]}}`)},
		ThreadOpen:  []byte(`{"schema":"amq/thread-open/v1","items":[]}`), ObservedAt: at,
	}
	res := BuildAMQ(capture)
	if res.ReadFailed || len(res.Roster) != 1 {
		t.Fatalf("bad fixture %+v", res)
	}
	seat := usage.RosterKey{Session: "one", Handle: "shared"}
	state := board.Snapshot{BaseRoot: root, Input: board.Input{Results: []board.NamedResult{{Result: res}}}}
	t.Run("different_launches", func(t *testing.T) {
		got := state.ModelAt(seat, at.Add(-45*time.Minute))
		if got.Model == "model-new" {
			t.Fatalf("19:15 attributed to model started at 19:30: %+v", got)
		}
	})
	t.Run("newer_who_without_launch", func(t *testing.T) {
		capture.Who = []byte(`[{"name":"one","agents":[{"handle":"shared","identity":{"harness":"pi","observed_at":"2026-12-08T19:30:00Z"}}]}]`)
		res := BuildAMQ(capture)
		if len(res.Roster) != 1 || !res.Roster[0].LaunchIdentityConflict {
			t.Fatalf("newer nil-launch who preserved old declaration: %+v", res.Roster)
		}
	})
	t.Run("unreadable_team", func(t *testing.T) {
		dir := filepath.Join(root, "extensions", "amq-team", "teams")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "one.json"), []byte("{"), 0600); err != nil {
			t.Fatal(err)
		}
		got := state.ModelAt(seat, at)
		if got.Reason != "team_record_unreadable" {
			t.Fatalf("unreadable team selected %+v", got)
		}
	})
}
