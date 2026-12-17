package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type permlearnBlockFixture struct {
	store board.Store
	live  *board.Live
	key   string
	item  string
	state permlearn.PatternState
	base  string
}

func newPermlearnBlockFixture(t *testing.T) permlearnBlockFixture {
	t.Helper()
	clearBoardOwnerIdentity(t)
	base := t.TempDir()
	identity, err := fsq.SnapshotDeliveryRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(base, identity)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(-time.Minute)
	event := permlearn.Event{At: now, Harness: "claude", Project: "project", ProjectID: "project-id", Tool: "Bash", Shape: "go test", Part: "go test", Risk: permlearn.RiskOther, Denied: true}
	if _, err := permlearn.RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	if err := permlearn.Publish(root, "native", event, now, ""); err != nil {
		t.Fatal(err)
	}
	permStore := permlearn.StoreFromRoot(root)
	record, err := permStore.Show(permlearn.Key(event))
	if err != nil {
		t.Fatal(err)
	}
	if record.Question == nil || !record.Published {
		t.Fatalf("question was not published: %+v", record)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	matches, err := filepath.Glob(filepath.Join(base, "agents", thread.HumanHandle, "inbox", "new", "*.md"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("published questions = %d, %v", len(matches), err)
	}
	message, err := format.ReadMessageFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "agents", thread.HumanHandle, "inbox", "cur"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(matches[0], filepath.Join(base, "agents", thread.HumanHandle, "inbox", "cur", filepath.Base(matches[0]))); err != nil {
		t.Fatal(err)
	}
	rootID, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, rootID, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	initial, err := store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	store.ProjectID = initial.ProjectID
	key := base + "#" + message.Header.ID
	entry := thread.Entry{ID: message.Header.ID, Thread: message.Header.Thread, From: message.Header.From, To: message.Header.To, Subject: message.Header.Subject, Kind: message.Header.Kind, Body: message.Body, Created: message.Header.Created, Priority: message.Header.Priority, Labels: message.Header.Labels, Refs: message.Header.Refs, Notify: message.Header.Notify, Context: message.Header.Context}
	raw, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(raw)
	evidenceHash := hex.EncodeToString(digest[:])
	acquisition := board.Acquisition{ProjectID: store.ProjectID, Evidence: [][]byte{raw}, Input: board.Input{Dir: base, Results: []board.NamedResult{{Name: "amq", Result: board.Result{Status: board.StatusOK}}, {Name: "amq-history", Result: board.Result{Status: board.StatusOK}}}},
		Messages: []board.Message{{Namespace: base, Key: key, Root: base, Copies: []board.MessageCopy{{Root: base}}, ID: message.Header.ID, Thread: message.Header.Thread, From: message.Header.From, To: message.Header.To, Subject: message.Header.Subject, Kind: message.Header.Kind, Body: message.Body, Created: message.Header.Created, Priority: message.Header.Priority, Labels: message.Header.Labels, Refs: message.Header.Refs, Notify: message.Header.Notify, Context: message.Header.Context, EvidenceHash: evidenceHash}}}
	if err := store.Commit(t.Context(), acquisition); err != nil {
		t.Fatal(err)
	}
	modelAt := func() board.Model {
		state, err := store.ReadContext(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		model := state.Project(board.DefaultConfig(), time.Now(), "test")
		if err := permissionLearningControls(func() (board.Snapshot, error) { return store.ReadContext(t.Context()) }, base)(t.Context(), &model); err != nil {
			t.Fatal(err)
		}
		return model
	}
	env := board.Env{Dir: base, Now: time.Now, Run: execRunner{}}
	live := &board.Live{WriteToken: "fixture-write-authority", Gate: ownerGate(t.Context(), store, env, nil), PermissionLearning: permissionLearningControls(func() (board.Snapshot, error) { return store.ReadContext(t.Context()) }, base), Now: time.Now,
		Load:  func() (board.FileConfig, []string) { return board.FileConfig{Board: board.DefaultConfig()}, nil },
		Build: func(context.Context, board.FileConfig, bool) board.Model { return modelAt() },
		Logf:  func(string, ...any) {}}
	state, err := store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	model := state.Project(board.DefaultConfig(), time.Now(), "test")
	if len(model.Inbox.Items) != 1 {
		t.Fatalf("inbox items = %+v", model.Inbox.Items)
	}
	publicKey := model.PublicMessageKey(key)
	if model.Inbox.Items[0].ID != publicKey {
		t.Fatalf("public item identity = %q, want %q", model.Inbox.Items[0].ID, publicKey)
	}
	live.Refresh(t.Context(), false)
	return permlearnBlockFixture{store: store, live: live, key: key, item: publicKey, state: record, base: base}
}

func (f permlearnBlockFixture) post(actionID, key, digest string) *httptest.ResponseRecorder {
	request := board.AnswerRequest{Action: board.ActionPermlearnBlock, Item: f.item, ActionID: actionID, Kind: key, Reason: digest}
	if key != f.state.Question.ID {
		request.Item = key
	}
	body, err := json.Marshal(map[string]string{"action": request.Action, "item": request.Item, "kind": request.Kind, "reason": request.Reason, "action_id": request.ActionID})
	if err != nil {
		panic(err)
	}
	req := httptest.NewRequest("POST", "http://"+actionHost+"/read/actions", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://"+actionHost)
	req.Header.Set("X-AMQ-Write-Token", "fixture-write-authority")
	w := httptest.NewRecorder()
	f.live.Handler("read", actionHost).ServeHTTP(w, req)
	return w
}

func (f permlearnBlockFixture) show(t *testing.T) permlearn.PatternState {
	t.Helper()
	store, err := openBoardPermissionsStore(f.base)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	record, err := store.Show(f.state.Key)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func (f permlearnBlockFixture) answerCount(t *testing.T) int {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(f.base, "agents", "native", "inbox", "new", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	return len(matches)
}

func permlearnTestActionID() string {
	return fmt.Sprintf("A-%08x-0123456789ab", time.Now().UTC().Unix()/60)
}

func TestPermissionLearningBlockRecordsClosesAndReplays(t *testing.T) {
	f := newPermlearnBlockFixture(t)
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	model := state.Project(board.DefaultConfig(), time.Now(), "test")
	if err := permissionLearningControls(func() (board.Snapshot, error) { return f.store.ReadContext(t.Context()) }, f.base)(t.Context(), &model); err != nil {
		t.Fatal(err)
	}
	if len(model.Inbox.Items) != 1 || model.Inbox.Items[0].PermissionLearning == nil {
		t.Fatalf("learning controls = %+v", model.Inbox.Items)
	}
	control := model.Inbox.Items[0].PermissionLearning
	if control.MessageSelector != f.item || control.QuestionID != f.state.Question.ID || control.QuestionDigest != f.state.Question.Digest {
		t.Fatalf("public control = %+v, question = %+v", control, f.state.Question)
	}
	actionID := permlearnTestActionID()
	response := f.post(actionID, f.state.Question.ID, f.state.Question.Digest)
	if response.Code != 200 {
		t.Fatalf("block = %d: %s", response.Code, response.Body.String())
	}
	record := f.show(t)
	if record.Status != permlearn.Decided || record.Decision == nil || record.Decision.Kind != permlearn.KindBlock || record.Decision.Proof.Channel != "board" || record.Decision.Proof.QuestionDigest != f.state.Question.Digest {
		t.Fatalf("recorded decision = %+v", record)
	}
	if !record.PhoneClosed || record.Published {
		t.Fatalf("phone question is still open: %+v", record)
	}
	if count := f.answerCount(t); count != 0 {
		t.Fatalf("board sent %d AMQ answers", count)
	}
	replay := f.post(actionID, f.state.Question.ID, f.state.Question.Digest)
	if replay.Code != 200 || !strings.Contains(replay.Body.String(), `"replayed":true`) {
		t.Fatalf("replay = %d: %s", replay.Code, replay.Body.String())
	}
	wrongDigest := f.post(permlearnTestActionID(), f.state.Question.ID, "wrong")
	if wrongDigest.Code != http.StatusConflict || f.show(t).Decision.Proof.QuestionDigest != f.state.Question.Digest {
		t.Fatalf("wrong digest = %d: %s", wrongDigest.Code, wrongDigest.Body.String())
	}
}

func (f permlearnBlockFixture) closeCount(t *testing.T) int {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(f.base, "agents", thread.HumanHandle, "inbox", "new", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	return len(matches)
}

func TestPermissionLearningBlockRetriesAfterRecordedDecision(t *testing.T) {
	f := newPermlearnBlockFixture(t)
	actionID := permlearnTestActionID()
	request := board.AnswerRequest{Action: board.ActionPermlearnBlock, Item: f.item, ActionID: actionID, Kind: f.state.Question.ID, Reason: f.state.Question.Digest}
	if _, _, err := f.store.ReserveOwnerAction(request, board.OwnerActionPending); err != nil {
		t.Fatal(err)
	}
	decision := permlearn.Decision{Key: f.state.Key, Kind: permlearn.KindBlock, At: time.Now(), Proof: permlearn.OwnerProof{Channel: "board", QuestionID: f.state.Question.ID, QuestionDigest: f.state.Question.Digest, OptionLabel: permlearn.LabelBlock}}
	permStore, err := openBoardPermissionsStore(f.base)
	if err != nil {
		t.Fatal(err)
	}
	if err := permStore.Record(decision); err != nil {
		t.Fatal(err)
	}
	if err := permStore.Close(); err != nil {
		t.Fatal(err)
	}
	result := board.AnswerResult{ActionID: actionID, ID: f.state.Question.ID}
	if err := f.store.CommitOwnerAction(request, board.OwnerActionPending, board.PermlearnBlockRecorded, result, nil, false); err != nil {
		t.Fatal(err)
	}
	record := f.show(t)
	if !record.Published || record.PhoneClosed {
		t.Fatalf("partial close precondition = %+v", record)
	}
	response := f.post(actionID, f.state.Question.ID, f.state.Question.Digest)
	if response.Code != 200 {
		t.Fatalf("recorded block retry = %d: %s", response.Code, response.Body.String())
	}
	record = f.show(t)
	if !record.PhoneClosed || record.Published {
		t.Fatalf("retry did not close the phone question: %+v", record)
	}
	if count := f.closeCount(t); count != 1 {
		t.Fatalf("retry produced %d phone decisions, want one deterministic close", count)
	}
}

func TestPermissionLearningBlockRefusesMismatchedItem(t *testing.T) {
	f := newPermlearnBlockFixture(t)
	response := f.post(permlearnTestActionID(), "other-message", f.state.Question.Digest)
	if response.Code == 200 {
		t.Fatalf("mismatched item succeeded: %s", response.Body.String())
	}
	if record := f.show(t); record.Decision != nil {
		t.Fatalf("mismatched item recorded a decision: %+v", record)
	}
}

func TestPermissionLearningCardOmitsControlWithoutCurrentQuestion(t *testing.T) {
	f := newPermlearnBlockFixture(t)
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	model := state.Project(board.DefaultConfig(), time.Now(), "test")
	if err := permissionLearningControls(func() (board.Snapshot, error) { return f.store.ReadContext(t.Context()) }, f.base)(t.Context(), &model); err != nil {
		t.Fatal(err)
	}
	model.Inbox.Items[0].PermissionLearning.QuestionDigest = ""
	var out strings.Builder
	if err := board.WriteLiveHTML(&out, model); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), `data-permlearn-action="permlearn.block"`) {
		t.Fatal("a control without an authoritative digest became writable")
	}
}
