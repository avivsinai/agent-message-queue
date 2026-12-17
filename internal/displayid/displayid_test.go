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
		"aliases":{
			"owner_record":{"` + testAlias + `":{"root":"base","id":"` + testMessageID + `"}},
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
	if alias, found := index.Lookup(KindOwnerRecord, Target{Root: "base", ID: testMessageID}); !found || alias != testAlias {
		t.Fatalf("Lookup = %q, %v", alias, found)
	}
	if alias, found := index.Lookup(KindOwnerRecord, Target{Root: "session/work", ID: testMessageID}); found || alias != "" {
		t.Fatalf("copied message inherited alias: %q, %v", alias, found)
	}
}

func TestAliasGrammarNeverFallsThrough(t *testing.T) {
	for _, value := range []string{"N12", "N01", "OR-0", "OR-+12", "OR--1", "or-12", "N１２", "S03", testHugeAlias,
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

func TestSidecarRejectsInvalidDocuments(t *testing.T) {
	valid := func() map[string]any {
		return map[string]any{
			"schema":  1,
			"aliases": map[string]any{"owner_record": map[string]any{}, "standing_order": map[string]any{}},
		}
	}
	tests := []struct {
		name   string
		mutate func(map[string]any)
		code   string
	}{
		{name: "padded duplicate", code: "collision", mutate: func(doc map[string]any) {
			doc["aliases"].(map[string]any)["owner_record"] = map[string]any{
				"OR-12": map[string]any{"root": "base", "id": testMessageID}, testAlias: map[string]any{"root": "base", "id": "other"}}
		}},
		{name: "one record two numbers", code: "collision", mutate: func(doc map[string]any) {
			doc["aliases"].(map[string]any)["owner_record"] = map[string]any{
				testAlias: map[string]any{"root": "base", "id": testMessageID}, testSecondAlias: map[string]any{"root": "base", "id": testMessageID}}
		}},
		{name: "one record across kinds", code: "collision", mutate: func(doc map[string]any) {
			target := map[string]any{"root": "base", "id": testMessageID}
			doc["aliases"].(map[string]any)["owner_record"] = map[string]any{testAlias: target}
			doc["aliases"].(map[string]any)["standing_order"] = map[string]any{"S3": target}
		}},
		{name: "qualified target", code: "unavailable", mutate: func(doc map[string]any) {
			doc["aliases"].(map[string]any)["owner_record"] = map[string]any{testAlias: map[string]any{"root": "base", "id": "base#" + testMessageID}}
		}},
		{name: "file named target", code: "unavailable", mutate: func(doc map[string]any) {
			doc["aliases"].(map[string]any)["owner_record"] = map[string]any{testAlias: map[string]any{"root": "base", "id": testMessageID + ".md"}}
		}},
		{name: "unknown schema", code: "unavailable", mutate: func(doc map[string]any) { doc["schema"] = 2 }},
		{name: "aliases missing", code: "unavailable", mutate: func(doc map[string]any) { delete(doc, "aliases") }},
		{name: "alias in other kind", code: "unavailable", mutate: func(doc map[string]any) {
			doc["aliases"].(map[string]any)["owner_record"] = map[string]any{"S3": map[string]any{"root": "base", "id": testMessageID}}
		}},
	}
	for _, root := range []string{"session/Work", "session/agents", "session/", "Base", "session/a/b"} {
		root := root
		tests = append(tests, struct {
			name   string
			mutate func(map[string]any)
			code   string
		}{name: "invalid root " + root, code: "unavailable", mutate: func(doc map[string]any) {
			doc["aliases"].(map[string]any)["owner_record"] = map[string]any{testAlias: map[string]any{"root": root, "id": testMessageID}}
		}})
	}
	for _, tc := range tests {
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
	target := `{"root":"base","id":"` + testMessageID + `"}`
	for _, data := range []string{
		`{"schema":1,"aliases":{"owner_record":{"` + testAlias + `":` + target + `,"` + testAlias + `":` + target + `},"standing_order":{}}}`,
		`{"schema":1,"aliases":{"owner_record":{},"standing_order":{}},"Aliases":{"owner_record":{},"standing_order":{}}}`,
	} {
		if _, err := Decode([]byte(data)); ErrorCode(err) != "unavailable" {
			t.Errorf("Decode error = %v", err)
		}
	}
}

func TestSidecarReadsLaterWriterFields(t *testing.T) {
	for _, aliases := range []string{`{}`, `{"owner_record":null}`} {
		if _, err := Decode([]byte(`{"schema":1,"aliases":` + aliases + `}`)); err != nil {
			t.Fatalf("missing or null kind %s: %v", aliases, err)
		}
	}
	if _, err := Decode([]byte(`{
		"schema":1,
		"import_pending":true,
		"import_batch":{"sha256":"later","max":{"owner_record":0},"reserved_at":"later"},
		"last_import_abort":{"sha256":"later","reason":"later","aborted_at":"later"},
		"next":{"owner_record":1,"question":1,"standing_order":1},
		"aliases":{"owner_record":{},"question":{},"standing_order":{}},
		"later_field":{"ignored":true}
	}`)); err != nil {
		t.Fatal(err)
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
