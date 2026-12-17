package zapstate

import (
	"bytes"
	"testing"
)

func TestDisplayAliasSidecarArchiveRules(t *testing.T) {
	data := []byte(`{"schema":1,"aliases":{"owner_record":{},"standing_order":{}}}`)
	t.Run("round trip", func(t *testing.T) {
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
	})
	t.Run("base only", func(t *testing.T) {
		if _, err := Classify(Root{Key: "session/work"}, "meta/display-aliases.json", data); err == nil {
			t.Fatal("session sidecar was accepted")
		}
	})
}
