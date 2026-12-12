package edge

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

type indexWrites struct {
	bytes.Buffer
	largest int
}

func (w *indexWrites) Write(p []byte) (int, error) {
	w.largest = max(w.largest, len(p))
	return w.Buffer.Write(p)
}

// The floor watcher buffered the entire history file map twice per update.
func TestHistoryIndexStreamsFilesInWireOrder(t *testing.T) {
	index := HistoryIndex{Schema: 1, Revision: 42, Pending: true, Recovery: &HistoryRecovery{}, Files: map[string]HistoryFile{
		"z\n": {Harness: "pi", Session: strings.Repeat("a", 4096)},
		"a&":  {Harness: "codex", Session: strings.Repeat("b", 4096)},
	}}
	var want bytes.Buffer
	if err := json.NewEncoder(&want).Encode(index); err != nil {
		t.Fatal(err)
	}
	var got indexWrites
	if err := WriteHistoryIndex(&got, index); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(want.Bytes(), got.Bytes()) {
		t.Fatal("streamed history index differs from the JSON wire format")
	}
	if got.largest >= want.Len() {
		t.Fatalf("buffered the entire %d-byte index", want.Len())
	}
}
