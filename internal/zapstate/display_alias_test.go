package zapstate

import (
	"bytes"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/displayid"
)

func TestDisplayAliasSizeFitsArchiveMetadata(t *testing.T) {
	if displayid.MaxSidecarSize > MaxMetadata {
		t.Fatalf("alias size %d exceeds archive metadata %d", displayid.MaxSidecarSize, MaxMetadata)
	}
}

func TestDisplayAliasSidecarRoundTripsThroughArchive(t *testing.T) {
	data := []byte(`{"schema":1,"import_pending":false,"next":{"owner_record":13,"question":1,"standing_order":1},"aliases":{"owner_record":{},"question":{},"standing_order":{}}}`)
	root := Root{Key: "base", Namespace: "/queue"}
	entry, err := Classify(root, "meta/display-aliases.json", data)
	if err != nil || entry.Class != "display_alias" {
		t.Fatalf("Classify = %#v, %v", entry, err)
	}
	manifest := Manifest{Schema: Schema, Env: "work", Incarnation: "one", Roots: []Root{root}, Entries: []Entry{entry}}
	var archive bytes.Buffer
	if _, err := Write(&archive, &manifest, func(e Entry) ([]byte, error) { return data, nil }, Classify); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if _, _, err := Read(&archive, nil, Classify); err != nil {
		t.Fatalf("Read: %v", err)
	}
}

func TestDisplayAliasSidecarIsBaseOnly(t *testing.T) {
	data := []byte(`{"schema":1,"import_pending":false,"next":{"owner_record":1,"question":1,"standing_order":1},"aliases":{"owner_record":{},"question":{},"standing_order":{}}}`)
	if _, err := Classify(Root{Key: "session/work"}, "meta/display-aliases.json", data); err == nil {
		t.Fatal("session sidecar was accepted")
	}
}
