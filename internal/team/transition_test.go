package team

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestTransitionCloseOpenPreservesRecordAndReplays(t *testing.T) {
	root := initializedRoot(t)
	record := testRecord(root, "alpha")
	record.Coders = []Seat{{Handle: "alpha-1", Program: "codex", Model: "gpt-example", Worktree: record.Repo}}
	if err := EnsureRecord(root, record); err != nil {
		t.Fatal(err)
	}
	before, err := List(root)
	if err != nil || len(before) != 1 {
		t.Fatalf("records = %#v, %v", before, err)
	}
	closed, err := Transition(root, "alpha", "closed", record.SubjectDigest, time.Date(2026, 12, 9, 20, 1, 0, 0, time.UTC))
	if err != nil || closed.State != "closed" || closed.ClosedUTC != "2026-12-09T20:01:00Z" {
		t.Fatalf("close = %#v, %v", closed, err)
	}
	if closed.CreatedUTC != before[0].CreatedUTC || closed.SubjectDigest != before[0].SubjectDigest ||
		!reflect.DeepEqual(closed.Lead, before[0].Lead) || !reflect.DeepEqual(closed.Coders, before[0].Coders) {
		t.Fatalf("close changed immutable fields: before=%#v after=%#v", before[0], closed)
	}
	path := filepath.Join(root, layerDir, "teams", "alpha.json")
	closedBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := Transition(root, "alpha", "closed", record.SubjectDigest, time.Date(2026, 12, 9, 20, 2, 0, 0, time.UTC))
	if err != nil || !reflect.DeepEqual(replayed, closed) {
		t.Fatalf("close replay = %#v, %v", replayed, err)
	}
	afterReplay, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(closedBytes, afterReplay) {
		t.Fatalf("close replay rewrote the record: %v", err)
	}
	opened, err := Transition(root, "alpha", "open", record.SubjectDigest, time.Date(2026, 12, 9, 20, 3, 0, 0, time.UTC))
	if err != nil || opened.State != "open" || opened.ClosedUTC != "" {
		t.Fatalf("open = %#v, %v", opened, err)
	}
	if opened.CreatedUTC != before[0].CreatedUTC || opened.SubjectDigest != before[0].SubjectDigest ||
		!reflect.DeepEqual(opened.Lead, before[0].Lead) || !reflect.DeepEqual(opened.Coders, before[0].Coders) {
		t.Fatalf("open changed immutable fields: before=%#v after=%#v", before[0], opened)
	}
}

func TestLifecycleStateReadsPreserveLegacyAndInvalidBytes(t *testing.T) {
	for _, test := range []struct {
		name     string
		state    any
		omit     bool
		wantOpen bool
		wantSkip bool
	}{
		{name: "absent state is unreadable", omit: true, wantSkip: true},
		{name: "valid state", state: "open", wantOpen: true},
		{name: "corrupt state", state: 1, wantSkip: true},
		{name: "future state", state: "archived", wantSkip: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := initializedRoot(t)
			record := testRecord(root, "alpha")
			if err := EnsureRecord(root, record); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, layerDir, "teams", "alpha.json")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var object map[string]any
			if err := json.Unmarshal(data, &object); err != nil {
				t.Fatal(err)
			}
			if test.omit {
				delete(object, "state")
			} else {
				object["state"] = test.state
			}
			before, err := json.MarshalIndent(object, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			before = append(before, '\n')
			if err := os.WriteFile(path, before, 0o600); err != nil {
				t.Fatal(err)
			}
			listing, err := ReadAll(root)
			if err != nil {
				t.Fatal(err)
			}
			if test.wantOpen && (len(listing.Teams) != 1 || listing.Teams[0].State != "open" || len(listing.Skipped) != 0) {
				t.Fatalf("listing = %#v", listing)
			}
			if test.wantSkip && (len(listing.Teams) != 0 || len(listing.Skipped) != 1) {
				t.Fatalf("listing = %#v", listing)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("read changed state bytes: %v", err)
			}
		})
	}
}

func TestTransitionRefusalsPreserveEvidence(t *testing.T) {
	for _, test := range []struct {
		name   string
		digest string
		setup  func(t *testing.T, root string)
		want   error
	}{
		{name: "changed digest", digest: "sha256:" + string(bytes.Repeat([]byte{'c'}, 64)), want: ErrRecordConflict},
		{name: "corrupt record", setup: func(t *testing.T, root string) {
			if err := os.WriteFile(filepath.Join(root, layerDir, "teams", "alpha.json"), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, want: ErrRecordUnreadable},
		{name: "missing record", setup: func(t *testing.T, root string) {
			if err := os.Remove(filepath.Join(root, layerDir, "teams", "alpha.json")); err != nil {
				t.Fatal(err)
			}
		}, want: fs.ErrNotExist},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := initializedRoot(t)
			record := testRecord(root, "alpha")
			if err := EnsureRecord(root, record); err != nil {
				t.Fatal(err)
			}
			if test.setup != nil {
				test.setup(t, root)
			}
			digest := record.SubjectDigest
			if test.digest != "" {
				digest = test.digest
			}
			path := filepath.Join(root, layerDir, "teams", "alpha.json")
			before, beforeErr := os.ReadFile(path)
			if test.name != "missing record" && beforeErr != nil {
				t.Fatal(beforeErr)
			}
			_, err := Transition(root, "alpha", "closed", digest, time.Date(2026, 12, 9, 20, 1, 0, 0, time.UTC))
			if !errors.Is(err, test.want) {
				t.Fatalf("transition error = %v, want %v", err, test.want)
			}
			after, afterErr := os.ReadFile(path)
			if test.name == "missing record" {
				if !errors.Is(afterErr, fs.ErrNotExist) {
					t.Fatalf("missing record was recreated: %v", afterErr)
				}
				return
			}
			if afterErr != nil || !bytes.Equal(before, after) {
				t.Fatalf("refusal changed record bytes: %v", afterErr)
			}
		})
	}
}
