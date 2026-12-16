package board

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// Regression test for the floor-notice timeout: replaying a held index that is
// one generation old must not re-read the evidence of every unchanged row.
// With N unchanged rows plus one new row, only the new row's evidence is
// opened; the reused result must equal a from-scratch cold read in every field.
func TestReplayWatchStateReusesVerifiedRows(t *testing.T) {
	ctx := t.Context()
	store, _ := acquisitionTestStore(t)
	base, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const unchanged = 5
	if base.Messages == nil {
		base.Messages = map[string]Message{}
	}
	if base.Observations == nil {
		base.Observations = map[string]MessageObservation{}
	}
	writeMsg := func(id string) Message {
		entry := thread.Entry{ID: id, Thread: "work", From: "worker", To: []string{"user"},
			Subject: "Subject " + id, Body: "body " + id, Kind: "question",
			Created: time.Unix(100, 0).UTC().Format(time.RFC3339Nano)}
		blob, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		hash := evidenceDigest(blob)
		msg := MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, hash)
		msg.Derived = derivedFromEntry(entry)
		if _, err := store.saveEvidence(ctx, [][]byte{blob}, nil); err != nil {
			t.Fatal(err)
		}
		msg.Body = ""
		base.Messages[msg.Key] = msg
		base.Observations[msg.Key] = MessageObservation{FirstSeen: time.Unix(10, 0).UTC()}
		return msg
	}
	oldKeys := make([]string, 0, unchanged)
	for i := 0; i < unchanged; i++ {
		m := writeMsg("m" + string(rune('a'+i)))
		oldKeys = append(oldKeys, m.Key)
	}
	raw, err := snapshotBytes(&base)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Dir, "snapshot.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	// Empty journal: base only.
	if err := os.WriteFile(filepath.Join(store.Dir, journalName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	held, err := store.ReadWatchState(ctx, Snapshot{})
	if err != nil {
		t.Fatalf("cold read: %v", err)
	}
	if held.watch == nil {
		t.Fatal("cold read did not build a watch index")
	}

	// Add one new row through the journal so the held index is one generation old.
	newEntry := thread.Entry{ID: "mnew", Thread: "work", From: "worker", To: []string{"user"},
		Subject: "Subject new", Body: "body new", Kind: "question",
		Created: time.Unix(100, 0).UTC().Format(time.RFC3339Nano)}
	newBlob, err := json.Marshal(newEntry)
	if err != nil {
		t.Fatal(err)
	}
	newHash := evidenceDigest(newBlob)
	if _, err := store.saveEvidence(ctx, [][]byte{newBlob}, nil); err != nil {
		t.Fatal(err)
	}
	newMsg := MessageFromEntry(store.BaseRoot, store.BaseRoot, "", newEntry, newHash)
	newMsg.Body = ""
	newRaw, err := json.Marshal(newMsg)
	if err != nil {
		t.Fatal(err)
	}
	gen, err := json.Marshal(base.Generation + 1)
	if err != nil {
		t.Fatal(err)
	}
	record := journalRecord{Generation: base.Generation + 1, Ops: []journalOp{
		{Path: []string{"generation"}, Value: gen},
		{Path: []string{"messages", newMsg.Key}, Value: newRaw},
		{Path: []string{"message_observations", newMsg.Key}, Value: json.RawMessage(`{"first_seen":"1970-01-01T00:00:10Z"}`)},
	}}
	line, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Dir, journalName), append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	// Remove every unchanged row's evidence: a correct replay reuses the held
	// rows and never opens them. Only the new row's evidence remains.
	for _, key := range oldKeys {
		m := base.Messages[key]
		if err := os.Remove(filepath.Join(store.Dir, "evidence", m.EvidenceHash+".json")); err != nil {
			t.Fatal(err)
		}
	}

	reused, err := store.ReadWatchState(ctx, held)
	if err != nil {
		t.Fatalf("replay with held index opened an unchanged row's evidence: %v", err)
	}
	if reused.Generation != record.Generation {
		t.Fatalf("reused generation %d, want %d", reused.Generation, record.Generation)
	}
	// The new row must have been verified from its evidence. HistoryMeta
	// exposes only the listing subset (no Subject), so compare those fields.
	meta, ok := reused.HistoryMeta(newMsg.Key)
	if !ok || meta.EvidenceHash != newHash || meta.Thread != "work" || meta.ID != "mnew" {
		t.Fatalf("new row metadata = %+v, present %v", meta, ok)
	}
	// Every unchanged row must still be present with identical metadata.
	for _, key := range oldKeys {
		want := base.Messages[key]
		got, ok := reused.HistoryMeta(key)
		if !ok || got.EvidenceHash != want.EvidenceHash || got.Thread != want.Thread || got.ID != want.ID {
			t.Fatalf("unchanged row %s = %+v, present %v; want %+v", key, got, ok, want)
		}
	}

	// A from-scratch cold read with all evidence present must equal the reuse.
	for _, key := range oldKeys {
		m := base.Messages[key]
		entry := thread.Entry{ID: m.ID, Thread: m.Thread, From: m.From, To: m.To,
			Subject: m.Subject, Body: "body " + m.ID, Kind: m.Kind, Created: m.Created}
		blob, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.saveEvidence(ctx, [][]byte{blob}, nil); err != nil {
			t.Fatal(err)
		}
	}
	cold, err := store.ReadWatchState(ctx, Snapshot{})
	if err != nil {
		t.Fatalf("cold read after restore: %v", err)
	}
	if cold.Generation != reused.Generation || cold.watch.messageCount != reused.watch.messageCount {
		t.Fatalf("cold gen %d count %d; reused gen %d count %d", cold.Generation, cold.watch.messageCount, reused.Generation, reused.watch.messageCount)
	}
	// Full-field fidelity: every row the reuse produced must equal the cold
	// read's row, including fields the bodyless index does not list. HistoryLoad
	// re-reads evidence, so both snapshots must yield identical full messages.
	for _, key := range append(append([]string{}, oldKeys...), newMsg.Key) {
		gotReuse, err := reused.HistoryLoad(ctx, key)
		if err != nil {
			t.Fatalf("reuse HistoryLoad %s: %v", key, err)
		}
		gotCold, err := cold.HistoryLoad(ctx, key)
		if err != nil {
			t.Fatalf("cold HistoryLoad %s: %v", key, err)
		}
		gotReuse.Body, gotCold.Body = "", ""
		gotReuse.bodyReleased, gotCold.bodyReleased = false, false
		if !reflect.DeepEqual(gotReuse, gotCold) {
			t.Fatalf("row %s differs reuse vs cold:\nreuse=%+v\ncold =%+v", key, gotReuse, gotCold)
		}
	}
}

// A changed row must NOT be reused: if the same key keeps its evidence_hash but
// alters another field, the reuse guard must fall back to the full evidence
// read, which detects the tamper.
func TestReplayWatchStateRejectsTamperedRow(t *testing.T) {
	ctx := t.Context()
	store, _ := acquisitionTestStore(t)
	base, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	entry := thread.Entry{ID: "m", Thread: "work", From: "worker", To: []string{"user"},
		Subject: "Real", Body: "body", Kind: "question", Created: time.Unix(100, 0).UTC().Format(time.RFC3339Nano)}
	blob, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	hash := evidenceDigest(blob)
	msg := MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, hash)
	if _, err := store.saveEvidence(ctx, [][]byte{blob}, nil); err != nil {
		t.Fatal(err)
	}
	if base.Messages == nil {
		base.Messages = map[string]Message{}
	}
	if base.Observations == nil {
		base.Observations = map[string]MessageObservation{}
	}
	msg.Body = ""
	base.Messages[msg.Key] = msg
	base.Observations[msg.Key] = MessageObservation{FirstSeen: time.Unix(10, 0).UTC()}
	raw, err := snapshotBytes(&base)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Dir, "snapshot.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Dir, journalName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	held, err := store.ReadWatchState(ctx, Snapshot{})
	if err != nil {
		t.Fatal(err)
	}
	// Tamper: same evidence_hash, different subject, via the journal.
	gen, err := json.Marshal(base.Generation + 1)
	if err != nil {
		t.Fatal(err)
	}
	record := journalRecord{Generation: base.Generation + 1, Ops: []journalOp{
		{Path: []string{"generation"}, Value: gen},
		{Path: []string{"messages", msg.Key, "subject"}, Value: json.RawMessage(`"Tampered"`)},
	}}
	line, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Dir, journalName), append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReadWatchState(ctx, held); err == nil {
		t.Fatal("tampered row was reused without evidence verification")
	}
}
