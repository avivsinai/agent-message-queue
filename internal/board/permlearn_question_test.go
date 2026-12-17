package board

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestPermissionLearningBlockRequestDecodes(t *testing.T) {
	request := AnswerRequest{Action: ActionPermlearnBlock, Item: "public-message", ActionID: "A-01234567-abcdef012345", Kind: "2026-12-17T06-00-00.000Z_pid1_abcd1234", Reason: "question-digest"}
	raw := []byte(`{"action":"permlearn.block","item":"public-message","action_id":"A-01234567-abcdef012345","kind":"2026-12-17T06-00-00.000Z_pid1_abcd1234","reason":"question-digest"}`)
	decoded, ok := decodeAnswer(raw)
	if !ok {
		t.Fatalf("block request refused: %s", raw)
	}
	if decoded.Action != request.Action || decoded.Item != request.Item || decoded.ActionID != request.ActionID || decoded.Kind != request.Kind || decoded.Reason != request.Reason {
		t.Fatalf("decoded request = %+v, want %+v", decoded, request)
	}
}

// Regression: the learning thread is longer than the message format's
// task_ref limit. Keep that thread identity, but bound its task_ref digest.
// The board must not turn its answer into an unrecorded ordinary reply.
func TestPermissionLearningCardCarriesOnlyTheBlockControl(t *testing.T) {
	item := OwnerItem{ID: "learning", PermissionLearning: &PermissionLearningControl{MessageSelector: "queue#question", QuestionID: "2026-12-17T06-00-00.000Z_pid1_abcd1234", QuestionDigest: "question-digest"}, NoAnswer: "Allow and auto-allow: answer on the phone."}
	model := Model{Inbox: Inbox{Items: []OwnerItem{item}}}
	var page bytes.Buffer
	if err := writeLiveHTML(&page, model, "owner-write-token", ""); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"data-permlearn-item=\"queue#question\"", "data-permlearn-question=\"2026-12-17T06-00-00.000Z_pid1_abcd1234\"", "data-permlearn-digest=\"question-digest\"", "data-permlearn-action=\"permlearn.block\"", "Keep blocked", "Allow and auto-allow: answer on the phone."} {
		if !strings.Contains(page.String(), want) {
			t.Errorf("learning card does not contain %q", want)
		}
	}
	for _, unwanted := range []string{"Keep blocked and allow", "data-gate-action=\"permlearn.block\"", "Copy answer:"} {
		if strings.Contains(page.String(), unwanted) {
			t.Errorf("learning card unexpectedly contains %q", unwanted)
		}
	}
}

func TestPermissionLearningQuestionRefusesBoardAnswers(t *testing.T) {
	home := t.TempDir()
	identity, err := fsq.SnapshotDeliveryRoot(home)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(home, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	event := permlearn.Event{At: now, Harness: "claude", Project: "project", ProjectID: strings.Repeat("1", 64),
		Tool: "Bash", Shape: "go test", Part: "go test", Risk: permlearn.RiskOther, Denied: true}
	if _, err := permlearn.RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	if err := permlearn.Publish(root, "native", event, now, ""); err != nil {
		t.Fatal(err)
	}
	store := permlearn.StoreFromRoot(root)
	record, err := store.Show(permlearn.Key(event))
	if err != nil {
		t.Fatal(err)
	}
	if record.Question == nil || !strings.HasPrefix(record.Question.Thread, "permlearn/") {
		t.Fatalf("learning thread changed: %+v", record.Question)
	}
	if err := permlearn.Publish(root, "native", event, now.Add(time.Second), ""); err != nil {
		t.Fatal(err)
	}
	matches, err := filepath.Glob(filepath.Join(home, "agents", thread.HumanHandle, "inbox", "new", "*.md"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("republished questions = %d, %v", len(matches), err)
	}
	message, err := format.ReadMessageFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	ask := requestMessage(message.Header.ID, message.Header.Kind, message.Header.Thread, message.Header.From, message.Header.To, "", now)
	ask.Subject = message.Header.Subject
	ask.Body = message.Body
	ask.Created = message.Header.Created
	ask.Context = message.Header.Context
	ask.Labels = message.Header.Labels
	ask.Priority = message.Header.Priority
	ask.Notify = message.Header.Notify
	model := requestSnapshot(ask).Project(DefaultConfig(), now, "test")
	if len(model.Inbox.Items) != 1 {
		t.Fatalf("inbox items = %+v", model.Inbox.Items)
	}
	item := model.Inbox.Items[0]
	if len(item.Options) != 0 || len(item.Answer) != 0 || item.NoAnswer != "Allow and auto-allow: answer on the phone." {
		t.Fatalf("learning answers = %+v / %+v, no answer = %q", item.Options, item.Answer, item.NoAnswer)
	}
	var page bytes.Buffer
	if err := WriteHTML(&page, model, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(page.String(), "Copy answer:") || !strings.Contains(page.String(), "Allow and auto-allow: answer on the phone.") {
		t.Fatalf("board answer controls or refusal are wrong")
	}
	taskRef, present, err := format.ParseTaskRef(message.Header.Context)
	if err != nil || !present {
		t.Fatalf("task_ref: %q, %t, %v", taskRef, present, err)
	}
	wantTaskRef := "permlearn/" + strings.TrimPrefix(record.Question.Thread, "permlearn/")[:54]
	if len(record.Question.Thread) != 74 || len(taskRef) != 64 || taskRef != wantTaskRef || !strings.HasPrefix(record.Question.Thread, taskRef) {
		t.Fatalf("thread = %q, task_ref = %q", record.Question.Thread, taskRef)
	}
}
