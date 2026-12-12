package board

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// The staged watch base is a drop-in v3 snapshot, including legacy fields
// recovered from evidence, current copy lists and observations in key order.
func TestWatchBaseMatchesPublishedSnapshot(t *testing.T) {
	ctx := t.Context()
	store, _ := acquisitionTestStore(t)
	state, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const created = "2026-12-01T12:00:00Z"
	when, err := time.Parse(time.RFC3339, created)
	if err != nil {
		t.Fatal(err)
	}
	var added Message
	for _, id := range []string{"z", "m<", "r", "a"} {
		entry := thread.Entry{ID: id, Thread: "task", From: "lead", To: []string{"builder"}, Kind: "todo", Created: created,
			Body: "Ship the change.", Subject: "Publish <&>", Notify: "passive", ReplyBy: created, NewsBy: created}
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		m := MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, evidenceDigest(raw))
		if _, err = store.writeFile(filepath.Join("evidence", m.EvidenceHash+".json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		m.Derived = derivedFromEntry(entry)
		m.Body = ""
		switch id {
		case "m<": // Legacy writer omitted optional evidence fields.
			m.Derived, m.Notify, m.ReplyBy, m.NewsBy = nil, "", "", ""
		case "a":
			added = m
			continue
		}
		state.Messages[m.Key] = m
	}
	state.Observations = map[string]MessageObservation{store.BaseRoot + "#z": {FirstSeen: when, Bootstrap: true}}
	base, err := snapshotBytes(&state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.writeFile("snapshot.json", append(base, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	addedBytes, err := json.Marshal(added)
	if err != nil {
		t.Fatal(err)
	}
	gen, err := json.Marshal(state.Generation + 1)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := json.Marshal(journalRecord{Generation: state.Generation + 1, Ops: []journalOp{
		{Path: []string{"generation"}, Value: gen},
		{Path: []string{"messages", added.Key}, Value: addedBytes},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.writeFile(journalName, append(rec, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	full, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	held, err := store.ReadWatchState(ctx, Snapshot{})
	if err != nil {
		t.Fatal(err)
	}
	updated := full.Messages[store.BaseRoot+"#r"]
	updated.Copies = []MessageCopy{{Root: store.BaseRoot, Agents: []string{}}}
	held.Messages = map[string]Message{updated.Key: updated}
	full.Messages[updated.Key] = updated
	o := MessageObservation{FirstSeen: when.Add(time.Nanosecond), AttemptFingerprint: "<&>"}
	held.Observations = map[string]MessageObservation{added.Key: o, store.BaseRoot + "#z": o}
	for key, obs := range held.Observations {
		full.Observations[key] = obs
	}
	held.Generation++
	full.Generation++

	path, digest, size, err := store.watchBaseFile(ctx, &held)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want, err := snapshotBytes(&full)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, append(want, '\n')) {
		t.Fatalf("compacted base differs from full v3 publication\n got %s\nwant %s", got, want)
	}
	for key, m := range full.Messages {
		m.Body = ""
		row, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		span := held.compactSpans[key]
		off, n := int(span.off), int(span.length)
		if off < 0 || off > len(got) || n != len(row) || n > len(got)-off || !bytes.Equal(got[off:off+n], row) {
			t.Fatalf("staged span for %q does not name its canonical row", key)
		}
	}
	if digest != sha256.Sum256(got) || size != int64(len(got)) || filepath.Dir(path) != store.Dir {
		t.Fatal("staged base path, size or digest does not identify its file")
	}
}
