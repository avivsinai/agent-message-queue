package board

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// A watch verifies the effective row, including nested journal edits, and
// its retained generation is valid only for the exact published bytes.
func TestReadWatchStateVerifiesEffectiveJournalRows(t *testing.T) {
	ctx := t.Context()
	store, _ := acquisitionTestStore(t)
	base, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	entry := thread.Entry{ID: "ask", Thread: "work", From: "worker", To: []string{"user"}, Subject: "Review", Body: "Review the change", Kind: "question"}
	blob, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	hash := evidenceDigest(blob)
	msg := MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, hash)
	if _, err := store.saveEvidence(ctx, [][]byte{blob}, nil); err != nil {
		t.Fatal(err)
	}
	msg.Subject = "before journal replay"
	base.Messages[msg.Key] = msg
	base.Observations = map[string]MessageObservation{msg.Key: {FirstSeen: time.Unix(10, 0).UTC()}}
	raw, err := snapshotBytes(&base)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Dir, "snapshot.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	gen, err := json.Marshal(base.Generation + 1)
	if err != nil {
		t.Fatal(err)
	}
	record := journalRecord{Generation: base.Generation + 1, Ops: []journalOp{
		{Path: []string{"generation"}, Value: gen},
		{Path: []string{"message_observations", msg.Key, "bootstrap"}, Value: json.RawMessage("true")},
		{Path: []string{"messages", msg.Key, "subject"}, Value: json.RawMessage(`"Review"`)},
	}}
	writeJournal := func() {
		t.Helper()
		line, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(store.Dir, journalName), append(line, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeJournal()
	state, err := store.ReadWatchState(ctx, Snapshot{})
	if err != nil {
		t.Fatal(err)
	}
	if state.Generation != record.Generation || state.watch == nil || state.Messages != nil || state.Observations != nil {
		t.Fatalf("generation %d, compact %v, retained %d messages and %d observations", state.Generation, state.watch != nil, len(state.Messages), len(state.Observations))
	}
	meta, ok := state.HistoryMeta(msg.Key)
	if !ok || meta.Thread != entry.Thread || meta.EvidenceHash != hash || meta.Body != "" {
		t.Fatalf("watch message metadata = %+v, present %v", meta, ok)
	}
	if obs, ok := state.watch.observation(msg.Key); !ok || !obs.Bootstrap || !obs.FirstSeen.Equal(base.Observations[msg.Key].FirstSeen) {
		t.Fatalf("watch observation = %+v, present %v", obs, ok)
	}
	record.Ops[2].Value = json.RawMessage(`"Unverified"`)
	writeJournal()
	if _, err := store.ReadWatchState(ctx, state); err == nil || !strings.Contains(err.Error(), "message evidence does not match snapshot") {
		t.Fatalf("read changed journal with retained generation: %v", err)
	}
}
