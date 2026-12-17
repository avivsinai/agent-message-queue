package displayid

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const testMessageID = "2026-01-02T03-04-05.006Z_pid123_abcd1234"

var testAlias = fmt.Sprintf("OR-%04d", 12)
var testSecondAlias = fmt.Sprintf("OR-%04d", 13)
var testLongAlias = fmt.Sprintf("OR-%05d", 12)
var testHugeAlias = fmt.Sprintf("OR-%s", strings.Repeat("9", 30))

func TestAliasResolutionIncludesRecordRoot(t *testing.T) {
	index, err := Decode([]byte(`{
		"schema":1,
		"import_pending":false,
		"next":{"owner_record":13,"question":13,"standing_order":4},
		"aliases":{
			"owner_record":{"` + testAlias + `":{"root":"base","id":"` + testMessageID + `"}},
			"question":{"N12":{"root":"session/work","id":"` + testMessageID + `"}},
			"standing_order":{}
		}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"OR-12", testAlias, testLongAlias} {
		target, err := index.Resolve(KindOwnerRecord, value)
		if err != nil || target.Root != "base" || target.ID != testMessageID {
			t.Fatalf("Resolve(%q) = %#v, %v", value, target, err)
		}
	}
	if alias, found, err := index.Lookup(KindOwnerRecord, Target{Root: "base", ID: testMessageID}); err != nil || !found || alias != testAlias {
		t.Fatalf("Lookup = %q, %v, %v", alias, found, err)
	}
	if alias, found, err := index.Lookup(KindOwnerRecord, Target{Root: "session/work", ID: testMessageID}); err != nil || found || alias != "" {
		t.Fatalf("copied message inherited alias: %q, %v, %v", alias, found, err)
	}
}

func TestAliasGrammarNeverFallsThrough(t *testing.T) {
	for _, value := range []string{"N01", "OR-0", "OR-+12", "OR--1", "or-12", "N１２", testHugeAlias,
		" OR-12", "\u00a0OR-12", "\u200bOR-12", "\tN12"} {
		if !AliasIntent(value) {
			t.Errorf("AliasIntent(%q) = false", value)
		}
		if _, _, _, err := Parse(value); !errors.Is(err, ErrMalformed) {
			t.Errorf("Parse(%q) error = %v, want malformed", value, err)
		}
	}
	if AliasIntent(filepath.Join("base") + "#" + testAlias) {
		t.Fatal("qualified canonical ID is alias intent")
	}
}

func TestSidecarRejectsAliasesThatChangeMeaning(t *testing.T) {
	valid := func() map[string]any {
		return map[string]any{
			"schema": 1, "import_pending": false,
			"next":    map[string]any{"owner_record": 13, "question": 1, "standing_order": 1},
			"aliases": map[string]any{"owner_record": map[string]any{}, "question": map[string]any{}, "standing_order": map[string]any{}},
		}
	}
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any)
		code   string
	}{
		{name: "padded duplicate", code: "collision", mutate: func(doc map[string]any) {
			doc["aliases"].(map[string]any)["owner_record"] = map[string]any{
				"OR-12":   map[string]any{"root": "base", "id": testMessageID},
				testAlias: map[string]any{"root": "base", "id": "other"},
			}
		}},
		{name: "one record two numbers", code: "collision", mutate: func(doc map[string]any) {
			doc["aliases"].(map[string]any)["owner_record"] = map[string]any{
				testAlias:       map[string]any{"root": "base", "id": testMessageID},
				testSecondAlias: map[string]any{"root": "base", "id": testMessageID},
			}
		}},
		{name: "qualified target", code: "unavailable", mutate: func(doc map[string]any) {
			doc["aliases"].(map[string]any)["owner_record"] = map[string]any{testAlias: map[string]any{"root": "base", "id": "base#" + testMessageID}}
		}},
		{name: "file named target", code: "unavailable", mutate: func(doc map[string]any) {
			doc["aliases"].(map[string]any)["owner_record"] = map[string]any{testAlias: map[string]any{"root": "base", "id": testMessageID + ".md"}}
		}},
		{name: "unknown schema", code: "unavailable", mutate: func(doc map[string]any) { doc["schema"] = 2 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := valid()
			tc.mutate(doc)
			data, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			_, err = Decode(data)
			if ErrorCode(err) != tc.code {
				t.Fatalf("Decode error = %v, code = %q, want %q", err, ErrorCode(err), tc.code)
			}
		})
	}
}

func TestSidecarRejectsInvalidTargetRoots(t *testing.T) {
	for _, root := range []string{"session/Work", "session/agents", "session/", "Base", "session/a/b"} {
		doc := map[string]any{
			"schema": 1, "import_pending": false,
			"next":    map[string]any{"owner_record": 13, "question": 1, "standing_order": 1},
			"aliases": map[string]any{"owner_record": map[string]any{testAlias: map[string]any{"root": root, "id": testMessageID}}, "question": map[string]any{}, "standing_order": map[string]any{}},
		}
		data, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Decode(data); ErrorReason(err) != "invalid_target_root" {
			t.Errorf("root %q error = %v", root, err)
		}
	}
}

func TestSidecarRejectsFoldedAndRepeatedKeys(t *testing.T) {
	target := `{"root":"base","id":"` + testMessageID + `"}`
	for _, data := range []string{
		`{"schema":1,"import_pending":false,"next":{"owner_record":13,"question":1,"standing_order":1},"aliases":{"owner_record":{"` + testAlias + `":` + target + `,"` + testAlias + `":` + target + `},"question":{},"standing_order":{}}}`,
		`{"schema":1,"import_pending":false,"next":{"owner_record":13,"question":1,"standing_order":1},"aliases":{"owner_record":{},"question":{},"standing_order":{}},"Aliases":{"owner_record":{},"question":{},"standing_order":{}}}`,
	} {
		if _, err := Decode([]byte(data)); ErrorCode(err) != "unavailable" {
			t.Errorf("Decode error = %v", err)
		}
	}
}

func TestSidecarRequiresNextAboveAllocatedNumbers(t *testing.T) {
	data := []byte(`{"schema":1,"import_pending":false,"next":{"owner_record":12,"question":1,"standing_order":1},"aliases":{"owner_record":{"` + testAlias + `":{"root":"base","id":"` + testMessageID + `"}},"question":{},"standing_order":{}}}`)
	if _, err := Decode(data); ErrorReason(err) != "invalid_counter" {
		t.Fatalf("counter error = %v", err)
	}
}

func TestSidecarReadsEmptyReservedRangeAndLaterSchemaOneFields(t *testing.T) {
	index, err := Decode([]byte(`{
		"schema":1,
		"import_pending":true,
		"import_batch":{"sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","max":{"owner_record":0,"question":0,"standing_order":0},"reserved_at":"2026-01-02T03:04:05Z"},
		"next":{"owner_record":1,"question":1,"standing_order":1},
		"aliases":{"owner_record":{},"question":{},"standing_order":{}},
		"later_field":{"ignored":true}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := index.Resolve(KindOwnerRecord, "OR-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty reservation Resolve error = %v", err)
	}
}

func TestLoadDoesNotCreateState(t *testing.T) {
	rootPath := t.TempDir()
	if err := fsq.EnsureRootDirs(rootPath); err != nil {
		t.Fatal(err)
	}
	root := openDisplayRoot(t, rootPath)
	if _, err := Load(root); ErrorCode(err) != "unavailable" || ErrorReason(err) != "not_initialized" {
		t.Fatalf("missing sidecar error = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(rootPath, SidecarLockPath)); !os.IsNotExist(err) {
		t.Fatalf("reader created lock: %v", err)
	}
}

func openDisplayRoot(t *testing.T, path string) *fsq.DeliveryRoot {
	t.Helper()
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(path, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root
}
