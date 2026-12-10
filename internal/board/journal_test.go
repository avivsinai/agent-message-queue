package board

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// A journal of leaf changes replays to the published document: keys added
// and removed, arrays edited in place or resized, scalars replaced.
func TestJournalReplaysToThePublishedDocument(t *testing.T) {
	gens := []string{
		`{"generation":1,"messages":{"a":{"subject":"x","to":["p","q"]},"b":{"subject":"y"}},"input":{"results":[{"name":"beads","observed_at":"t1","items":[1,2]}]}}`,
		`{"generation":2,"messages":{"a":{"subject":"x","to":["p","r"]},"c":{"subject":"z"}},"input":{"results":[{"name":"beads","observed_at":"t2","items":[1,2,3]}]}}`,
		`{"generation":3,"messages":{"a":{"subject":"x2","to":"p"}},"input":{"results":[]},"floor":"t0"}`,
	}
	var records []journalRecord
	for i := 1; i < len(gens); i++ {
		ops, err := diffRaw(json.RawMessage(gens[i-1]), json.RawMessage(gens[i]), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		records = append(records, journalRecord{Generation: uint64(i + 1), Ops: ops})
	}
	got, err := replayJournal(json.RawMessage(gens[0]), 1, records)
	if err != nil {
		t.Fatal(err)
	}
	var a, b any
	if err := json.Unmarshal(got, &a); err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal([]byte(gens[2]), &b)
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("replayed %s, want %s", got, gens[2])
	}
}

// Review of the disk bounds: compaction moved journal.jsonl away before the
// new base was written, so a crash there read back an older generation.
func TestCompactionCrashBeforeNewBaseKeepsPublishedGeneration(t *testing.T) {
	store := Store{Dir: t.TempDir()}
	gens := []string{`{"schema":"s","generation":1,"n":1}`, `{"schema":"s","generation":2,"n":2}`, `{"schema":"s","generation":3,"n":3}`}
	var journal []byte
	for i := 1; i < len(gens); i++ {
		ops, err := diffRaw(json.RawMessage(gens[i-1]), json.RawMessage(gens[i]), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		line, _ := json.Marshal(journalRecord{Generation: uint64(i + 1), Ops: ops})
		journal = append(append(journal, line...), '\n')
	}
	if err := os.WriteFile(filepath.Join(store.Dir, "snapshot.json"), []byte(gens[0]+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Dir, journalName), journal, 0o600); err != nil {
		t.Fatal(err)
	}
	// The crash point: the recovery copy is kept, the new base is not written.
	if err := store.keepBackup(); err != nil {
		t.Fatal(err)
	}
	backup := Store{Dir: t.TempDir()}
	for from, to := range map[string]string{"snapshot.backup.json": "snapshot.json", backupJournalName: journalName} {
		data, err := os.ReadFile(filepath.Join(store.Dir, from))
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(backup.Dir, to), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, s := range map[string]Store{"published": store, "recovery copy": backup} {
		doc, err := s.readPendingDocument()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var got struct{ Generation uint64 }
		if err = json.Unmarshal(doc.data, &got); err != nil || got.Generation != 3 {
			t.Fatalf("%s reads generation %d (%v), want 3", name, got.Generation, err)
		}
	}
}

// Review of the board's idle disk cost: every refresh restamped each source
// fact's observed_at and wrote back every source item list whose length
// changed, so an idle refresh journaled the facts and lists again.
func TestIdleCommitWritesOnlyWhatChanged(t *testing.T) {
	home := t.TempDir()
	goal := Item{Ref: Ref{Kind: "codex-goal", ID: "119f0000-0000-4000-8000-000000000001"}, Container: "019f0000-0000-7000-8000-000000000001", Namespace: home, Title: "Deliver Codex goal", State: StateActive, Structural: true}
	obligation := func(id string) Item {
		return Item{Ref: Ref{Kind: "amq-obligation", ID: id}, Title: "Answer " + id, State: StateRequested, Structural: true}
	}
	refresh := func(at time.Time, complete bool, obligations ...Item) Input {
		return Input{Results: []NamedResult{
			{Name: "codex-goals", Result: Result{Status: StatusOK, ObservedAt: at, Items: []Item{goal}, NativeScopes: map[string]NativeScope{home: {Complete: complete}}}},
			{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: at, Items: obligations}},
		}}
	}
	unreported := func(in Input) Input {
		in.Results[0].Result.Items = nil
		return in
	}
	first := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	later := first.Add(time.Minute)
	last := later.Add(time.Minute)
	for _, row := range []struct {
		name string
		// The last refresh is the one checked; checked is the fact's
		// expected "checked" time after it.
		refreshes []Input
		checked   time.Time
		// factChanged allows the last refresh to change the fact;
		// reportChanged rows change the source's report, so any write is
		// allowed and only the checked time is asserted.
		factChanged, reportChanged bool
	}{
		{name: "unchanged fact in a complete scope", refreshes: []Input{refresh(first, true), refresh(later, true)}, checked: later},
		{name: "unchanged fact in an incomplete scope", refreshes: []Input{refresh(first, false), refresh(later, false)}, checked: later, factChanged: true},
		{name: "one item removed", refreshes: []Input{refresh(first, true, obligation("a"), obligation("b")), refresh(later, true, obligation("b"))}, checked: later},
		// Review of the derived checked time: a fact checked by a complete
		// result fell back to its first report once no result showed it.
		{name: "last check kept when a complete scope drops the fact", refreshes: []Input{refresh(first, true), refresh(later, true), unreported(refresh(last, true))}, checked: later, reportChanged: true},
		{name: "last check kept when an incomplete scope omits the fact", refreshes: []Input{refresh(first, true), refresh(later, true), unreported(refresh(last, false))}, checked: later, reportChanged: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			base := t.TempDir()
			identity, err := fsq.StableTreeIdentity(base)
			if err != nil {
				t.Fatal(err)
			}
			store, err := NewStore(base, identity, "host-test")
			if err != nil {
				t.Fatal(err)
			}
			if err = store.Init(ctx); err != nil {
				t.Fatal(err)
			}
			initial, err := store.Read()
			if err != nil {
				t.Fatal(err)
			}
			for _, in := range row.refreshes[:len(row.refreshes)-1] {
				if err = store.Commit(ctx, Acquisition{ProjectID: initial.ProjectID, Input: in}); err != nil {
					t.Fatal(err)
				}
			}
			before, err := store.readPendingDocument()
			if err != nil {
				t.Fatal(err)
			}
			if err = store.Commit(ctx, Acquisition{ProjectID: initial.ProjectID, Input: row.refreshes[len(row.refreshes)-1]}); err != nil {
				t.Fatal(err)
			}
			after, err := store.readPendingDocument()
			if err != nil {
				t.Fatal(err)
			}
			ops, err := diffRaw(before.data, after.data, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, op := range ops {
				p := op.Path
				clock := p[0] == "generation" || p[0] == "published_at" || p[0] == "facts_digest" || p[0] == "message_observations" ||
					len(p) == 5 && p[0] == "input" && p[1] == "Results" && p[3] == "Result" && p[4] == "ObservedAt" ||
					row.factChanged && p[0] == "source_facts"
				if !clock && !row.reportChanged {
					t.Fatalf("idle refresh rewrote %v", p)
				}
			}
			state, err := store.Read()
			if err != nil {
				t.Fatal(err)
			}
			if got := state.Catalogue()[0].Facts[0].ObservedAt; !got.Equal(row.checked) {
				t.Fatalf("fact reads as checked at %v, want %v", got, row.checked)
			}
		})
	}
}

// Non-empty journal reads decode directly into Snapshot without a duplicate
// full-document encode/decode, while preserving raw JSON field-presence,
// validity, and size-bound semantics.
func TestDirectJournalReplayMatchesRawSemantics(t *testing.T) {
	baseJSON := `{
  "schema": "amq/board-state/v3",
  "base_root": "/q",
  "base_root_id": "id-1",
  "project_id": "proj-1",
  "host_id": "host-1",
  "generation": 1,
  "messages": {
    "untouched": {"key": "untouched", "id": "u1", "subject": "keep"},
    "edited": {"key": "edited", "id": "e1", "subject": "", "unknown_raw": 42},
    "removed": {"key": "removed", "id": "r1", "subject": "bye"}
  },
  "message_observations": {
    "untouched": {"first_seen_at": "2026-01-01T00:00:00Z"},
    "edited": {"first_seen_at": "2026-01-01T00:00:00Z"}
  },
  "source_facts": {
    "f1": {"fact": {"title": "old"}}
  },
  "tasks": {
    "t1": {"id": "t1", "title": "task 1", "aliases": [], "attachments": []}
  },
  "admission_anchors": {},
  "aliases": {},
  "dismissed": {},
  "action_cancelled": {},
  "withdrawal_adoptions": {},
  "input": {"Results": [{"Name": "amq", "Result": {"Status": "ok"}}]}
}`
	records := []journalRecord{
		{
			Generation: 2,
			Ops: []journalOp{
				{Path: []string{"generation"}, Value: json.RawMessage(`2`)},
				// Deleting both a present zero-valued field and an unknown raw
				// field must succeed (typed replay broke raw field presence).
				{Path: []string{"messages", "edited", "subject"}, Delete: true},
				{Path: []string{"messages", "edited", "unknown_raw"}, Delete: true},
				{Path: []string{"messages", "removed"}, Delete: true},
				{Path: []string{"messages", "added"}, Value: json.RawMessage(`{"key":"added","id":"a1","subject":"new"}`)},
				{Path: []string{"source_facts", "f1", "fact", "title"}, Value: json.RawMessage(`"updated"`)},
				{Path: []string{"input", "Results", "0", "Name"}, Value: json.RawMessage(`"beads"`)},
			},
		},
		{
			Generation: 3,
			Ops: []journalOp{
				{Path: []string{"generation"}, Value: json.RawMessage(`3`)},
				{Path: []string{"messages", "edited", "subject"}, Value: json.RawMessage(`"restored"`)},
				{Path: []string{"tasks", "t2"}, Value: json.RawMessage(`{"id":"t2","title":"added task","aliases":[],"attachments":[]}`)},
			},
		},
	}
	var journalBuf []byte
	for _, r := range records {
		line, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		journalBuf = append(append(journalBuf, line...), '\n')
	}

	raw := rawPublication{base: []byte(baseJSON), journal: journalBuf}
	content := raw.content()
	docRaw, err := raw.document(content, true)
	if err != nil {
		t.Fatalf("raw replay: %v", err)
	}
	var want Snapshot
	if err := json.Unmarshal(docRaw.data, &want); err != nil {
		t.Fatalf("unmarshal raw replay: %v", err)
	}
	docFast, err := raw.document(content, false)
	if err != nil {
		t.Fatalf("direct replay: %v", err)
	}
	if !docFast.reuseState || docFast.data != nil || docFast.generation != 3 || docFast.base.Generation != 1 {
		t.Fatalf("direct doc metadata = reuse:%v dataLen:%d gen:%d baseGen:%d", docFast.reuseState, len(docFast.data), docFast.generation, docFast.base.Generation)
	}
	if !reflect.DeepEqual(docFast.state, want) {
		t.Fatalf("direct replay snapshot differs from raw replay:\ngot:  %+v\nwant: %+v", docFast.state, want)
	}

	// Present empty journal reuses decoded base while preserving journal hash.
	emptyRaw := rawPublication{base: []byte(baseJSON), journal: []byte{}}
	emptyDoc, err := emptyRaw.document(emptyRaw.content(), false)
	if err != nil || !emptyDoc.reuseState || emptyDoc.generation != 1 {
		t.Fatalf("present empty journal = reuse:%v gen:%d err:%v", emptyDoc.reuseState, emptyDoc.generation, err)
	}

	// Fail-closed parity on invalid ops, malformed raw JSON, and size bounds.
	badCases := []struct {
		name      string
		base      string
		records   []journalRecord
		sizeLimit int
	}{
		{
			name: "delete missing nested key in selective map",
			base: baseJSON,
			records: []journalRecord{{Generation: 2, Ops: []journalOp{
				{Path: []string{"messages", "edited", "no_such_field"}, Delete: true},
			}}},
		},
		{
			name: "delete missing top-level map key",
			base: baseJSON,
			records: []journalRecord{{Generation: 2, Ops: []journalOp{
				{Path: []string{"messages", "missing"}, Delete: true},
			}}},
		},
		{
			name: "path crosses scalar",
			base: baseJSON,
			records: []journalRecord{{Generation: 2, Ops: []journalOp{
				{Path: []string{"messages", "edited", "subject", "deep"}, Value: json.RawMessage(`1`)},
			}}},
		},
		{
			name: "invalid array index",
			base: baseJSON,
			records: []journalRecord{{Generation: 2, Ops: []journalOp{
				{Path: []string{"input", "Results", "9"}, Value: json.RawMessage(`{}`)},
			}}},
		},
		{
			name: "generation gap",
			base: baseJSON,
			records: []journalRecord{{Generation: 3, Ops: []journalOp{
				{Path: []string{"generation"}, Value: json.RawMessage(`3`)},
			}}},
		},
		{
			name: "empty op value",
			base: baseJSON,
			records: []journalRecord{{Generation: 2, Ops: []journalOp{
				{Path: []string{"generation"}},
			}}},
		},
		{
			name: "corrupt untouched map entry",
			base: `{"schema":"amq/board-state/v3","generation":1,"messages":{"bad":{oops},"ok":{"key":"ok"}}}`,
			records: []journalRecord{{Generation: 2, Ops: []journalOp{
				{Path: []string{"messages", "ok", "subject"}, Value: json.RawMessage(`"x"`)},
			}}},
		},
		{
			name: "corrupt overwritten map entry",
			base: `{"schema":"amq/board-state/v3","generation":1,"messages":{"bad":{oops}}}`,
			records: []journalRecord{{Generation: 2, Ops: []journalOp{
				{Path: []string{"messages", "bad"}, Value: json.RawMessage(`{"key":"bad"}`)},
			}}},
		},
		{
			name:      "replayed size exceeds limit",
			base:      baseJSON,
			records:   records[:1],
			sizeLimit: 100,
		},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, _, err := replayJournalSnapshot([]byte(tc.base), tc.records, tc.sizeLimit); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}

	// Regression (PR #2226 review): case-colliding top-level aliases (including
	// aliases introduced by journal ops) and duplicate map entries whose
	// superseded value has another JSON type must match raw byte replay.
	for _, tc := range []struct {
		name, base, journal string
	}{
		{
			name:    "case variants in base",
			base:    `{"generation":1,"MESSAGES":{"old":{"subject":"one"}},"messages":{"new":{"subject":"two"}}}`,
			journal: "{\"generation\":2,\"ops\":[{\"p\":[\"generation\"],\"v\":2},{\"p\":[\"messages\",\"new\"],\"v\":{\"subject\":\"three\"}}]}\n",
		},
		{
			name:    "unicode simple-fold variant in base",
			base:    "{\"generation\":1,\"me\u017f\u017fages\":{\"old\":{\"subject\":\"one\"}},\"messages\":{\"new\":{\"subject\":\"two\"}}}",
			journal: "{\"generation\":2,\"ops\":[{\"p\":[\"generation\"],\"v\":2},{\"p\":[\"messages\",\"new\"],\"v\":{\"subject\":\"three\"}}]}\n",
		},
		{
			name:    "case alias introduced by journal op",
			base:    `{"generation":1,"messages":{"old":{"subject":"one"}}}`,
			journal: "{\"generation\":2,\"ops\":[{\"p\":[\"generation\"],\"v\":2},{\"p\":[\"MESSAGES\"],\"v\":{\"extra\":{\"subject\":\"two\"}}}]}\n",
		},
		{
			name:    "duplicate untouched map key with superseded scalar",
			base:    `{"generation":1,"messages":{"old":42,"old":{"subject":"one"}}}`,
			journal: "{\"generation\":2,\"ops\":[{\"p\":[\"generation\"],\"v\":2},{\"p\":[\"messages\",\"new\"],\"v\":{\"subject\":\"three\"}}]}\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := rawPublication{base: []byte(tc.base), journal: []byte(tc.journal)}
			rawDoc, err := r.document(r.content(), true)
			if err != nil {
				t.Fatalf("raw replay: %v", err)
			}
			var want Snapshot
			if err := json.Unmarshal(rawDoc.data, &want); err != nil {
				t.Fatalf("unmarshal raw replay: %v", err)
			}
			directDoc, err := r.document(r.content(), false)
			if err != nil {
				t.Fatalf("direct replay: %v", err)
			}
			if !directDoc.reuseState || !reflect.DeepEqual(directDoc.state, want) {
				t.Fatalf("direct replay = reuse:%v msgs:%+v, want %+v", directDoc.reuseState, directDoc.state.Messages, want.Messages)
			}
		})
	}
}
