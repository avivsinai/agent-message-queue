package team

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAddCoderRefusesStaleExpectedRecord(t *testing.T) {
	root := initializedRoot(t)
	record := testRecord(root, "alpha")
	if err := EnsureRecord(root, record); err != nil {
		t.Fatal(err)
	}
	stored, err := ReadRecord(root, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "extensions", "amq-team", "teams", "alpha.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	stale := stored
	stale.SubjectDigest = "sha256:" + strings.Repeat("c", 64)
	coder := Seat{Handle: "alpha-1", Program: "pi", Model: "model-b", Worktree: filepath.Join(record.Repo, ".worktrees", "alpha-coder-1")}
	if _, err := AddCoder(root, stale, coder, "sha256:"+strings.Repeat("b", 64), time.Now()); err == nil {
		t.Fatal("stale expected record was accepted")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("stale expected record changed the file")
	}
}

func TestAddCoderRefusesClosedAndChangedDigestRetry(t *testing.T) {
	root := initializedRoot(t)
	record := testRecord(root, "alpha")
	if err := EnsureRecord(root, record); err != nil {
		t.Fatal(err)
	}
	coder := Seat{Handle: "alpha-1", Program: "pi", Model: "model-b", Worktree: filepath.Join(record.Repo, ".worktrees", "alpha-coder-1")}
	stored, err := ReadRecord(root, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AddCoder(root, stored, coder, record.SubjectDigest, time.Now()); err != nil {
		t.Fatal(err)
	}
	stored, err = ReadRecord(root, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AddCoder(root, stored, coder, "sha256:"+strings.Repeat("d", 64), time.Now()); err == nil {
		t.Fatal("same coder with a different launch subject was accepted")
	}
	closed := stored
	closed.State = "closed"
	closedData, err := json.Marshal(closed)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "extensions", "amq-team", "teams", "alpha.json"), closedData, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := AddCoder(root, closed, Seat{Handle: "alpha-2", Program: "pi", Worktree: filepath.Join(record.Repo, ".worktrees", "alpha-coder-2")}, closed.SubjectDigest, time.Now()); err == nil || !strings.Contains(err.Error(), "open launched") {
		t.Fatalf("closed team add = %v", err)
	}
}

func TestAddCoderPreservesUnknownKeysAndUsesAddTime(t *testing.T) {
	root := initializedRoot(t)
	record := testRecord(root, "alpha")
	if err := EnsureRecord(root, record); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "extensions", "amq-team", "teams", "alpha.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	document["future_key"] = json.RawMessage(`{"keep":true}`)
	data, err = json.MarshalIndent(document, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	record, err = ReadRecord(root, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	added := time.Date(2026, 12, 16, 20, 0, 0, 0, time.UTC)
	coder := Seat{Handle: "alpha-1", Program: "pi", Model: "model-b", Worktree: filepath.Join(record.Repo, ".worktrees", "alpha-coder-1")}
	updated, err := AddCoder(root, record, coder, "sha256:"+strings.Repeat("b", 64), added)
	if err != nil {
		t.Fatal(err)
	}
	if len(updated.Coders) != 1 || len(updated.Coders[0].Models) != 1 || updated.Coders[0].Models[0].Since != added.Format(time.RFC3339) {
		t.Fatalf("new model history = %+v", updated.Coders)
	}
	if _, ok := ModelAt(updated.Coders[0], time.Date(2026, 12, 9, 20, 0, 0, 0, time.UTC)); ok {
		t.Fatal("new coder inherited the team creation time")
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"future_key"`) || !strings.Contains(string(data), `"keep": true`) {
		t.Fatalf("unknown key was dropped: %s", data)
	}
}
