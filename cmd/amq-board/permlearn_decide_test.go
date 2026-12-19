package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func withRealPermlearnQuestion(f *answerFixture) {
	for _, folder := range []string{"new", "cur"} {
		if err := os.Remove(filepath.Join(f.rootDir, "agents", "user", "inbox", folder, f.opener+".md")); err != nil && !errors.Is(err, os.ErrNotExist) {
			f.t.Fatalf("remove fixture question: %v", err)
		}
	}
	learningStore, err := openBoardLearningStore(f.rootDir)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = learningStore.Close() }()
	now := time.Now().UTC()
	event := permlearn.Event{At: now, Harness: "claude", Project: "project", ProjectRoot: "/work/project", ProjectID: strings.Repeat("1", 64),
		Tool: "Bash", Shape: "go test", Part: "go test", Risk: permlearn.RiskOther, Denied: true}
	if _, err := permlearn.RecordEvent(learningStore.DeliveryRoot(), event); err != nil {
		f.t.Fatal(err)
	}
	if err := permlearn.Publish(learningStore.DeliveryRoot(), "asker", event, now, ""); err != nil {
		f.t.Fatal(err)
	}
	record, err := learningStore.Show(permlearn.Key(event))
	if err != nil {
		f.t.Fatal(err)
	}
	f.opener = record.Question.ID
}

// Review finding: the production read must attach metadata to a real permission question.
func TestGateApprovalsAttachesPermissionQuestion(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withRealPermlearnQuestion,
		func(f *answerFixture) { f.useAMQRead = true })
	t.Setenv("HOME", f.home)
	model := f.model
	if err := gateApprovals(t.Context(), &model, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, item := range model.Inbox.Items {
		if item.Kind != "permission" || !strings.HasSuffix(item.ID, "#"+f.opener) {
			continue
		}
		if item.Permission == nil || item.Permission.Pattern != "go test" || item.Permission.Project != "source" {
			t.Fatalf("permission metadata = %+v", item.Permission)
		}
		return
	}
	t.Fatalf("permission question is missing from the Inbox: %+v", model.Inbox.Items)
}

func TestPermlearnBoardWriteGateOffWritesNothing(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withRealPermlearnQuestion)
	response := f.serve(f.request(`{"action":"permlearn.write","item":"$ITEM","option":"Remember and write user rule"}`))
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "later release") {
		t.Fatalf("response = %d %s", response.Code, response.Body.String())
	}
	learningStore, err := openBoardLearningStore(f.rootDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = learningStore.Close() }()
	records, err := learningStore.List()
	if err != nil || len(records) != 1 || records[0].Decision != nil {
		t.Fatalf("gated write records = %+v, %v", records, err)
	}
}

func permlearnCloseMarkers(t *testing.T, rootDir, questionID string) int {
	t.Helper()
	closed := 0
	for _, folder := range []string{"new", "cur"} {
		entries, err := os.ReadDir(filepath.Join(rootDir, "agents", "user", "inbox", folder))
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if entry.IsDir() || filepath.Ext(entry.Name()) != ".md" {
				continue
			}
			message, err := format.ReadMessageFile(filepath.Join(rootDir, "agents", "user", "inbox", folder, entry.Name()))
			if err != nil {
				t.Fatal(err)
			}
			if len(message.Header.Refs) == 1 && message.Header.Refs[0] == questionID && message.Header.Kind == format.KindDecision &&
				len(message.Header.Labels) == 1 && message.Header.Labels[0] == thread.SettledThrough {
				closed++
			}
		}
	}
	return closed
}

func TestPermlearnBoardBlockRecordsAndCloses(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withRealPermlearnQuestion)
	response := f.serve(f.request(`{"action":"permlearn.block","item":"$ITEM","option":"Keep blocked"}`))
	if response.Code != http.StatusOK {
		t.Fatalf("response = %d %s", response.Code, response.Body.String())
	}
	var result board.AnswerResult
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || !result.OK || result.ID != f.opener {
		t.Fatalf("result = %+v, %v", result, err)
	}
	learningStore, err := openBoardLearningStore(f.rootDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = learningStore.Close() }()
	records, err := learningStore.List()
	if err != nil || len(records) != 1 {
		t.Fatalf("records = %+v, %v", records, err)
	}
	decision := records[0].Decision
	if decision == nil || decision.Kind != permlearn.KindBlock || decision.Proof.Channel != "board" ||
		decision.Proof.QuestionID != f.opener || decision.Proof.QuestionDigest != records[0].Question.Digest {
		t.Fatalf("decision = %+v", decision)
	}
	if closed := permlearnCloseMarkers(t, f.rootDir, f.opener); closed != 1 {
		t.Fatalf("close markers = %d, want 1", closed)
	}
}

func TestPermlearnBoardBlockDoesNotRetryDifferentDecision(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withRealPermlearnQuestion)
	learningStore, err := openBoardLearningStore(f.rootDir)
	if err != nil {
		t.Fatal(err)
	}
	record, err := learningStore.ShowQuestion(f.opener)
	if err != nil {
		t.Fatal(err)
	}
	if err := learningStore.Record(permlearn.Decision{Key: record.Key, Kind: permlearn.KindBlock,
		At: time.Now().UTC(), Proof: permlearn.OwnerProof{Channel: "terminal"}}); err != nil {
		t.Fatal(err)
	}
	if err := learningStore.Close(); err != nil {
		t.Fatal(err)
	}
	response := f.serve(f.request(`{"action":"permlearn.block","item":"$ITEM","option":"Keep blocked"}`))
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "recorded kind block") {
		t.Fatalf("different-decision response = %d %s", response.Code, response.Body.String())
	}
	if closed := permlearnCloseMarkers(t, f.rootDir, f.opener); closed != 0 {
		t.Fatalf("different decision closed the question: %d markers", closed)
	}
}

func TestPermlearnBoardBlockRetriesCloseAfterDecision(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withRealPermlearnQuestion)
	learningStore, err := openBoardLearningStore(f.rootDir)
	if err != nil {
		t.Fatal(err)
	}
	record, err := learningStore.ShowQuestion(f.opener)
	if err != nil {
		t.Fatal(err)
	}
	decision := permlearn.Decision{Key: record.Key, Kind: permlearn.KindBlock, At: time.Now().UTC(), Proof: permlearn.OwnerProof{
		Channel: "board", QuestionID: record.Question.ID, QuestionDigest: record.Question.Digest, OptionLabel: permlearn.LabelBlock,
	}}
	if err := learningStore.Record(decision); err != nil {
		t.Fatal(err)
	}
	if err := learningStore.Close(); err != nil {
		t.Fatal(err)
	}
	response := f.serve(f.request(`{"action":"permlearn.block","item":"$ITEM","option":"Keep blocked"}`))
	if response.Code != http.StatusOK {
		t.Fatalf("retry response = %d %s", response.Code, response.Body.String())
	}
	if closed := permlearnCloseMarkers(t, f.rootDir, f.opener); closed != 1 {
		t.Fatalf("close markers after retry = %d, want 1", closed)
	}
}
