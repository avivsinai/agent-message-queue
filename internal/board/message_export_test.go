package board

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestFillModelPreloadCachesOnlyRawMessageKeys(t *testing.T) {
	store, project := acquisitionTestStore(t)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	acq := Acquisition{ProjectID: project, Input: Input{Dir: store.BaseRoot}}
	for i := range 12 {
		entry := thread.Entry{ID: fmt.Sprintf("request-%d", i), Thread: "review", From: "worker", To: []string{"user"}, Kind: "review_request", Subject: "Review work", Body: "Please review the change.", Created: now.Format(time.RFC3339Nano)}
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		acq.Evidence = append(acq.Evidence, raw)
		acq.Messages = append(acq.Messages, MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, evidenceDigest(raw)))
	}
	if err := store.Commit(context.Background(), acq); err != nil {
		t.Fatal(err)
	}
	state, err := store.ReadView(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	model := state.ProjectFresh(DefaultConfig(), now, "test", Freshness{})
	if err := state.FillModel(t.Context(), &model, true); err != nil {
		t.Fatal(err)
	}
	for key := range state.evidence.values {
		if _, raw := state.Messages[key]; !raw {
			t.Errorf("preload cached public key %q instead of its raw key", key)
		}
	}
	for key := range state.evidence.reads {
		if _, raw := state.Messages[key]; !raw {
			t.Errorf("preload cached a read error under public key %q", key)
		}
	}
	if len(state.evidence.values) != len(state.Messages) {
		t.Fatalf("preload cached %d raw messages, want %d", len(state.evidence.values), len(state.Messages))
	}
}
