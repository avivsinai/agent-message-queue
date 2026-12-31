package usage

import (
	"reflect"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/usagecache"
)

func TestModelUsesNameEachIntervalOfASeat(t *testing.T) {
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	at := func(minute int) time.Time { return start.Add(time.Duration(minute) * time.Minute) }
	seat := RosterKey{Session: "team", Handle: "worker"}
	mapping := Mapping{{Harness: Codex, ID: "thread"}: seat, {Harness: Pi, ID: "fork"}: seat}

	report := Report{Accounts: []Account{{Sessions: []Session{{Harness: Codex, ID: "thread", events: []event{
		{at: at(0), model: "model-a"}, {at: at(30), model: "model-a"}, {at: at(61), model: "model-a"},
		{at: at(5), model: "model-h", nonNative: true}, {at: at(6)},
	}}}}}}
	read := report.ModelUses(mapping)

	// The fork copied the parent's response, which another seat made.
	store := historyTestStore(t)
	parent := mergeRecord("/work/parent.jsonl", Pi, "parent", "model-old", 1, at(1).UnixNano(), 1)
	fork := mergeRecord("/work/fork.jsonl", Pi, "fork", "model-old", 1, at(1).UnixNano(), 1)
	fork.File.Parent, fork.Strings = parent.Path, append(fork.Strings, "model-b")
	fork.Rows = append(fork.Rows, usagecache.HistoryRow{Hash: 2, At: at(10).UnixNano(), Refs: [3]uint32{0, 1, 3}, Counts: [5]int64{1}})
	files := map[string]usagecache.HistoryFile{}
	for _, record := range []usagecache.HistoryRecord{parent, fork} {
		if err := store.SaveRecord(record); err != nil {
			t.Fatal(err)
		}
		files[record.Path] = record.File
	}
	if err := store.SaveIndex(usagecache.HistoryIndex{Revision: 1, Files: files}); err != nil {
		t.Fatal(err)
	}
	kept, err := HistoryModelUses(store, mapping)
	if err != nil {
		t.Fatal(err)
	}

	held := ModelUses{"team/worker": {
		{Harness: Codex, ConversationID: "thread", Model: "model-a", From: at(-300), To: at(-290), Uses: 4},
		{Harness: Codex, ConversationID: "thread", Model: "model-a", From: at(-20), To: at(0), Uses: 2},
	}}
	want := ModelUses{"team/worker": {
		{Harness: Codex, ConversationID: "thread", Model: "model-a", From: at(-20), To: at(30), Uses: 2},
		{Harness: Codex, ConversationID: "thread", Model: "model-h", Subagent: true, From: at(5), To: at(5), Uses: 1},
		{Harness: Pi, ConversationID: "fork", Model: "model-b", From: at(10), To: at(10), Uses: 1},
		{Harness: Codex, ConversationID: "thread", Model: "model-a", From: at(61), To: at(61), Uses: 1},
	}}
	once := held.Merge(read, at(-60)).Merge(kept, at(-60))
	if !reflect.DeepEqual(once, want) {
		t.Fatalf("model uses = %+v, want %+v", once, want)
	}
	if again := once.Merge(kept, at(-60)).Merge(read, at(-60)); !reflect.DeepEqual(again, want) {
		t.Fatalf("model uses after the same read = %+v, want %+v", again, want)
	}
}
