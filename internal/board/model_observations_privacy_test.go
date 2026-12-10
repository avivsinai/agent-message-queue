package board

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// Native evidence stays available to the acquisition without becoming part
// of the public Model that embeds UsageView or the serialized usage face.
func TestNativeModelObservationsDoNotLeakIntoPublicModel(t *testing.T) {
	id := "planted-model-observation-id"
	view := WithUsage(Model{}, usage.Report{}, nil).Usage
	view.modelObservations = []usage.ModelObservation{{
		Session: "team", Handle: "worker", Harness: "claude", ConversationID: id,
		At: time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC), Model: "claude-opus-4-5",
	}}
	for _, value := range []any{Model{Usage: view}, view} {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(id)) || bytes.Contains(data, []byte(`"model_observations"`)) {
			t.Fatalf("private observation leaked into public JSON: %s", data)
		}
	}
	if got := view.ModelObservations(); len(got) != 1 || got[0].ConversationID != id {
		t.Fatalf("native evidence was discarded instead of retained privately: %#v", got)
	}
}
