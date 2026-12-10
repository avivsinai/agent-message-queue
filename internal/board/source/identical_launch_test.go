package source

import (
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"

	"path/filepath"
	"testing"
	"time"
)

func TestIdenticalNativeIdentityRetainsStart(t *testing.T) {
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
		Who:         []byte(`[{"name":"one","agents":[{"handle":"shared","identity":{"harness":"pi","observed_at":"2026-12-08T19:00:00Z"}}]}]`),
		Doctor:      map[string][]byte{"one": []byte(`{"ops":{"agents":[{"handle":"shared","identity":{"harness":"pi","observed_at":"2026-12-08T19:00:00Z"}}]}}`)},
		ThreadOpen:  []byte(`{"schema":"amq/thread-open/v1","items":[]}`), ObservedAt: at,
	}
	res := BuildAMQ(capture)
	if res.ReadFailed || len(res.Roster) != 1 {
		t.Fatalf("bad fixture %+v", res)
	}

	if e := res.Roster[0]; e.LaunchIdentityConflict || e.StartedAt.IsZero() {
		t.Fatalf("identical identities lost start: start=%v conflict=%v", e.StartedAt, e.LaunchIdentityConflict)
	}
}
