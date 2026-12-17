package permlearn

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func testQuestionSettingsPath() string {
	path, err := filepath.Abs("settings.json")
	if err != nil {
		panic(err)
	}
	return path
}

func publishForTest(root *fsq.DeliveryRoot, actor string, event Event, now time.Time) error {
	return Publish(root, actor, event, now, testQuestionSettingsPath())
}

func prepareQuestionForTest(root *fsq.DeliveryRoot, actor string, event Event, now time.Time) (Question, []byte, bool, error) {
	return prepareQuestion(root, actor, event, now, testQuestionSettingsPath(), "")
}

func questionFiles(t *testing.T, root *fsq.DeliveryRoot) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(root.Base(), "agents", thread.HumanHandle, "inbox", "new", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

func questionCloseCount(t *testing.T, root *fsq.DeliveryRoot, questionID string) int {
	t.Helper()
	closes := 0
	for _, path := range questionFiles(t, root) {
		message, err := format.ReadMessageFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if message.Header.Kind == format.KindDecision && slices.Contains(message.Header.Labels, thread.SettledThrough) && slices.Contains(message.Header.Refs, questionID) {
			closes++
		}
	}
	return closes
}

func readPublishedQuestion(t *testing.T, root *fsq.DeliveryRoot, id string) format.Message {
	t.Helper()
	message, err := format.ReadMessageFile(filepath.Join(root.Base(), "agents", thread.HumanHandle, "inbox", "new", id+".md"))
	if err != nil {
		t.Fatal(err)
	}
	return message
}

func TestPublishCrashAfterCommitReusesOneQuestion(t *testing.T) {
	root := openRecordRoot(t)
	event := recordedEvent(t, "restart")
	if _, err := RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	question, _, ok, err := prepareQuestionForTest(root, "native", event, now)
	if err != nil || !ok {
		t.Fatalf("prepare = %t, %v", ok, err)
	}
	if len(questionFiles(t, root)) != 0 {
		t.Fatal("identity preparation published a question")
	}
	if err := publishForTest(root, "native", event, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	record, err := (&Store{root: root}).Show(Key(event))
	if err != nil || !record.Published || record.Question.ID != question.ID {
		t.Fatalf("record = %+v, %v", record, err)
	}
	if files := questionFiles(t, root); len(files) != 1 {
		t.Fatalf("questions = %d", len(files))
	}
}

func TestPublishRetryKeepsCommittedActor(t *testing.T) {
	root := openRecordRoot(t)
	event := recordedEvent(t, "actor")
	if _, err := RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	question, _, ok, err := prepareQuestionForTest(root, "alpha", event, now)
	if err != nil || !ok {
		t.Fatalf("prepare = %t, %v", ok, err)
	}
	if err := publishForTest(root, "beta", event, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	message := readPublishedQuestion(t, root, question.ID)
	if message.Header.From != "alpha" {
		t.Fatalf("committed sender changed to %q", message.Header.From)
	}
}

func TestPublishDecisionBetweenCommitAndDeliveryClosesAsk(t *testing.T) {
	root := openRecordRoot(t)
	event := recordedEvent(t, "decided-during-publish")
	if _, err := RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	question, data, ok, err := prepareQuestionForTest(root, "native", event, now)
	if err != nil || !ok {
		t.Fatalf("prepare = %t, %v", ok, err)
	}
	record, err := (&Store{root: root}).Show(Key(event))
	if err != nil {
		t.Fatal(err)
	}
	if err := (&Store{root: root}).Record(decisionFor(record)); err != nil {
		t.Fatal(err)
	}
	if err := publishPrepared(root, question, data, now); err != nil {
		t.Fatal(err)
	}
	if files := questionFiles(t, root); len(files) != 2 {
		t.Fatalf("decided publication left an open ask: %d files", len(files))
	}
}

func TestPublishCommittedQuestionReservesOpenSlot(t *testing.T) {
	root := openRecordRoot(t)
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 2; i++ {
		event := recordedEvent(t, fmt.Sprintf("open-%d", i))
		if _, err := RecordEvent(root, event); err != nil {
			t.Fatal(err)
		}
		if err := publishForTest(root, "native", event, now.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	third := recordedEvent(t, "third-committed")
	fourth := recordedEvent(t, "fourth-queued")
	for _, event := range []Event{third, fourth} {
		if _, err := RecordEvent(root, event); err != nil {
			t.Fatal(err)
		}
	}
	question, data, ok, err := prepareQuestionForTest(root, "native", third, now.Add(2*time.Second))
	if err != nil || !ok {
		t.Fatalf("third prepare = %t, %v", ok, err)
	}
	if _, _, ok, err := prepareQuestionForTest(root, "native", fourth, now.Add(3*time.Second)); err != nil || ok {
		t.Fatalf("fourth reserved a fourth slot = %t, %v", ok, err)
	}
	if err := publishPrepared(root, question, data, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if files := questionFiles(t, root); len(files) != 3 {
		t.Fatalf("open questions = %d", len(files))
	}
}

func TestPublishRetryAcceptsOlderRenderedText(t *testing.T) {
	root := openRecordRoot(t)
	event := recordedEvent(t, "render-change")
	if _, err := RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	question, data, ok, err := prepareQuestionForTest(root, "native", event, now)
	if err != nil || !ok {
		t.Fatalf("prepare = %t, %v", ok, err)
	}
	if err := deliverQuestion(root, question, data); err != nil {
		t.Fatal(err)
	}
	changed := append([]byte(nil), data...)
	changed = append(changed, '\n')
	if err := publishPrepared(root, question, changed, now); err != nil {
		t.Fatal(err)
	}
	record, err := (&Store{root: root}).Show(Key(event))
	if err != nil || !record.Published {
		t.Fatalf("old-render retry = %+v, %v", record, err)
	}
}

func TestRecordPhoneDecisionRefusalsLeaveStateUnchanged(t *testing.T) {
	for _, state := range []string{"expired", "terminal", "before-mark"} {
		t.Run(state, func(t *testing.T) {
			root := openRecordRoot(t)
			event := recordedEvent(t, "refused-"+state)
			if _, err := RecordEvent(root, event); err != nil {
				t.Fatal(err)
			}
			now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
			question, data, ok, err := prepareQuestionForTest(root, "native", event, now)
			if err != nil || !ok {
				t.Fatalf("prepare = %t, %v", ok, err)
			}
			switch state {
			case "expired":
				if err := publishPrepared(root, question, data, now); err != nil {
					t.Fatal(err)
				}
				if err := SuppressQuestionAfterClose(root, question.ID, now); err != nil {
					t.Fatal(err)
				}
			case "terminal":
				if err := publishPrepared(root, question, data, now); err != nil {
					t.Fatal(err)
				}
				record, err := (&Store{root: root}).Show(Key(event))
				if err != nil {
					t.Fatal(err)
				}
				if err := (&Store{root: root}).Record(decisionFor(record)); err != nil {
					t.Fatal(err)
				}
			case "before-mark":
				if err := deliverQuestion(root, question, data); err != nil {
					t.Fatal(err)
				}
			}
			store := &Store{root: root}
			before := stateBytes(t, store)
			err = RecordPhoneDecision(root, question.ID, "2026-12-13T12-01-00.000Z_pid2_abcd1235",
				strings.Repeat("e", 64), LabelAllow, strings.Repeat("f", 64), now.Add(time.Second))
			if err == nil {
				t.Fatal("refused answer was recorded")
			}
			if after := stateBytes(t, store); string(before) != string(after) {
				t.Fatal("refused answer changed state")
			}
			if state == "before-mark" {
				if err := publishPrepared(root, question, data, now.Add(2*time.Minute)); err != nil {
					t.Fatal(err)
				}
				if err := RecordPhoneDecision(root, question.ID, "2026-12-13T12-01-00.000Z_pid2_abcd1235",
					strings.Repeat("e", 64), LabelAllow, strings.Repeat("f", 64), now.Add(time.Second)); err != nil {
					t.Fatalf("visible answer could not be reconciled after marking: %v", err)
				}
			}
		})
	}
}

func TestPublishDeliveryFailureClearsReservation(t *testing.T) {
	root := openRecordRoot(t)
	event := recordedEvent(t, "delivery-failure")
	if _, err := RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	userPath := filepath.Join(root.Base(), "agents", "user")
	if err := os.MkdirAll(filepath.Dir(userPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(userPath, []byte("blocked"), 0o600); err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 3; attempt++ {
		if err := publishForTest(root, "native", event, now); err == nil {
			t.Fatal("blocked inbox published")
		}
		record, err := (&Store{root: root}).Show(Key(event))
		if err != nil || record.Question != nil {
			t.Fatalf("failed delivery retained reservation: %+v, %v", record.Question, err)
		}
	}
	if err := os.Remove(userPath); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root.Base(), "user"); err != nil {
		t.Fatal(err)
	}
	if err := publishForTest(root, "native", event, now); err != nil {
		t.Fatal(err)
	}
	if files := questionFiles(t, root); len(files) != 1 {
		t.Fatalf("recovered delivery = %d", len(files))
	}
}

func TestPublishLeaseReleasesReservedSlots(t *testing.T) {
	root := openRecordRoot(t)
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	events := make([]Event, 3)
	for i := range events {
		events[i] = recordedEvent(t, fmt.Sprintf("lease-%d", i))
		if _, err := RecordEvent(root, events[i]); err != nil {
			t.Fatal(err)
		}
		if err := publishForTest(root, "native", events[i], now); err != nil {
			t.Fatal(err)
		}
	}
	fourth := recordedEvent(t, "lease-new")
	if _, err := RecordEvent(root, fourth); err != nil {
		t.Fatal(err)
	}
	if err := publishForTest(root, "native", fourth, now.Add(14*24*time.Hour-time.Second)); err != nil {
		t.Fatal(err)
	}
	if files := questionFiles(t, root); len(files) != 3 {
		t.Fatalf("lease expired early: %d files", len(files))
	}
	record, err := (&Store{root: root}).Show(Key(fourth))
	if err != nil || record.Question != nil {
		t.Fatalf("early publish reserved a slot: %+v, %v", record.Question, err)
	}
	expiry := now.Add(14*24*time.Hour + time.Second)
	if err := publishForTest(root, "native", fourth, expiry); err != nil {
		t.Fatal(err)
	}
	if files := questionFiles(t, root); len(files) != 7 {
		t.Fatalf("three closes, three old questions, one new question = %d files", len(files))
	}
	for _, event := range events {
		record, err := (&Store{root: root}).Show(Key(event))
		if err != nil || record.Published || !record.SuppressUntil.Equal(expiry.Add(7*24*time.Hour)) {
			t.Fatalf("expired reservation = %+v, %v", record, err)
		}
	}
	record, err = (&Store{root: root}).Show(Key(fourth))
	if err != nil || !record.Published {
		t.Fatalf("lease did not release a slot: %+v, %v", record, err)
	}
}

func TestPublishLeaseCloseFailureRetriesDelivery(t *testing.T) {
	root := openRecordRoot(t)
	first := recordedEvent(t, "lease-close-first")
	second := recordedEvent(t, "lease-close-second")
	if _, err := RecordEvent(root, first); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordEvent(root, second); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	if err := publishForTest(root, "native", first, now); err != nil {
		t.Fatal(err)
	}
	record, err := (&Store{root: root}).Show(Key(first))
	if err != nil || record.Question == nil {
		t.Fatalf("first question = %+v, %v", record, err)
	}
	questionID := record.Question.ID
	tmpDir := filepath.Join(root.Base(), "agents", thread.HumanHandle, "inbox", "tmp")
	if err := os.Chmod(tmpDir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(tmpDir, 0o700) }()
	expired := now.Add(QuestionLease + time.Second)
	if err := publishForTest(root, "native", second, expired); err == nil {
		t.Fatal("failed close delivery unexpectedly succeeded")
	}
	record, err = (&Store{root: root}).Show(Key(first))
	if err != nil || !record.ClosePending {
		t.Fatalf("failed close left close pending = %t, %v", record.ClosePending, err)
	}
	if err := os.Chmod(tmpDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := publishForTest(root, "native", second, expired.Add(time.Second)); err != nil {
		t.Fatalf("close retry: %v", err)
	}
	if closes := questionCloseCount(t, root, questionID); closes != 1 {
		t.Fatalf("close markers after retry = %d", closes)
	}
}

func TestPublishLeaseCloseReasksAfterSuppression(t *testing.T) {
	root := openRecordRoot(t)
	first := recordedEvent(t, "reask-first")
	second := recordedEvent(t, "reask-second")
	for _, event := range []Event{first, second} {
		if _, err := RecordEvent(root, event); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	if err := publishForTest(root, "native", first, now); err != nil {
		t.Fatal(err)
	}
	before, err := (&Store{root: root}).Show(Key(first))
	if err != nil {
		t.Fatal(err)
	}
	expired := now.Add(QuestionLease + time.Second)
	if err := publishForTest(root, "native", second, expired); err != nil {
		t.Fatal(err)
	}
	if err := publishForTest(root, "native", first, expired.Add(ReaskDelay+time.Second)); err != nil {
		t.Fatal(err)
	}
	after, err := (&Store{root: root}).Show(Key(first))
	if err != nil || after.Question == nil || after.Question.ID == before.Question.ID || !after.Published || after.ClosePending {
		t.Fatalf("re-ask after suppression = %+v, %v", after, err)
	}
}

func TestPublishUnknownPresenceKeepsReservation(t *testing.T) {
	root := openRecordRoot(t)
	event := recordedEvent(t, "unknown-presence")
	if _, err := RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	newDir := filepath.Join(root.Base(), "agents", thread.HumanHandle, "inbox", "new")
	if err := os.MkdirAll(newDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(newDir, 0o000); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(newDir, 0o700) }()
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	if err := publishForTest(root, "native", event, now); err == nil {
		t.Fatal("delivery into an unreadable inbox succeeded")
	}
	if err := os.Chmod(newDir, 0o700); err != nil {
		t.Fatal(err)
	}
	record, err := (&Store{root: root}).Show(Key(event))
	if err != nil || record.Question == nil {
		t.Fatalf("reservation after unknown presence = %+v, %v", record, err)
	}
}

func TestCloseQuestionReadMarkerIsNotRedelivered(t *testing.T) {
	root := openRecordRoot(t)
	question := testQuestion(7)
	if err := CloseQuestion(root, *question, "first"); err != nil {
		t.Fatal(err)
	}
	id, err := closeQuestionID(question.ID)
	if err != nil {
		t.Fatal(err)
	}
	inbox := filepath.Join(root.Base(), "agents", thread.HumanHandle, "inbox")
	if err := os.MkdirAll(filepath.Join(inbox, "cur"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(inbox, "new", id+".md"), filepath.Join(inbox, "cur", id+".md")); err != nil {
		t.Fatal(err)
	}
	if err := CloseQuestion(root, *question, "retry"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(inbox, "new", id+".md")); err == nil {
		t.Fatal("read close was delivered again")
	}
}

func TestPublishFailedLeaseTransactionDoesNotClose(t *testing.T) {
	root := openRecordRoot(t)
	question := testQuestion(0)
	err := closeExpiredQuestions(root, []Question{*question}, errStoreFull)
	if !errors.Is(err, errStoreFull) {
		t.Fatalf("close error = %v", err)
	}
	if files := questionFiles(t, root); len(files) != 0 {
		t.Fatalf("failed transaction emitted %d closes", len(files))
	}
}

func TestPublishReadFailureBetweenDeliveryAndMarkKeepsQuestion(t *testing.T) {
	root := openRecordRoot(t)
	event := recordedEvent(t, "suppress-before-mark")
	if _, err := RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	question, data, ok, err := prepareQuestionForTest(root, "native", event, now)
	if err != nil || !ok {
		t.Fatalf("prepare = %t, %v", ok, err)
	}
	if err := deliverQuestion(root, question, data); err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic(recordStateDir, "state.json", []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := publishPrepared(root, question, data, now); err == nil {
		t.Fatal("corrupt-state mark unexpectedly succeeded")
	}
	if files := questionFiles(t, root); len(files) != 1 {
		t.Fatalf("indeterminate mark changed the live question: %d files", len(files))
	}
}

func TestPublishWriteFailureBetweenDeliveryAndMarkKeepsQuestion(t *testing.T) {
	root := openRecordRoot(t)
	event := recordedEvent(t, "read-only-before-mark")
	if _, err := RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	question, data, ok, err := prepareQuestionForTest(root, "native", event, now)
	if err != nil || !ok {
		t.Fatalf("prepare = %t, %v", ok, err)
	}
	if err := deliverQuestion(root, question, data); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(root.Base(), recordStateDir)
	if err := os.Chmod(stateDir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(stateDir, 0o700) }()
	if err := publishPrepared(root, question, data, now); err == nil {
		t.Fatal("read-only state mark unexpectedly succeeded")
	}
	if files := questionFiles(t, root); len(files) != 1 {
		t.Fatalf("indeterminate write changed the live question: %d files", len(files))
	}
	if err := os.Chmod(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := publishPrepared(root, question, data, now); err != nil {
		t.Fatalf("retry did not mark the reserved question: %v", err)
	}
	record, err := (&Store{root: root}).Show(Key(event))
	if err != nil || !record.Published || record.Question.ID != question.ID {
		t.Fatalf("retried publication = %+v, %v", record, err)
	}
}

func TestPublishPhoneClosedBeforeMarkDoesNotCloseAgain(t *testing.T) {
	root := openRecordRoot(t)
	event := recordedEvent(t, "phone-closed-before-mark")
	if _, err := RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	question, data, ok, err := prepareQuestionForTest(root, "native", event, now)
	if err != nil || !ok {
		t.Fatalf("prepare = %t, %v", ok, err)
	}
	if err := deliverQuestion(root, question, data); err != nil {
		t.Fatal(err)
	}
	if err := SuppressQuestionAfterClose(root, question.ID, now); err != nil {
		t.Fatal(err)
	}
	if err := publishPrepared(root, question, data, now); err != nil {
		t.Fatal(err)
	}
	if files := questionFiles(t, root); len(files) != 1 {
		t.Fatalf("phone-question close was duplicated: %d files", len(files))
	}
}

func TestPublishPrepareAcceptsChangedTextAfterDelivery(t *testing.T) {
	root := openRecordRoot(t)
	event := recordedEvent(t, "changed-renderer")
	if _, err := RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	question, data, ok, err := prepareQuestionForTest(root, "native", event, now)
	if err != nil || !ok {
		t.Fatalf("prepare = %t, %v", ok, err)
	}
	if err := deliverQuestion(root, question, data); err != nil {
		t.Fatal(err)
	}
	if _, err := updateRecordedState(root, "", func(state *recordedState) (bool, error) {
		record := state.Records[string(Key(event))]
		record.Event.Part = "new binary"
		state.Records[string(Key(event))] = record
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := publishForTest(root, "native", event, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	record, err := (&Store{root: root}).Show(Key(event))
	if err != nil || !record.Published || record.Question.Digest != question.Digest {
		t.Fatalf("changed-render retry = %+v, %v", record, err)
	}
}

func TestLearningAnswerWireStaysCompatible(t *testing.T) {
	if LabelRemember != "Allow (remember only)" || LabelBlock != "Keep blocked" || KindRemember != KindAllow {
		t.Fatalf("mixed-reader wire values changed: remember=%q block=%q kind=%q", LabelRemember, LabelBlock, KindRemember)
	}
}

func TestPublishButtonsAndHardClasses(t *testing.T) {
	root := openRecordRoot(t)
	event := recordedEvent(t, "buttons")
	if _, err := RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	if err := publishForTest(root, "native", event, now); err != nil {
		t.Fatal(err)
	}
	record, _ := (&Store{root: root}).Show(Key(event))
	message := readPublishedQuestion(t, root, record.Question.ID)
	decision, ok, err := format.ParseDecision(message.Header.Context)
	if err != nil || !ok {
		t.Fatalf("decision = %+v, %t, %v", decision, ok, err)
	}
	if err := format.ValidateDecisionForWrite(message.Header.Context); err != nil {
		t.Fatalf("published decision fails the shared write gate: %v", err)
	}
	labels := []string{}
	for _, option := range decision.Options {
		labels = append(labels, option.Label)
	}
	wantOptions := []format.DecisionOption{
		{Label: LabelAllow, Summary: "Remembered only. No settings change now."},
		{Label: LabelTool, Summary: "Remembered only. No settings change now."},
		{Label: LabelTeach, Summary: "Remembered only. No settings change now."},
		{Label: LabelBlock, Summary: "Keep this pattern blocked."},
	}
	for _, option := range decision.Options {
		if utf8.RuneCountInString(option.Summary) > format.DecisionWriteSummaryMax {
			t.Fatalf("published summary exceeds the deployed-reader limit: %+v", option)
		}
	}
	context, err := json.Marshal(message.Header.Context)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(context), `"effect"`) {
		t.Fatalf("published decision wrote an effect before deployed readers accepted it: %s", context)
	}
	want := []string{LabelAllow, LabelTool, LabelTeach, LabelBlock}
	if !reflect.DeepEqual(labels, want) || !reflect.DeepEqual(decision.Options, wantOptions) ||
		decision.Recommended != LabelBlock || decision.Why != "The choice is remembered without changing settings." {
		t.Fatalf("published decision = %+v", decision)
	}
	wire, err := json.Marshal(message.Header.Context[format.DecisionKey])
	if err != nil {
		t.Fatal(err)
	}
	var published struct {
		Options []map[string]json.RawMessage `json:"options"`
	}
	if err := json.Unmarshal(wire, &published); err != nil {
		t.Fatal(err)
	}
	for i, option := range published.Options {
		if _, exists := option["effect"]; exists {
			t.Fatalf("published option %d emits effect: %s", i, wire)
		}
	}
	if ref, _ := message.Header.Context[format.TaskRefKey].(string); len(ref) != 64 || !strings.HasPrefix(ref, "permlearn/") || !strings.HasPrefix(record.Question.Thread, ref) {
		t.Fatalf("task ref = %v", message.Header.Context[format.TaskRefKey])
	}
	hard := recordedEvent(t, "hard")
	hard.Risk = RiskCredential
	if _, err := RecordEvent(root, hard); err != nil {
		t.Fatal(err)
	}
	if err := publishForTest(root, "native", hard, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if files := questionFiles(t, root); len(files) != 1 {
		t.Fatalf("hard class published a question: %d", len(files))
	}
}

func TestWriteDecisionSummaryExactWhenGatePasses(t *testing.T) {
	question := &Question{AutoAllowRule: "r", SettingsPath: "/settings.json"}
	got := WriteDecisionSummary(question)
	want := LabelWritePrefix + "r User-wide, persistent classifier prose in /settings.json; not an enforced project boundary."
	if got != want {
		t.Fatalf("consent summary changed:\n got %q\nwant %q", got, want)
	}
	if utf8.RuneCountInString(got) > format.DecisionWriteSummaryMax {
		t.Fatalf("short consent does not pass the deployed-reader gate: %d", utf8.RuneCountInString(got))
	}
}

func TestPublishThreeOpenCapReleasesAfterDecision(t *testing.T) {
	root := openRecordRoot(t)
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	events := make([]Event, 4)
	for i := range events {
		events[i] = recordedEvent(t, string(rune('a'+i)))
		events[i].At = now.Add(time.Duration(i) * time.Second)
		if _, err := RecordEvent(root, events[i]); err != nil {
			t.Fatal(err)
		}
		if err := publishForTest(root, "native", events[i], events[i].At); err != nil {
			t.Fatal(err)
		}
	}
	if files := questionFiles(t, root); len(files) != 3 {
		t.Fatalf("open questions = %d", len(files))
	}
	fourth, _ := (&Store{root: root}).Show(Key(events[3]))
	if fourth.Published || fourth.Question != nil {
		t.Fatalf("fourth question was published: %+v", fourth)
	}
	first, _ := (&Store{root: root}).Show(Key(events[0]))
	if err := (&Store{root: root}).Record(decisionFor(first)); err != nil {
		t.Fatal(err)
	}
	if err := publishForTest(root, "native", events[3], now.Add(4*time.Second)); err != nil {
		t.Fatal(err)
	}
	if files := questionFiles(t, root); len(files) != 4 {
		t.Fatalf("released slot did not publish fourth: %d", len(files))
	}
}

func TestPublishRechecksEvictedRecordAndClosesAsk(t *testing.T) {
	root := openRecordRoot(t)
	event := recordedEvent(t, "evicted")
	if _, err := RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	question, data, ok, err := prepareQuestionForTest(root, "native", event, now)
	if err != nil || !ok {
		t.Fatalf("prepare = %t, %v", ok, err)
	}
	if _, err := updateRecordedState(root, "", func(state *recordedState) (bool, error) {
		delete(state.Records, string(Key(event)))
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := publishPrepared(root, question, data, now); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Store{root: root}).Show(Key(event)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("evicted record = %v", err)
	}
	if files := questionFiles(t, root); len(files) != 2 {
		t.Fatalf("question and close = %d files", len(files))
	}
}

func TestPublishExpiredQuestionWaitsSevenDays(t *testing.T) {
	root := openRecordRoot(t)
	event := recordedEvent(t, "expiry")
	if _, err := RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	if err := publishForTest(root, "native", event, now); err != nil {
		t.Fatal(err)
	}
	record, _ := (&Store{root: root}).Show(Key(event))
	firstID := record.Question.ID
	if err := SuppressQuestionAfterClose(root, firstID, now); err != nil {
		t.Fatal(err)
	}
	record, _ = (&Store{root: root}).Show(Key(event))
	if record.Published || !record.SuppressUntil.Equal(now.Add(7*24*time.Hour)) {
		t.Fatalf("suppression = %+v", record)
	}
	if err := publishForTest(root, "native", event, now.Add(7*24*time.Hour-time.Second)); err != nil {
		t.Fatal(err)
	}
	if files := questionFiles(t, root); len(files) != 1 {
		t.Fatalf("early re-ask = %d", len(files))
	}
	if err := publishForTest(root, "native", event, now.Add(7*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	record, _ = (&Store{root: root}).Show(Key(event))
	if record.Question.ID == firstID {
		t.Fatal("expired question identity was reused after suppression")
	}
	if files := questionFiles(t, root); len(files) != 2 {
		t.Fatalf("seven-day re-ask = %d", len(files))
	}
}

func TestRecordPhoneDecisionBindsDeliveredProof(t *testing.T) {
	root := openRecordRoot(t)
	event := recordedEvent(t, "phone")
	if _, err := RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	if err := publishForTest(root, "native", event, now); err != nil {
		t.Fatal(err)
	}
	record, _ := (&Store{root: root}).Show(Key(event))
	committedDigest := record.Question.Digest
	digest := strings.Repeat("f", 64)
	if err := RecordPhoneDecision(root, record.Question.ID, "2026-12-13T12-01-00.000Z_pid2_abcd1235",
		strings.Repeat("e", 64), LabelAllow, digest, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	record, _ = (&Store{root: root}).Show(Key(event))
	if record.Decision == nil || record.Decision.Applied || record.Decision.Kind != KindAllow || record.Decision.Proof.QuestionDigest != digest {
		t.Fatalf("phone decision = %+v", record.Decision)
	}
	if record.Question.Digest != committedDigest {
		t.Fatal("phone answer rewrote the committed question digest")
	}
}

func TestCloseQuestionClosesDecidedPublishedRecord(t *testing.T) {
	root := openRecordRoot(t)
	event := recordedEvent(t, "decided-published")
	if _, err := RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	question, data, ok, err := prepareQuestionForTest(root, "native", event, now)
	if err != nil || !ok {
		t.Fatalf("prepare = %t, %v", ok, err)
	}
	store := &Store{root: root}
	record, err := store.Show(Key(event))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Record(decisionFor(record)); err != nil {
		t.Fatal(err)
	}
	if err := publishPrepared(root, question, data, now); err != nil {
		t.Fatal(err)
	}
	if err := store.CloseQuestion(question, "blocked"); err != nil {
		t.Fatal(err)
	}
	record, err = store.Show(Key(event))
	if err != nil {
		t.Fatal(err)
	}
	if record.Status != Decided || record.Published || !record.PhoneClosed {
		t.Fatalf("closed record = %+v", record)
	}
}
