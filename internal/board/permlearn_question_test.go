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

// Regression: the learning thread is longer than the board's task_ref limit.
// Keep that thread identity, but give the board its bounded digest so the
// published choices render as answer buttons.
func TestPermissionLearningQuestionRendersAnswerButtons(t *testing.T) {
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
	if err := permlearn.Publish(root, "native", event, now); err != nil {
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
	if err := permlearn.Publish(root, "native", event, now.Add(time.Second)); err != nil {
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
	if len(item.Options) != 4 || item.NoAnswer != "" {
		t.Fatalf("learning options = %+v, no answer = %q", item.Options, item.NoAnswer)
	}
	var page bytes.Buffer
	if err := WriteHTML(&page, model, ""); err != nil {
		t.Fatal(err)
	}
	for _, option := range item.Options {
		if !strings.Contains(page.String(), "Copy answer: "+option.Label) {
			t.Fatalf("answer button %q is missing", option.Label)
		}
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
