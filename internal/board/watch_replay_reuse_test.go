package board

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// Regression test for the floor-notice timeout: replaying a held index that is
// one generation old must not re-read the evidence of every unchanged row.
// Unchanged base and journal rows are reused; only a new row's evidence is
// opened, and the reused index must equal a from-scratch cold read in every
// field a later step uses, including refs and review-task links.
func TestReplayWatchStateReusesVerifiedRows(t *testing.T) {
	ctx := t.Context()
	store, _ := acquisitionTestStore(t)
	base, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if base.Messages == nil {
		base.Messages = map[string]Message{}
	}
	if base.Observations == nil {
		base.Observations = map[string]MessageObservation{}
	}
	writeMsg := func(entry thread.Entry) Message {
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
	mk := func(id string) thread.Entry {
		return thread.Entry{ID: id, Thread: "work", From: "worker", To: []string{"user"},
			Subject: "Subject " + id, Body: "body " + id, Kind: "question",
			Created: time.Unix(100, 0).UTC().Format(time.RFC3339Nano)}
	}
	// One plain row, one row carrying refs, one review_request with a task ref.
	plain := writeMsg(mk("mplain"))
	withRefs := mk("mrefs")
	withRefs.Refs = []string{"gh-1", "gh-2"}
	refs := writeMsg(withRefs)
	review := mk("mreview")
	review.Kind = "review_request"
	review.Context = map[string]any{"task_ref": "abc123"}
	rev := writeMsg(review)
	oldKeys := []string{plain.Key, refs.Key, rev.Key}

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
		t.Fatalf("cold read: %v", err)
	}
	if held.watch == nil {
		t.Fatal("cold read did not build a watch index")
	}

	// Journal row 1: a new message so the held index is one generation old.
	newMsg := func(id string, gen uint64) (Message, journalRecord) {
		entry := mk(id)
		blob, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		hash := evidenceDigest(blob)
		if _, err := store.saveEvidence(ctx, [][]byte{blob}, nil); err != nil {
			t.Fatal(err)
		}
		m := MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, hash)
		m.Derived = derivedFromEntry(entry)
		m.Body = ""
		mRaw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		g, err := json.Marshal(gen)
		if err != nil {
			t.Fatal(err)
		}
		rec := journalRecord{Generation: gen, Ops: []journalOp{
			{Path: []string{"generation"}, Value: g},
			{Path: []string{"messages", m.Key}, Value: mRaw},
			{Path: []string{"message_observations", m.Key}, Value: json.RawMessage(`{"first_seen":"1970-01-01T00:00:10Z"}`)},
		}}
		return m, rec
	}
	writeJournal := func(recs ...journalRecord) {
		var buf []byte
		for _, rec := range recs {
			line, err := json.Marshal(rec)
			if err != nil {
				t.Fatal(err)
			}
			buf = append(buf, append(line, '\n')...)
		}
		if err := os.WriteFile(filepath.Join(store.Dir, journalName), buf, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	j1, rec1 := newMsg("mnew", base.Generation+1)
	writeJournal(rec1)

	// Remove every unchanged row's evidence: a correct replay reuses the held
	// rows and never opens them. Only the new journal row's evidence remains.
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
	if reused.Generation != rec1.Generation {
		t.Fatalf("reused generation %d, want %d", reused.Generation, rec1.Generation)
	}

	// Extend: remove the journal row's evidence too, add one more journal row,
	// and read with the last state. The first journal row must now also be
	// reused; only the newest row's evidence is read. (RED before journal-row
	// hashes were recorded independent of baseSpan.)
	if err := os.Remove(filepath.Join(store.Dir, "evidence", j1.EvidenceHash+".json")); err != nil {
		t.Fatal(err)
	}
	j2, rec2 := newMsg("mnew2", rec1.Generation+1)
	writeJournal(rec1, rec2)
	reused2, err := store.ReadWatchState(ctx, reused)
	if err != nil {
		t.Fatalf("second replay opened an unchanged base or journal row's evidence: %v", err)
	}
	if reused2.Generation != rec2.Generation {
		t.Fatalf("second reused generation %d, want %d", reused2.Generation, rec2.Generation)
	}

	// Restore all evidence and take a from-scratch cold read at the same
	// generation for the full-field comparison.
	restore := func(entry thread.Entry) {
		blob, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.saveEvidence(ctx, [][]byte{blob}, nil); err != nil {
			t.Fatal(err)
		}
	}
	restore(mk("mplain"))
	rf := mk("mrefs")
	rf.Refs = []string{"gh-1", "gh-2"}
	restore(rf)
	rv := mk("mreview")
	rv.Kind = "review_request"
	rv.Context = map[string]any{"task_ref": "abc123"}
	restore(rv)
	restore(mk("mnew"))
	cold, err := store.ReadWatchState(ctx, Snapshot{})
	if err != nil {
		t.Fatalf("cold read after restore: %v", err)
	}

	// Compare the index content, not HistoryLoad (which re-reads evidence and
	// so cannot see a wrong reused index): HistoryMeta of every key plus the
	// refs and review-task links, reused against cold.
	if cold.Generation != reused2.Generation || cold.watch.messageCount != reused2.watch.messageCount {
		t.Fatalf("cold gen %d count %d; reused gen %d count %d", cold.Generation, cold.watch.messageCount, reused2.Generation, reused2.watch.messageCount)
	}
	allKeys := append(append([]string{}, oldKeys...), j1.Key, j2.Key)
	sort.Strings(allKeys)
	for _, key := range allKeys {
		gotMeta, ok1 := reused2.HistoryMeta(key)
		wantMeta, ok2 := cold.HistoryMeta(key)
		if ok1 != ok2 || !reflect.DeepEqual(gotMeta, wantMeta) {
			t.Fatalf("HistoryMeta %s: reused %+v (%v), cold %+v (%v)", key, gotMeta, ok1, wantMeta, ok2)
		}
	}
	// refs and review-task links must match.
	rLink := reused2.watch.cold.rows[refs.Key]
	cLink := cold.watch.cold.rows[refs.Key]
	if !reflect.DeepEqual(rLink.refs, cLink.refs) || len(rLink.refs) != 2 {
		t.Fatalf("refs link: reused %v, cold %v", rLink.refs, cLink.refs)
	}
	rRev := reused2.watch.cold.rows[rev.Key]
	cRev := cold.watch.cold.rows[rev.Key]
	if rRev.reviewTask != cRev.reviewTask || rRev.reviewTask != "bead:abc123" {
		t.Fatalf("review-task link: reused %q, cold %q", rRev.reviewTask, cRev.reviewTask)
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
	if base.Messages == nil {
		base.Messages = map[string]Message{}
	}
	if base.Observations == nil {
		base.Observations = map[string]MessageObservation{}
	}
	entry := thread.Entry{ID: "m", Thread: "work", From: "worker", To: []string{"user"},
		Subject: "Real", Body: "body", Kind: "question", Created: time.Unix(100, 0).UTC().Format(time.RFC3339Nano)}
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

// A held state that belongs to a different store directory must not be reused,
// even for a byte-identical row: the reuse guard checks directory, base root,
// and persisted tree identity before trusting the held index.
func TestReplayWatchStateIgnoresForeignHeldIndex(t *testing.T) {
	ctx := t.Context()
	store, _ := acquisitionTestStore(t)
	base, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if base.Messages == nil {
		base.Messages = map[string]Message{}
	}
	if base.Observations == nil {
		base.Observations = map[string]MessageObservation{}
	}
	entry := thread.Entry{ID: "m", Thread: "work", From: "worker", To: []string{"user"},
		Subject: "Real", Body: "body", Kind: "question", Created: time.Unix(100, 0).UTC().Format(time.RFC3339Nano)}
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
	// Point the held state at a different directory: the guard must drop the
	// held index, so removing the row's evidence forces a real read that fails.
	held.publication.directory = filepath.Join(store.Dir, "other")
	if err := os.Remove(filepath.Join(store.Dir, "evidence", hash+".json")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReadWatchState(ctx, held); err == nil {
		t.Fatal("foreign held index was reused; expected the evidence read to run and fail")
	}
}

// Defect hunt, 2026-12-17: compact watch history must retain malformed-context
// metadata, or watched boards offer actions that a full read refuses.
func TestReplayWatchStateKeepsContextError(t *testing.T) {
	store, projectID := acquisitionTestStore(t)
	entry := thread.Entry{ID: "duplicate-key", Thread: "work", From: "worker", To: []string{"user"}, Subject: "Review", Body: "Review the change", Kind: "question", ContextError: "context.decision"}
	blob, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	msg := MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, evidenceDigest(blob))
	held, err := store.PublishWatchPass(t.Context(), Acquisition{ProjectID: projectID, Messages: []Message{msg}, Evidence: [][]byte{blob}}, Snapshot{}, func() time.Time { return requestNow })
	if err != nil {
		t.Fatal(err)
	}
	before, ok := held.HistoryMeta(msg.Key)
	if !ok {
		t.Fatalf("published row missing")
	}
	if before.ContextError != entry.ContextError {
		t.Errorf("published context error = %q, want %q", before.ContextError, entry.ContextError)
	}
	replayed, err := store.ReadWatchState(t.Context(), Snapshot{})
	if err != nil {
		t.Fatal(err)
	}
	after, ok := replayed.HistoryMeta(msg.Key)
	if !ok || after.ContextError != entry.ContextError {
		t.Fatalf("replayed context error = %q, want %q", after.ContextError, entry.ContextError)
	}
}
