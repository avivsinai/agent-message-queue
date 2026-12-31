package source

import (
	"testing"
	"time"
)

func TestLaunchDeclarationReview(t *testing.T) {
	at := time.Date(2026, 12, 8, 20, 0, 0, 0, time.UTC)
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
	t.Run("different_launches", func(t *testing.T) {
		if !res.Roster[0].LaunchIdentityConflict {
			t.Fatalf("two launches gave one declaration: %+v", res.Roster)
		}
	})
	t.Run("newer_who_without_launch", func(t *testing.T) {
		capture.Who = []byte(`[{"name":"one","agents":[{"handle":"shared","identity":{"harness":"pi","observed_at":"2026-12-08T19:30:00Z"}}]}]`)
		res := BuildAMQ(capture)
		if len(res.Roster) != 1 || !res.Roster[0].LaunchIdentityConflict {
			t.Fatalf("newer nil-launch who preserved old declaration: %+v", res.Roster)
		}
	})
}
