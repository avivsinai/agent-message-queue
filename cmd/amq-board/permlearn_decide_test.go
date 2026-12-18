package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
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

func writeRealPermlearnRule(f *answerFixture, rule string) {
	learningStore, err := openBoardLearningStore(f.rootDir)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = learningStore.Close() }()
	record, err := learningStore.ShowQuestion(f.opener)
	if err != nil {
		f.t.Fatal(err)
	}
	question := *record.Question
	question.AutoAllowRule = rule
	question.SettingsPath = filepath.Join(f.home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(question.SettingsPath), 0o700); err != nil {
		f.t.Fatal(err)
	}
	identity, err := permlearn.AutoAllowSettingsIdentity(question.SettingsPath)
	if err != nil {
		f.t.Fatal(err)
	}
	question.SettingsIdentity = &identity
	root := learningStore.DeliveryRoot()
	var delivered []byte
	for _, folder := range []string{"new", "cur"} {
		name := f.opener + ".md"
		data, err := root.ReadFile("agents/user/inbox/" + folder + "/" + name)
		if err != nil {
			continue
		}
		message, err := format.ParseMessage(data)
		if err != nil {
			f.t.Fatal(err)
		}
		decision, ok, err := format.ParseDecision(message.Header.Context)
		if err != nil || !ok {
			f.t.Fatalf("question decision = %t, %v", ok, err)
		}
		options := make([]format.DecisionOption, 0, len(decision.Options)+1)
		for _, option := range decision.Options {
			if option.Label != permlearn.WriteDecisionLabel() {
				options = append(options, option)
			}
		}
		decision.Options = append(options, format.DecisionOption{Label: permlearn.WriteDecisionLabel(), Summary: permlearn.WriteDecisionSummary(&question)})
		message.Header.Context["decision"] = decision
		message.Body += "\nProposed auto-mode rule: " + rule + "\nUser settings file: " + question.SettingsPath +
			"\nSettings file identity: " + identity.Digest() + "\n"
		delivered, err = message.Marshal()
		if err != nil {
			f.t.Fatal(err)
		}
		if _, err := root.WriteFileAtomic("agents/user/inbox/"+folder, name, delivered, 0o600); err != nil {
			f.t.Fatal(err)
		}
		break
	}
	if delivered == nil {
		f.t.Fatal("delivered permission question is missing")
	}
	digest := sha256.Sum256(delivered)
	data, err := root.ReadFile("extensions/permlearn/state.json")
	if err != nil {
		f.t.Fatal(err)
	}
	var state map[string]any
	if err := json.Unmarshal(data, &state); err != nil {
		f.t.Fatal(err)
	}
	stored := state["records"].(map[string]any)[string(record.Key)].(map[string]any)
	storedQuestion := stored["question"].(map[string]any)
	storedQuestion["auto_allow_rule"] = rule
	storedQuestion["settings_path"] = question.SettingsPath
	storedQuestion["settings_identity"] = identity
	storedQuestion["digest"] = hex.EncodeToString(digest[:])
	data, err = json.Marshal(state)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic("extensions/permlearn", "state.json", data, 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func withRealPermlearnWriteQuestion(f *answerFixture) {
	withRealPermlearnQuestion(f)
	writeRealPermlearnRule(f, "Running Bash with exactly `go test` in project `/work/project` is allowed: the owner approved this exact action.")
}

func submitPermlearnWriteForTest(t *testing.T, f *answerFixture, beforeSubmit ...func()) board.AnswerResult {
	t.Helper()
	return submitPermlearnWriteDeadlineForTest(t, f, time.Now().Add(time.Minute), beforeSubmit...)
}

func submitPermlearnWriteDeadlineForTest(t *testing.T, f *answerFixture, deadline time.Time, beforeSubmit ...func()) board.AnswerResult {
	t.Helper()
	item := f.key
	for _, candidate := range f.model.Inbox.Items {
		if strings.HasSuffix(candidate.ID, "#"+f.opener) {
			item = candidate.ID
		}
	}
	q := board.AnswerRequest{Action: board.ActionPermlearnWrite, Item: item, Option: permlearn.WriteDecisionLabel()}
	q.SetSignoffDeadline(deadline)
	var result board.AnswerResult
	err := f.store.WithAnswerSnapshot(t.Context(), func(state board.Snapshot) {
		digest, err := boardPermlearnWriteDigest(state, q, "test-credential")
		if err != nil {
			result = board.AnswerResult{Reason: err.Error()}
			return
		}
		q.SetSignoffProof(digest, "test-credential")
		for _, change := range beforeSubmit {
			change()
		}
		result = submitPermlearnDecision(t.Context(), f.store, f.env, state, q, func(context.Context) bool { return true })
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestPermlearnBoardWriteEnabledWritesExactRule(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withRealPermlearnWriteQuestion)
	result := submitPermlearnWriteForTest(t, f)
	if !result.OK {
		t.Fatalf("board write = %+v", result)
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
	record := records[0]
	if record.Decision == nil || record.Decision.Kind != permlearn.KindWrite || !record.Decision.Applied || record.Decision.Proof.Channel != "board" {
		t.Fatalf("board write decision = %+v", record.Decision)
	}
	data, err := os.ReadFile(record.Question.SettingsPath)
	if err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatal(err)
	}
	rules, ok := settings["autoMode"].(map[string]any)["allow"].([]any)
	found := 0
	for _, rule := range rules {
		if rule == record.Question.AutoAllowRule {
			found++
		}
	}
	if !ok || found != 1 {
		t.Fatalf("settings = %s", data)
	}
	if closed := permlearnCloseMarkers(t, f.rootDir, f.opener); closed != 1 {
		t.Fatalf("close markers = %d, want 1", closed)
	}
	if retry := submitPermlearnWriteForTest(t, f); !retry.OK {
		t.Fatalf("same-proof retry = %+v", retry)
	}
	if closed := permlearnCloseMarkers(t, f.rootDir, f.opener); closed != 1 {
		t.Fatalf("close markers after retry = %d, want 1", closed)
	}
	response := f.serve(f.request(`{"action":"permlearn.block","item":"$ITEM","option":"Keep blocked"}`))
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "recorded kind write") {
		t.Fatalf("block replaced an applied write: %d %s", response.Code, response.Body.String())
	}
}

func TestPermlearnBoardWriteRejectsChangedSettingsAfterSignoff(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withRealPermlearnWriteQuestion)
	settingsPath := filepath.Join(f.home, ".claude", "settings.json")
	result := submitPermlearnWriteForTest(t, f, func() {
		if err := os.WriteFile(settingsPath, []byte(`{"autoMode":{"allow":[]}}`), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	if result.OK {
		t.Fatalf("changed-identity write = %+v", result)
	}
	learningStore, err := openBoardLearningStore(f.rootDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = learningStore.Close() }()
	records, err := learningStore.List()
	if err != nil || len(records) != 1 || records[0].Decision != nil {
		t.Fatalf("changed-identity records = %+v, %v", records, err)
	}
	data, err := os.ReadFile(settingsPath)
	if err != nil || strings.Contains(string(data), "owner approved") {
		t.Fatalf("changed-identity settings = %s, %v", data, err)
	}
}

func TestPermlearnBoardWriteAfterSiblingAMQWrite(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withRealPermlearnWriteQuestion)
	settingsPath := filepath.Join(f.home, ".claude", "settings.json")
	otherRule := "Running Bash with exactly `go vet` in project `/work/project` is allowed: the owner approved this exact action."
	if _, err := claude.EnsureAutoAllowAt(settingsPath, "", &permlearn.AutoAllowFileIdentity{Exists: false}, otherRule, func(bool) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if result := submitPermlearnWriteForTest(t, f); !result.OK {
		t.Fatalf("sibling AMQ write blocked board write: %+v", result)
	}
	data, err := os.ReadFile(settingsPath)
	if err != nil || !strings.Contains(string(data), otherRule) || !strings.Contains(string(data), "exactly `go test`") {
		t.Fatalf("sibling settings = %s, %v", data, err)
	}
}

func TestPermlearnBoardWriteRetriesApplyAfterRecord(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withRealPermlearnWriteQuestion)
	learningStore, err := openBoardLearningStore(f.rootDir)
	if err != nil {
		t.Fatal(err)
	}
	record, err := learningStore.ShowQuestion(f.opener)
	if err != nil {
		t.Fatal(err)
	}
	decision := permlearn.Decision{Key: record.Key, Kind: permlearn.KindWrite, AutoAllowRule: record.Question.AutoAllowRule,
		At: time.Now().UTC(), Proof: permlearn.OwnerProof{Channel: "board", QuestionID: record.Question.ID,
			QuestionDigest: record.Question.Digest, OptionLabel: permlearn.WriteDecisionLabel()}}
	if err := learningStore.Record(decision); err != nil {
		t.Fatal(err)
	}
	if err := learningStore.Close(); err != nil {
		t.Fatal(err)
	}
	if result := submitPermlearnWriteForTest(t, f); !result.OK {
		t.Fatalf("apply retry = %+v", result)
	}
	if _, err := os.Stat(record.Question.SettingsPath); err != nil {
		t.Fatalf("apply retry settings = %v", err)
	}
	if closed := permlearnCloseMarkers(t, f.rootDir, f.opener); closed != 1 {
		t.Fatalf("apply retry close markers = %d, want 1", closed)
	}
}

func recordPermlearnBoardWriteMidApply(t *testing.T, f *answerFixture) permlearn.AutoAllowState {
	t.Helper()
	learningStore, err := openBoardLearningStore(f.rootDir)
	if err != nil {
		t.Fatal(err)
	}
	record, err := learningStore.ShowQuestion(f.opener)
	if err != nil {
		t.Fatal(err)
	}
	decision := permlearn.Decision{Key: record.Key, Kind: permlearn.KindWrite, AutoAllowRule: record.Question.AutoAllowRule,
		At: time.Now().UTC(), Proof: permlearn.OwnerProof{Channel: "board", QuestionID: record.Question.ID,
			QuestionDigest: record.Question.Digest, OptionLabel: permlearn.WriteDecisionLabel()}}
	if err := learningStore.Record(decision); err != nil {
		t.Fatal(err)
	}
	root := learningStore.DeliveryRoot()
	application, err := permlearn.AutoAllowForQuestion(root, record.Question.ID)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := permlearn.OpenSettingsRuleRegistry(application.SettingsPath)
	if err != nil {
		t.Fatal(err)
	}
	reference := permlearn.SettingsRuleReference(root, application.Key)
	if _, err := claude.EnsureAutoAllowAt(application.SettingsPath, application.SettingsVia, application.SettingsIdentity, application.Rule, func(added bool) error {
		if err := registry.BeginSettingsRuleWrite(application.SettingsPath, application.Rule, reference, added); err != nil {
			return err
		}
		return permlearn.BeginAutoAllow(root, application.Key, application.Rule, added)
	}); err != nil {
		t.Fatal(err)
	}
	_ = registry.Close()
	_ = learningStore.Close()
	return application
}

func TestPermlearnBoardWriteRetriesCrashMidApply(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withRealPermlearnWriteQuestion)
	recordPermlearnBoardWriteMidApply(t, f)
	if result := submitPermlearnWriteForTest(t, f); !result.OK {
		t.Fatalf("mid-apply retry = %+v", result)
	}
	check, err := openBoardLearningStore(f.rootDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = check.Close() }()
	after, err := check.ShowDeliveredQuestion(f.opener)
	if err != nil || after.Decision == nil || !after.Decision.Applied || after.Decision.RuleWritePending {
		t.Fatalf("mid-apply decision = %+v, %v", after.Decision, err)
	}
}

func TestPermlearnBoardBlockRefusesMidApplyWrite(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withRealPermlearnWriteQuestion)
	application := recordPermlearnBoardWriteMidApply(t, f)
	response := f.serve(f.request(`{"action":"permlearn.block","item":"$ITEM","option":"Keep blocked"}`))
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "rule may already be in settings") ||
		!strings.Contains(response.Body.String(), "passkey") {
		t.Fatalf("block after mid-apply write = %d %s", response.Code, response.Body.String())
	}
	if closed := permlearnCloseMarkers(t, f.rootDir, f.opener); closed != 0 {
		t.Fatalf("mid-apply block closed the question: %d", closed)
	}
	check, err := openBoardLearningStore(f.rootDir)
	if err != nil {
		t.Fatal(err)
	}
	before, err := check.ShowDeliveredQuestion(f.opener)
	if err != nil || before.Decision == nil || before.Decision.Kind != permlearn.KindWrite || !before.Decision.RuleWritePending {
		t.Fatalf("mid-apply block changed the decision: %+v, %v", before.Decision, err)
	}
	_ = check.Close()
	data, err := os.ReadFile(application.SettingsPath)
	if err != nil || !strings.Contains(string(data), application.Rule) {
		t.Fatalf("mid-apply settings = %s, %v", data, err)
	}
	if result := submitPermlearnWriteForTest(t, f); !result.OK {
		t.Fatalf("mid-apply passkey retry = %+v", result)
	}
	if closed := permlearnCloseMarkers(t, f.rootDir, f.opener); closed != 1 {
		t.Fatalf("mid-apply retry close markers = %d", closed)
	}
}

func TestPermlearnBoardWriteRejectsUnicodeFormatRule(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withRealPermlearnWriteQuestion)
	writeRealPermlearnRule(f, "Running Bash with exactly `go test` in project `/work/project` is allowed: the owner approved this exact action.\u200b")
	result := submitPermlearnWriteForTest(t, f)
	if result.OK {
		t.Fatalf("format-character write = %+v", result)
	}
	requirePermlearnNoDecision(t, f)
	if _, err := os.Stat(filepath.Join(f.home, ".claude", "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("format-character write created settings: %v", err)
	}
}

func requirePermlearnNoDecision(t *testing.T, f *answerFixture) {
	t.Helper()
	learningStore, err := openBoardLearningStore(f.rootDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = learningStore.Close() }()
	records, err := learningStore.List()
	if err != nil || len(records) != 1 || records[0].Decision != nil {
		t.Fatalf("records = %+v, %v", records, err)
	}
}

func TestPermlearnBoardWriteRequiresPasskey(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withRealPermlearnWriteQuestion)
	response := f.serve(f.request(`{"action":"permlearn.write","item":"$ITEM","option":"Remember and write user rule"}`))
	if response.Code < 400 || response.Code >= 500 || !strings.Contains(response.Body.String(), "passkey") {
		t.Fatalf("unsigned write response = %d %s", response.Code, response.Body.String())
	}
	requirePermlearnNoDecision(t, f)
	if _, err := os.Stat(filepath.Join(f.home, ".claude", "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("unsigned write created settings: %v", err)
	}
}

func TestPermlearnBoardWriteRejectsRuleChangedAfterSignoff(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withRealPermlearnWriteQuestion)
	result := submitPermlearnWriteForTest(t, f, func() {
		writeRealPermlearnRule(f, "Running Bash with exactly `go vet` in project `/work/project` is allowed: the owner approved this exact action.")
	})
	if result.OK || !strings.Contains(result.Reason, "consent changed") {
		t.Fatalf("changed-rule write = %+v", result)
	}
	requirePermlearnNoDecision(t, f)
	if _, err := os.Stat(filepath.Join(f.home, ".claude", "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("changed-rule write created settings: %v", err)
	}
}

func withMalformedPermlearnWriteSettings(f *answerFixture) {
	withRealPermlearnQuestion(f)
	settings := filepath.Join(f.home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(`{"autoMode":{"allow":"not-a-list"}}`), 0o600); err != nil {
		f.t.Fatal(err)
	}
	writeRealPermlearnRule(f, "Running Bash with exactly `go test` in project `/work/project` is allowed: the owner approved this exact action.")
}

func TestPermlearnBoardWriteApplyFailureStaysOpenAndRetries(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withMalformedPermlearnWriteSettings)
	var logs bytes.Buffer
	previous, flags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(previous); log.SetFlags(flags) })
	result := submitPermlearnWriteForTest(t, f)
	if result.OK || !strings.Contains(result.Reason, "not verified") || !strings.Contains(result.Reason, "retry") {
		t.Fatalf("apply failure = %+v", result)
	}
	if !strings.Contains(logs.String(), f.opener) {
		t.Fatalf("apply failure log does not name the question: %q", logs.String())
	}
	if closed := permlearnCloseMarkers(t, f.rootDir, f.opener); closed != 0 {
		t.Fatalf("apply failure closed the question: %d", closed)
	}
	learningStore, err := openBoardLearningStore(f.rootDir)
	if err != nil {
		t.Fatal(err)
	}
	record, err := learningStore.ShowDeliveredQuestion(f.opener)
	if err != nil || record.Decision == nil || record.Decision.Kind != permlearn.KindWrite || record.Decision.Applied {
		t.Fatalf("apply failure decision = %+v, %v", record.Decision, err)
	}
	if err := learningStore.Close(); err != nil {
		t.Fatal(err)
	}
	settings := record.Question.SettingsPath
	if err := os.WriteFile(settings, []byte(`{"autoMode":{"allow":[]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	retry := submitPermlearnWriteForTest(t, f)
	if !retry.OK {
		t.Fatalf("apply retry = %+v", retry)
	}
	if closed := permlearnCloseMarkers(t, f.rootDir, f.opener); closed != 1 {
		t.Fatalf("apply retry close markers = %d", closed)
	}
	data, err := os.ReadFile(settings)
	if err != nil || !strings.Contains(string(data), "exactly `go test`") {
		t.Fatalf("apply retry settings = %s, %v", data, err)
	}
}

func TestPermlearnBoardWriteFailureAllowsBlockAfterSettingsReplacement(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withMalformedPermlearnWriteSettings)
	if result := submitPermlearnWriteForTest(t, f); result.OK {
		t.Fatalf("initial malformed-settings write = %+v", result)
	}
	learningStore, err := openBoardLearningStore(f.rootDir)
	if err != nil {
		t.Fatal(err)
	}
	record, err := learningStore.ShowDeliveredQuestion(f.opener)
	if err != nil {
		t.Fatal(err)
	}
	if err := learningStore.Close(); err != nil {
		t.Fatal(err)
	}
	settings := record.Question.SettingsPath
	replacement := settings + ".new"
	if err := os.WriteFile(replacement, []byte(`{"autoMode":{"allow":[]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, settings); err != nil {
		t.Fatal(err)
	}
	retry := submitPermlearnWriteForTest(t, f)
	if retry.OK || !strings.Contains(retry.Reason, "identity changed") {
		t.Fatalf("retry after settings replacement = %+v", retry)
	}
	response := f.serve(f.request(`{"action":"permlearn.block","item":"$ITEM","option":"Keep blocked"}`))
	if response.Code != http.StatusOK {
		t.Fatalf("block after failed write = %d %s", response.Code, response.Body.String())
	}
	if closed := permlearnCloseMarkers(t, f.rootDir, f.opener); closed != 1 {
		t.Fatalf("block close markers = %d", closed)
	}
	learningStore, err = openBoardLearningStore(f.rootDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = learningStore.Close() }()
	record, err = learningStore.ShowDeliveredQuestion(f.opener)
	if err != nil || record.Decision == nil || record.Decision.Kind != permlearn.KindBlock {
		t.Fatalf("replacement block decision = %+v, %v", record.Decision, err)
	}
	data, err := os.ReadFile(settings)
	if err != nil || strings.Contains(string(data), "owner approved") {
		t.Fatalf("replacement block wrote a rule: %s, %v", data, err)
	}
}

func TestPermlearnBoardWriteRejectsExpiredSignoff(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withRealPermlearnWriteQuestion)
	result := submitPermlearnWriteDeadlineForTest(t, f, time.Now().Add(-time.Second))
	if result.OK {
		t.Fatalf("expired signoff = %+v", result)
	}
	requirePermlearnNoDecision(t, f)
	if _, err := os.Stat(filepath.Join(f.home, ".claude", "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("expired signoff created settings: %v", err)
	}
}

func TestPermlearnBoardWriteRejectsStaleQuestionAfterSignoff(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withRealPermlearnWriteQuestion)
	result := submitPermlearnWriteForTest(t, f, func() {
		learningStore, err := openBoardLearningStore(f.rootDir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = learningStore.Close() }()
		root := learningStore.DeliveryRoot()
		for _, folder := range []string{"new", "cur"} {
			name := f.opener + ".md"
			data, err := root.ReadFile("agents/user/inbox/" + folder + "/" + name)
			if err != nil {
				continue
			}
			if _, err := root.WriteFileAtomic("agents/user/inbox/"+folder, name, append(data, []byte("stale\n")...), 0o600); err != nil {
				t.Fatal(err)
			}
			return
		}
		t.Fatal("question is missing")
	})
	if result.OK {
		t.Fatalf("stale question = %+v", result)
	}
	requirePermlearnNoDecision(t, f)
	if _, err := os.Stat(filepath.Join(f.home, ".claude", "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("stale question created settings: %v", err)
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
