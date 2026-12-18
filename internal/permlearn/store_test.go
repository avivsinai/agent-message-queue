package permlearn

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
)

func openTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	home := t.TempDir()
	if err := os.MkdirAll(amqhome.Under(home), 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store, home
}

func decisionFor(record PatternState) Decision {
	return Decision{Key: record.Key, Kind: KindBlock,
		At: time.Date(2026, 12, 13, 12, 1, 0, 0, time.UTC), Proof: OwnerProof{Channel: "terminal"}}
}

func testQuestion(i int) *Question {
	return &Question{ID: fmt.Sprintf("2026-12-13T12-00-00.000Z_pid%d_%08x", i+1, i+1),
		Thread: "permlearn/test", From: "native", Digest: fmt.Sprintf("%064x", i+1000),
		Created: time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC), PublishedAt: time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)}
}

func publishTestQuestion(t *testing.T, store *Store, key PatternKey, question *Question) {
	t.Helper()
	if _, err := updateRecordedState(store.root, "", func(state *recordedState) (bool, error) {
		record := state.Records[string(key)]
		record.Question, record.Published = question, true
		state.Records[string(key)] = record
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
}

func phoneDecisionFor(key PatternKey, kind Kind, question *Question, n int) Decision {
	label, _ := DecisionLabel(kind)
	return Decision{Key: key, Kind: kind, At: question.PublishedAt.Add(time.Second), Proof: OwnerProof{
		Channel: "buzz", QuestionID: question.ID, QuestionDigest: question.Digest, OptionLabel: label,
		AnswerMessageID: fmt.Sprintf("2026-12-13T12-01-00.000Z_pid%d_%08x", n+500, n+500),
		EventID:         fmt.Sprintf("%064x", n+2000),
	}}
}

func setupPhoneRecord(t *testing.T, project string) (*Store, PatternKey, *Question) {
	t.Helper()
	store, _ := openTestStore(t)
	event := recordedEvent(t, project)
	if _, err := RecordEvent(store.root, event); err != nil {
		t.Fatal(err)
	}
	question := testQuestion(0)
	publishTestQuestion(t, store, Key(event), question)
	return store, Key(event), question
}

func stateBytes(t *testing.T, store *Store) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(store.root.Base(), recordStateDir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestStoreReadsBeforeFirstEventCreateNoStateOrLock(t *testing.T) {
	store, home := openTestStore(t)
	records, err := store.List()
	if err != nil || len(records) != 0 {
		t.Fatalf("initial records = %+v, %v", records, err)
	}
	for _, name := range []string{"state.json", "state.lock"} {
		_, err := os.Stat(filepath.Join(amqhome.Under(home), recordStateDir, name))
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s exists before first event: %v", name, err)
		}
	}
}

func TestStoreBlockDecisionPersistsAndFirstWriterWins(t *testing.T) {
	store, _ := openTestStore(t)
	event := recordedEvent(t, "project")
	if _, err := RecordEvent(store.root, event); err != nil {
		t.Fatal(err)
	}
	record, err := store.Show(Key(event))
	if err != nil {
		t.Fatal(err)
	}
	decision := decisionFor(record)
	if err := store.Record(decision); err != nil {
		t.Fatal(err)
	}
	if err := store.Record(decision); err != nil {
		t.Fatalf("identical replay: %v", err)
	}
	conflict := decision
	conflict.At = conflict.At.Add(time.Hour)
	if err := store.Record(conflict); !errors.Is(err, ErrDecisionExists) {
		t.Fatalf("conflicting decision = %v", err)
	}
	seen, ok, err := store.Seen(Key(event))
	if err != nil || !ok || seen.Kind != KindBlock || seen.Proof.Channel != "terminal" {
		t.Fatalf("seen = %+v, %t, %v", seen, ok, err)
	}
	for _, change := range []func(*Decision){
		func(d *Decision) { d.Kind = KindAllow },
		func(d *Decision) { d.Proof.Channel = "buzz" },
		func(d *Decision) { d.Applied = true },
	} {
		candidate := decision
		change(&candidate)
		if err := store.Record(candidate); !errors.Is(err, ErrInvalidDecision) {
			t.Fatalf("unsupported decision = %v", err)
		}
	}
}

func TestValidateDecisionRefusesTerminalWrite(t *testing.T) {
	question := testQuestion(0)
	decision := Decision{Key: "target", Kind: KindWrite, AutoAllowRule: "Bash(go test:*)",
		At: question.PublishedAt.Add(time.Second), Proof: OwnerProof{
			Channel: "terminal", QuestionID: question.ID, QuestionDigest: question.Digest,
			OptionLabel: WriteDecisionLabel(),
		}}
	if err := validateDecision(decision); !errors.Is(err, ErrInvalidDecision) {
		t.Fatalf("terminal write = %v", err)
	}
}

func TestStoreBoardBlockAccepted(t *testing.T) {
	store, key, question := setupPhoneRecord(t, "board-block")
	decision := Decision{Key: key, Kind: KindBlock,
		At: question.PublishedAt.Add(time.Second), Proof: OwnerProof{
			Channel: "board", QuestionID: question.ID, QuestionDigest: question.Digest,
			OptionLabel: LabelBlock,
		}}
	if err := store.Record(decision); err != nil {
		t.Fatal(err)
	}
	seen, ok, err := store.Seen(key)
	if err != nil || !ok || seen.Kind != KindBlock || seen.Proof.Channel != "board" || seen.Proof.OptionLabel != LabelBlock {
		t.Fatalf("seen = %+v, %t, %v", seen, ok, err)
	}
	if err := store.Record(decision); err != nil {
		t.Fatalf("identical replay: %v", err)
	}
	legacy := Decision{Key: key, Kind: KindBlock,
		At: question.PublishedAt.Add(time.Second), Proof: OwnerProof{
			Channel: "board", QuestionID: question.ID, QuestionDigest: question.Digest,
			OptionLabel: labelBlockNew,
		}}
	if err := store.Record(legacy); !errors.Is(err, ErrDecisionExists) {
		t.Fatalf("different-label replay should conflict: %v", err)
	}
}

func TestStoreBoardRefusals(t *testing.T) {
	for _, test := range []struct {
		name   string
		kind   Kind
		label  string
		digest string
	}{
		{name: "allow", kind: KindAllow, label: LabelAllow},
		{name: "wrong-digest", kind: KindBlock, label: LabelBlock, digest: "0000000000000000000000000000000000000000000000000000000000000000"},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, key, question := setupPhoneRecord(t, "board-"+test.name)
			before := stateBytes(t, store)
			digest := question.Digest
			if test.digest != "" {
				digest = test.digest
			}
			decision := Decision{Key: key, Kind: test.kind,
				At: question.PublishedAt.Add(time.Second), Proof: OwnerProof{
					Channel: "board", QuestionID: question.ID, QuestionDigest: digest,
					OptionLabel: test.label,
				}}
			if err := store.Record(decision); !errors.Is(err, ErrInvalidDecision) {
				t.Fatalf("board %s = %v", test.name, err)
			}
			if after := stateBytes(t, store); string(before) != string(after) {
				t.Fatal("board " + test.name + " changed state")
			}
		})
	}
}

func TestStoreDecisionReplayCanonicalizesTime(t *testing.T) {
	store, _ := openTestStore(t)
	event := recordedEvent(t, "project")
	if _, err := RecordEvent(store.root, event); err != nil {
		t.Fatal(err)
	}
	decision := decisionFor(PatternState{Key: Key(event)})
	decision.At = time.Now()
	if err := store.Record(decision); err != nil {
		t.Fatal(err)
	}
	replay := decision
	replay.At = replay.At.In(time.FixedZone("replay", 2*60*60))
	if err := store.Record(replay); err != nil {
		t.Fatalf("same instant with another zone = %v", err)
	}
}

func TestStoreRejectsInvalidPhoneDecisions(t *testing.T) {
	cases := map[string]func(*Decision){
		"channel":       func(d *Decision) { d.Proof.Channel = "phone" },
		"question-id":   func(d *Decision) { d.Proof.QuestionID = testQuestion(7).ID },
		"digest-case":   func(d *Decision) { d.Proof.QuestionDigest = strings.ToUpper(d.Proof.QuestionDigest) },
		"label":         func(d *Decision) { d.Proof.OptionLabel = "Allow" },
		"answer-id":     func(d *Decision) { d.Proof.AnswerMessageID = "" },
		"event-id":      func(d *Decision) { d.Proof.EventID = "" },
		"before-public": func(d *Decision) { d.At = d.At.Add(-2 * time.Second) },
		"future-day":    func(d *Decision) { d.At = time.Now().Add(24 * time.Hour) },
		"future-years":  func(d *Decision) { d.At = d.At.AddDate(10, 0, 0) },
		"time-zero":     func(d *Decision) { d.At = time.Time{} },
		"applied":       func(d *Decision) { d.Applied = true },
		"kind":          func(d *Decision) { d.Kind = "approve" },
		"key":           func(d *Decision) { d.Key = "" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			store, key, question := setupPhoneRecord(t, "proof-"+name)
			before := stateBytes(t, store)
			decision := phoneDecisionFor(key, KindAllow, question, 1)
			mutate(&decision)
			if err := store.Record(decision); err == nil {
				t.Fatal("invalid phone decision was accepted")
			}
			if after := stateBytes(t, store); string(before) != string(after) {
				t.Fatal("invalid decision changed state")
			}
		})
	}
}

func TestStoreRejectsProofReplayAcrossKeys(t *testing.T) {
	store, firstKey, firstQuestion := setupPhoneRecord(t, "replay-first")
	first := phoneDecisionFor(firstKey, KindAllow, firstQuestion, 1)
	if err := store.Record(first); err != nil {
		t.Fatal(err)
	}
	secondEvent := recordedEvent(t, "replay-second")
	if _, err := RecordEvent(store.root, secondEvent); err != nil {
		t.Fatal(err)
	}
	secondKey := Key(secondEvent)
	secondQuestion := testQuestion(3)
	publishTestQuestion(t, store, secondKey, secondQuestion)
	for _, test := range []struct {
		name   string
		mutate func(*Decision)
	}{
		{name: "event", mutate: func(d *Decision) { d.Proof.EventID = first.Proof.EventID }},
		{name: "answer", mutate: func(d *Decision) { d.Proof.AnswerMessageID = first.Proof.AnswerMessageID }},
	} {
		t.Run(test.name, func(t *testing.T) {
			decision := phoneDecisionFor(secondKey, KindTool, secondQuestion, 2)
			test.mutate(&decision)
			if err := store.Record(decision); !errors.Is(err, ErrInvalidDecision) {
				t.Fatalf("replay = %v", err)
			}
		})
	}
	fresh := phoneDecisionFor(secondKey, KindTool, secondQuestion, 3)
	if err := store.Record(fresh); err != nil {
		t.Fatalf("fresh proof = %v", err)
	}
}

func TestStorePhoneChoicesRememberedUnapplied(t *testing.T) {
	store, _ := openTestStore(t)
	for i, kind := range []Kind{KindAllow, KindTool, KindTeach, KindBlock} {
		event := recordedEvent(t, fmt.Sprintf("phone-%d", i))
		if _, err := RecordEvent(store.root, event); err != nil {
			t.Fatal(err)
		}
		key := Key(event)
		question := &Question{
			ID:     fmt.Sprintf("2026-12-13T12-00-00.000Z_pid%d_%08x", i+1, i+1),
			Thread: "permlearn/test", From: "native", Digest: fmt.Sprintf("%064x", i+100),
			Created: time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC), PublishedAt: time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC),
		}
		if _, err := updateRecordedState(store.root, key, func(state *recordedState) (bool, error) {
			record := state.Records[string(key)]
			record.Question, record.Published = question, true
			state.Records[string(key)] = record
			return true, nil
		}); err != nil {
			t.Fatal(err)
		}
		label, _ := DecisionLabel(kind)
		decision := Decision{Key: key, Kind: kind, At: question.PublishedAt.Add(time.Second), Proof: OwnerProof{
			Channel: "buzz", QuestionID: question.ID, QuestionDigest: question.Digest,
			OptionLabel: label, AnswerMessageID: fmt.Sprintf("2026-12-13T12-01-00.000Z_pid%d_%08x", i+10, i+10),
			EventID: fmt.Sprintf("%064x", i+200),
		}}
		if err := store.Record(decision); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		seen, ok, err := store.Seen(key)
		if err != nil || !ok || seen.Applied || seen.Proof.QuestionDigest != question.Digest || seen.Proof.OptionLabel != label {
			t.Fatalf("%s: seen = %+v, %t, %v", kind, seen, ok, err)
		}
		other := recordedEvent(t, fmt.Sprintf("replay-%d", i))
		if _, err := RecordEvent(store.root, other); err != nil {
			t.Fatal(err)
		}
		replay := decision
		replay.Key = Key(other)
		if err := store.Record(replay); !errors.Is(err, ErrInvalidDecision) {
			t.Fatalf("%s: signed event replay = %v", kind, err)
		}
	}
}

func TestStoreHardClassesRejectUnsafeChoices(t *testing.T) {
	for _, class := range []RiskClass{RiskCredential, RiskDataExport, RiskMessage, RiskDelete, RiskSecret, RiskUnknown} {
		for _, kind := range []Kind{KindAllow, KindTool, KindTeach} {
			t.Run(string(class)+"/"+string(kind), func(t *testing.T) {
				store, _ := openTestStore(t)
				event := recordedEvent(t, "hard")
				event.Risk = class
				if _, err := RecordEvent(store.root, event); err != nil {
					t.Fatal(err)
				}
				question := testQuestion(0)
				publishTestQuestion(t, store, Key(event), question)
				before := stateBytes(t, store)
				if err := store.Record(phoneDecisionFor(Key(event), kind, question, 1)); !errors.Is(err, ErrInvalidDecision) {
					t.Fatalf("unsafe choice = %v", err)
				}
				if after := stateBytes(t, store); string(before) != string(after) {
					t.Fatal("unsafe choice changed state")
				}
			})
		}
	}
}

func TestStoreReadRejectsInvalidDecisionsWithoutOverwrite(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*PatternState)
	}{
		{name: "unoffered", mutate: func(r *PatternState) { r.Event.Risk = RiskCredential }},
		{name: "unpublished", mutate: func(r *PatternState) {
			r.Published = false
			r.Question.PublishedAt = time.Time{}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, key, question := setupPhoneRecord(t, "read-"+test.name)
			if err := store.Record(phoneDecisionFor(key, KindAllow, question, 1)); err != nil {
				t.Fatal(err)
			}
			state, err := readRecordedState(store.root)
			if err != nil {
				t.Fatal(err)
			}
			record := state.Records[string(key)]
			test.mutate(&record)
			state.Records[string(key)] = record
			data, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.root.WriteFileAtomic(recordStateDir, "state.json", data, 0o600); err != nil {
				t.Fatal(err)
			}
			before := stateBytes(t, store)
			if _, err := store.Show(key); err == nil {
				t.Fatal("invalid stored decision was accepted")
			}
			if _, err := RecordEvent(store.root, recordedEvent(t, "no-overwrite")); err == nil {
				t.Fatal("write over invalid state succeeded")
			}
			if after := stateBytes(t, store); string(before) != string(after) {
				t.Fatal("invalid state was overwritten")
			}
		})
	}
}

func TestStoreDecidedPatternSurvivesEviction(t *testing.T) {
	store, _ := openTestStore(t)
	t0 := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	decided := PatternState{Key: "decided", Sources: []Source{SourcePrompt}, Status: Decided, LastSeen: t0}
	decision := decisionFor(decided)
	decided.Decision = &decision
	state := recordedState{Version: 1, Records: map[string]recordedPattern{"decided": decided}}
	for i := 1; i < maxRecordedPatterns; i++ {
		key := fmt.Sprintf("key-%04d", i)
		state.Records[key] = recordedPattern{Key: PatternKey(key), Sources: []Source{SourcePrompt}, Status: Pending,
			LastSeen: t0.Add(time.Duration(i) * time.Minute)}
	}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.root.WriteFileAtomic(recordStateDir, "state.json", data, 0o600); err != nil {
		t.Fatal(err)
	}
	event := recordedEvent(t, "project")
	if _, err := RecordEvent(store.root, event); err != nil {
		t.Fatal(err)
	}
	state, err = readRecordedState(store.root)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := state.Records["decided"]; !exists {
		t.Fatal("decided pattern was evicted")
	}
	if _, exists := state.Records["key-0001"]; exists {
		t.Fatal("oldest undecided pattern was retained")
	}
}

func TestStorePublishedQuestionSurvivesEviction(t *testing.T) {
	store, _ := openTestStore(t)
	t0 := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	state := recordedState{Version: 1, Records: map[string]recordedPattern{}}
	for i := 0; i < maxRecordedPatterns; i++ {
		key := fmt.Sprintf("key-%04d", i)
		record := recordedPattern{Key: PatternKey(key), Sources: []Source{SourcePrompt}, Status: Pending,
			LastSeen: t0.Add(time.Duration(i) * time.Minute)}
		if i == 0 {
			record.Question, record.Published = testQuestion(0), true
		}
		state.Records[key] = record
	}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.root.WriteFileAtomic(recordStateDir, "state.json", data, 0o600); err != nil {
		t.Fatal(err)
	}
	evicted, err := RecordEvent(store.root, recordedEvent(t, "new"))
	if err != nil || len(evicted) != 1 || evicted[0] != "key-0001" {
		t.Fatalf("evicted %q, %v", evicted, err)
	}
	state, err = readRecordedState(store.root)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := state.Records["key-0000"]; !exists {
		t.Fatal("published open question was evicted")
	}
}

func TestStoreRejectsFourCommittedOpenQuestions(t *testing.T) {
	store, _ := openTestStore(t)
	state := recordedState{Version: 1, Records: map[string]recordedPattern{}}
	for i := 0; i < 4; i++ {
		key := fmt.Sprintf("committed-%d", i)
		record := recordedPattern{Key: PatternKey(key), Sources: []Source{SourcePrompt}, Status: Pending, Question: testQuestion(i)}
		record.Published = i < 2
		if !record.Published {
			record.Question.PublishedAt = time.Time{}
		}
		state.Records[key] = record
	}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.root.WriteFileAtomic(recordStateDir, "state.json", data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.List(); err == nil || !strings.Contains(err.Error(), "too many open") {
		t.Fatalf("four committed questions were accepted: %v", err)
	}
}

func TestStoreEncodedSizeEvictsBeforeWrite(t *testing.T) {
	store, _ := openTestStore(t)
	t0 := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	state := recordedState{Version: 1, Records: map[string]recordedPattern{}}
	for i := 0; i < maxRecordedPatterns; i++ {
		key := fmt.Sprintf("key-%04d", i)
		state.Records[key] = recordedPattern{Key: PatternKey(key), Sources: []Source{SourcePrompt}, Status: Pending,
			LastSeen: t0.Add(time.Duration(i) * time.Minute)}
	}
	question := testQuestion(0)
	question.PublishedAt = time.Time{}
	record := state.Records["key-0001"]
	record.Question = question
	record.SuppressUntil = t0.Add(24 * time.Hour)
	state.Records["key-0001"] = record
	initial, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	padding := maxRecordedState - len(initial) - 128
	if padding <= 0 {
		t.Fatalf("fixture has no room for padding: %d", len(initial))
	}
	record.Question.Thread = strings.Repeat("t", padding)
	state.Records["key-0001"] = record
	initial, err = json.Marshal(state)
	if err != nil || len(initial) >= maxRecordedState {
		t.Fatalf("initial size = %d, %v", len(initial), err)
	}
	if _, err := store.root.WriteFileAtomic(recordStateDir, "state.json", initial, 0o600); err != nil {
		t.Fatal(err)
	}
	event := recordedEvent(t, "size-bound")
	evicted, err := RecordEvent(store.root, event)
	if err != nil || len(evicted) != 2 || evicted[0] != "key-0000" || evicted[1] != "key-0001" {
		t.Fatalf("size eviction = %q, %v", evicted, err)
	}
	oldStderr := os.Stderr
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = writer
	LogEvictions(evicted)
	_ = writer.Close()
	os.Stderr = oldStderr
	diagnostic, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range evicted {
		digest := sha256.Sum256([]byte(key))
		if strings.Count(string(diagnostic), fmt.Sprintf("permission learning: evicted %x", digest)) != 1 {
			t.Fatalf("missing eviction diagnostic for %q: %q", key, diagnostic)
		}
	}
	state, err = readRecordedState(store.root)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Records) != maxRecordedPatterns-1 {
		t.Fatalf("records = %d", len(state.Records))
	}
	if _, exists := state.Records[string(Key(event))]; !exists {
		t.Fatal("new pattern missing after size eviction")
	}
	if info, err := os.Stat(filepath.Join(store.root.Base(), recordStateDir, "state.json")); err != nil || info.Size() > maxRecordedState {
		t.Fatalf("stored size = %d, %v", info.Size(), err)
	}
}

func TestStoreFailedWriteDoesNotLogEviction(t *testing.T) {
	store, _ := openTestStore(t)
	question := testQuestion(0)
	target := recordedPattern{Key: "target", Event: recordedEvent(t, "target"), Sources: []Source{SourcePrompt},
		Status: Pending, Published: true, Question: question, LastSeen: question.PublishedAt}
	state := recordedState{Version: 1, Records: map[string]recordedPattern{
		"target": target,
		"other":  {Key: "other", Sources: []Source{SourcePrompt}, Status: Pending},
	}}
	initial, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	target.Event.Part = strings.Repeat("x", maxRecordedState-len(initial)-64)
	state.Records["target"] = target
	initial, err = json.Marshal(state)
	if err != nil || len(initial) > maxRecordedState {
		t.Fatalf("initial size = %d, %v", len(initial), err)
	}
	if _, err := store.root.WriteFileAtomic(recordStateDir, "state.json", initial, 0o600); err != nil {
		t.Fatal(err)
	}
	oldStderr := os.Stderr
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = writer
	recordErr := store.Record(phoneDecisionFor("target", KindAllow, question, 1))
	_ = writer.Close()
	os.Stderr = oldStderr
	diagnostic, readErr := io.ReadAll(reader)
	_ = reader.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !errors.Is(recordErr, errStoreFull) {
		t.Fatalf("write error = %v", recordErr)
	}
	if strings.Contains(string(diagnostic), "permission learning: evicted") {
		t.Fatalf("failed write logged an eviction: %q", diagnostic)
	}
	if after := stateBytes(t, store); string(initial) != string(after) {
		t.Fatal("failed write changed state")
	}
}

func TestStoreFutureStoredDecisionRemainsReadable(t *testing.T) {
	store, key, question := setupPhoneRecord(t, "clock-corrected")
	decision := phoneDecisionFor(key, KindAllow, question, 1)
	if err := store.Record(decision); err != nil {
		t.Fatal(err)
	}
	state, err := readRecordedState(store.root)
	if err != nil {
		t.Fatal(err)
	}
	record := state.Records[string(key)]
	record.Decision.At = time.Now().Add(time.Hour)
	state.Records[string(key)] = record
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.root.WriteFileAtomic(recordStateDir, "state.json", data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.List(); err != nil {
		t.Fatalf("clock correction made state unreadable: %v", err)
	}
	if _, err := RecordEvent(store.root, recordedEvent(t, "after-clock-correction")); err != nil {
		t.Fatalf("clock correction stopped recording: %v", err)
	}
}

func TestStoreInvalidUpdateAndCorruptInputAreNotWritten(t *testing.T) {
	store, key, _ := setupPhoneRecord(t, "invalid-update")
	before := stateBytes(t, store)
	if _, err := updateRecordedState(store.root, "", func(state *recordedState) (bool, error) {
		record := state.Records[string(key)]
		record.Question = nil
		state.Records[string(key)] = record
		return true, nil
	}); err == nil {
		t.Fatal("invalid update was written")
	}
	if after := stateBytes(t, store); string(before) != string(after) {
		t.Fatal("invalid update replaced state")
	}
	if err := os.WriteFile(filepath.Join(store.root.Base(), recordStateDir, "state.json"), []byte("bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	before = stateBytes(t, store)
	if _, err := RecordEvent(store.root, recordedEvent(t, "corrupt")); err == nil {
		t.Fatal("corrupt input was overwritten")
	}
	if after := stateBytes(t, store); string(before) != string(after) {
		t.Fatal("corrupt input changed")
	}
}

func TestStoreAllDecidedEvictsOldestLastSeen(t *testing.T) {
	store, _ := openTestStore(t)
	t0 := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	state := recordedState{Version: 1, Records: map[string]recordedPattern{}}
	for i := 0; i < maxRecordedPatterns; i++ {
		key := fmt.Sprintf("key-%04d", i)
		record := recordedPattern{Key: PatternKey(key), Sources: []Source{SourcePrompt}, Status: Decided,
			LastSeen: t0.Add(time.Duration(i) * time.Minute)}
		decision := decisionFor(record)
		record.Decision = &decision
		state.Records[key] = record
	}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.root.WriteFileAtomic(recordStateDir, "state.json", data, 0o600); err != nil {
		t.Fatal(err)
	}
	evicted, err := RecordEvent(store.root, recordedEvent(t, "project"))
	if err != nil || len(evicted) != 1 || evicted[0] != "key-0000" {
		t.Fatalf("all-decided write evicted %q, %v", evicted, err)
	}
	state, err = readRecordedState(store.root)
	if err != nil || len(state.Records) != maxRecordedPatterns {
		t.Fatalf("records = %d, %v", len(state.Records), err)
	}
	if _, exists := state.Records["key-0000"]; exists {
		t.Fatal("oldest decided record was retained")
	}
}

func TestStoreCorruptionResetPreservesCopy(t *testing.T) {
	store, _ := openTestStore(t)
	if _, err := store.root.WriteFileAtomic(recordStateDir, "state.json", []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.List(); err == nil {
		t.Fatal("corrupt state was accepted")
	}
	now := time.Date(2026, 12, 13, 12, 2, 0, 0, time.UTC)
	if _, err := store.Reset(now); err != nil {
		t.Fatal(err)
	}
	records, err := store.List()
	if err != nil || len(records) != 0 {
		t.Fatalf("reset records = %+v, %v", records, err)
	}
	name := "state.json.bad-" + now.UTC().Format("20060102T150405.000000000Z")
	raw, err := store.root.ReadRegularNoFollow(filepath.Join(recordStateDir, name))
	if err != nil || string(raw) != "not json" {
		t.Fatalf("backup = %q, %v", raw, err)
	}
}
