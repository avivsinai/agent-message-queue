package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	"github.com/avivsinai/agent-message-queue/internal/passkey"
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
		if item.Kind != "question" || !strings.HasSuffix(item.ID, "#"+f.opener) {
			continue
		}
		if item.Permission == nil || item.Permission.Pattern != "go test" || item.Permission.Project != "source" {
			t.Fatalf("permission metadata = %+v", item.Permission)
		}
		return
	}
	t.Fatalf("permission question is missing from the Inbox: %+v", model.Inbox.Items)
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

func submitPermlearnWriteForTest(t *testing.T, f *answerFixture, apply func(*fsq.DeliveryRoot, string, ...func() (time.Time, error)) error, configure ...func(*board.AnswerRequest)) board.AnswerResult {
	t.Helper()
	item := f.key
	for _, candidate := range f.model.Inbox.Items {
		if strings.HasSuffix(candidate.ID, "#"+f.opener) {
			item = candidate.ID
		}
	}
	q := board.AnswerRequest{Action: board.ActionPermlearnWrite, Item: item, Option: permlearn.WriteDecisionLabel()}
	q.SetSignoffDeadline(f.env.Now().Add(time.Minute))
	for _, setup := range configure {
		setup(&q)
	}
	var result board.AnswerResult
	err := f.store.WithAnswerSnapshot(t.Context(), func(state board.Snapshot) {
		digest, err := boardPermlearnWriteDigest(state, q)
		if err != nil {
			result = board.AnswerResult{Reason: err.Error()}
			return
		}
		q.SetSignoffProof(digest, "test-credential")
		result = submitPermlearnDecision(t.Context(), f.store, f.env, state, q, apply, func(context.Context) bool { return true })
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// Review finding: the enabled board path must write only the exact rule shown to the owner.
func TestPermlearnBoardWriteExactRule(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withRealPermlearnWriteQuestion)
	now := time.Now().UTC()
	f.env.Now = func() time.Time { return now }
	result := submitPermlearnWriteForTest(t, f, claude.ApplyLearningAutoAllow, func(q *board.AnswerRequest) {
		q.SetSignoffGuard(func(context.Context) error {
			now = now.Add(2 * time.Second)
			return nil
		})
	})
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
	if !record.Decision.At.Equal(now) {
		t.Fatalf("decision time = %s, want final commit time %s", record.Decision.At, now)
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
	response := f.serve(f.request(`{"action":"permlearn.block","item":"$ITEM","option":"Keep blocked"}`))
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "recorded kind write") {
		t.Fatalf("block replaced an applied write: %d %s", response.Code, response.Body.String())
	}
}

// Bead agent-message-queue-e4lw.1 review finding: final key waits must not extend signed-answer expiry.
func TestPermlearnBoardWriteExpiresDuringFinalKeyWait(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withRealPermlearnWriteQuestion)
	now := time.Now().UTC()
	f.env.Now = func() time.Time { return now }
	applied := false
	result := submitPermlearnWriteForTest(t, f, func(root *fsq.DeliveryRoot, questionID string, _ ...func() (time.Time, error)) error {
		applied = true
		return claude.ApplyLearningAutoAllow(root, questionID)
	}, func(q *board.AnswerRequest) {
		q.SetSignoffDeadline(now.Add(time.Second))
		q.SetSignoffGuard(func(context.Context) error {
			now = now.Add(2 * time.Second)
			return nil
		})
	})
	if result.OK || !strings.Contains(result.Reason, "passkey challenge expired") || applied {
		t.Fatalf("expired board write = %+v applied=%t", result, applied)
	}
	learningStore, err := openBoardLearningStore(f.rootDir)
	if err != nil {
		t.Fatal(err)
	}
	record, err := learningStore.ShowQuestion(f.opener)
	if err != nil || record.Decision != nil {
		t.Fatalf("expired decision = %+v, %v", record.Decision, err)
	}
	if data, err := os.ReadFile(record.Question.SettingsPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expired settings write = %s, %v", data, err)
	}
	_ = learningStore.Close()
	if closed := permlearnCloseMarkers(t, f.rootDir, f.opener); closed != 0 {
		t.Fatalf("expired write close markers = %d, want 0", closed)
	}
}

func recordPermlearnWriteMidApply(t *testing.T, f *answerFixture, channel string) permlearn.AutoAllowState {
	t.Helper()
	learningStore, err := openBoardLearningStore(f.rootDir)
	if err != nil {
		t.Fatal(err)
	}
	record, err := learningStore.ShowQuestion(f.opener)
	if err != nil {
		t.Fatal(err)
	}
	proof := permlearn.OwnerProof{Channel: channel, QuestionID: record.Question.ID,
		QuestionDigest: record.Question.Digest, OptionLabel: permlearn.WriteDecisionLabel()}
	if channel == "buzz" {
		proof.AnswerMessageID, err = format.NewMessageID(time.Now().UTC())
		if err != nil {
			t.Fatal(err)
		}
		proof.EventID = strings.Repeat("d", 64)
	}
	decision := permlearn.Decision{Key: record.Key, Kind: permlearn.KindWrite, AutoAllowRule: record.Question.AutoAllowRule,
		At: time.Now().UTC(), Proof: proof}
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

// Review finding: Block must not replace a write after AMQ may have written the rule.
func TestPermlearnBoardBlockRefusesMidApplyWrite(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withRealPermlearnWriteQuestion)
	application := recordPermlearnWriteMidApply(t, f, "board")
	response := f.serve(f.request(`{"action":"permlearn.block","item":"$ITEM","option":"Keep blocked"}`))
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "rule may already be in settings") ||
		!strings.Contains(response.Body.String(), "passkey") {
		t.Fatalf("block after mid-apply write = %d %s", response.Code, response.Body.String())
	}
	// Review finding: this reply was a plain refusal, and the card said "Not
	// sent ... Nothing reached" with Try again about a recorded answer.
	var refused board.AnswerResult
	if err := json.Unmarshal(response.Body.Bytes(), &refused); err != nil || refused.Outcome != board.OutcomeChoiceSaved || refused.Retry || refused.Indeterminate {
		t.Fatalf("block after mid-apply write is not a saved choice with no second try: %+v, %v", refused, err)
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
	if result := submitPermlearnWriteForTest(t, f, claude.ApplyLearningAutoAllow); !result.OK {
		t.Fatalf("mid-apply passkey retry = %+v", result)
	}
	if closed := permlearnCloseMarkers(t, f.rootDir, f.opener); closed != 1 {
		t.Fatalf("mid-apply retry close markers = %d", closed)
	}
}

// Review finding: a phone-recorded pending write must finish through board passkey retry.
func TestPermlearnBoardRetryCompletesPhoneWrite(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withRealPermlearnWriteQuestion)
	application := recordPermlearnWriteMidApply(t, f, "buzz")
	response := f.serve(f.request(`{"action":"permlearn.block","item":"$ITEM","option":"Keep blocked"}`))
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "passkey") {
		t.Fatalf("block after phone write = %d %s", response.Code, response.Body.String())
	}
	var refused board.AnswerResult
	if err := json.Unmarshal(response.Body.Bytes(), &refused); err != nil || refused.Outcome != board.OutcomeChoiceSaved || refused.Retry || refused.Indeterminate {
		t.Fatalf("block after phone write is not a saved choice with no second try: %+v, %v", refused, err)
	}
	if result := submitPermlearnWriteForTest(t, f, claude.ApplyLearningAutoAllow); !result.OK {
		t.Fatalf("board retry of phone write = %+v", result)
	}
	check, err := openBoardLearningStore(f.rootDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = check.Close() }()
	after, err := check.ShowDeliveredQuestion(f.opener)
	if err != nil || after.Decision == nil || !after.Decision.Applied || after.Decision.RuleWritePending || after.Decision.Proof.Channel != "buzz" {
		t.Fatalf("phone retry decision = %+v, %v", after.Decision, err)
	}
	data, err := os.ReadFile(application.SettingsPath)
	if err != nil || !strings.Contains(string(data), application.Rule) {
		t.Fatalf("phone retry settings = %s, %v", data, err)
	}
	if closed := permlearnCloseMarkers(t, f.rootDir, f.opener); closed != 1 {
		t.Fatalf("phone retry close markers = %d", closed)
	}
}

// signPermlearnWriteHTTP signs the rule write through the served signoff
// routes, with apply in place of the settings write.
func signPermlearnWriteHTTP(t *testing.T, f *answerFixture, apply func(*fsq.DeliveryRoot, string, ...func() (time.Time, error)) error) *httptest.ResponseRecorder {
	t.Helper()
	seed := sha256.Sum256([]byte("permission write fixture"))
	private := ed25519.NewKeyFromSeed(seed[:])
	der, err := x509.MarshalPKIXPublicKey(private.Public())
	if err != nil {
		t.Fatal(err)
	}
	key := passkey.Registered{Name: "laptop", Host: "localhost", CredentialID: "permission-credential", PublicKey: base64.RawURLEncoding.EncodeToString(der), Algorithm: -8}
	live := &board.Live{WriteToken: "fixture-write-authority", Now: f.env.Now, Ctx: t.Context()}
	live.SetSignoffKeys(func(string) ([]passkey.Registered, error) { return []passkey.Registered{key}, nil })
	live.PermlearnDigest = func(ctx context.Context, q board.AnswerRequest) (string, error) {
		state, err := f.store.ReadContext(ctx)
		if err != nil {
			return "", err
		}
		return boardPermlearnWriteDigest(state, q)
	}
	live.Submit = func(ctx context.Context, q board.AnswerRequest) (result board.AnswerResult) {
		if err := f.store.WithAnswerSnapshot(ctx, func(state board.Snapshot) {
			result = submitPermlearnDecision(ctx, f.store, f.env, state, q, apply, func(context.Context) bool { return true })
		}); err != nil {
			t.Error(err)
		}
		return result
	}
	fields := map[string]string{"action": board.ActionPermlearnWrite, "item": f.key, "option": permlearn.WriteDecisionLabel()}
	for _, candidate := range f.model.Inbox.Items {
		if strings.HasSuffix(candidate.ID, "#"+f.opener) {
			fields["item"] = candidate.ID
		}
	}
	return signedHTTPPost(t, live.Handler("fixture-write-authority", "localhost:1234"), private, fields)
}

// Review finding: a board write whose choice was recorded and whose rule was
// not written answered with a plain refusal, and the page showed "Not sent ...
// Nothing reached" about a saved choice. The reply names the saved choice and
// says that a new passkey step can finish it; that retry writes the rule and
// closes the question.
func TestPermlearnBoardWriteSavedButNotAppliedSaysSo(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withRealPermlearnWriteQuestion)
	failed := signPermlearnWriteHTTP(t, f, func(*fsq.DeliveryRoot, string, ...func() (time.Time, error)) error {
		return errors.New("settings could not be read")
	})
	var reply struct {
		Reason, Outcome      string
		Retry, Indeterminate bool
	}
	if err := json.Unmarshal(failed.Body.Bytes(), &reply); err != nil {
		t.Fatalf("reply = %s: %v", failed.Body.String(), err)
	}
	if failed.Code != http.StatusConflict || reply.Outcome != board.OutcomeChoiceSaved || !reply.Retry || reply.Indeterminate || !strings.HasPrefix(reply.Reason, "Choice remembered.") {
		t.Fatalf("write with a failed apply = %d %s", failed.Code, failed.Body.String())
	}
	learningStore, err := openBoardLearningStore(f.rootDir)
	if err != nil {
		t.Fatal(err)
	}
	record, err := learningStore.ShowDeliveredQuestion(f.opener)
	if closeErr := learningStore.Close(); err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	if record.Decision == nil || record.Decision.Kind != permlearn.KindWrite || record.Decision.Applied || permlearnCloseMarkers(t, f.rootDir, f.opener) != 0 {
		t.Fatalf("decision after the failed apply = %+v", record.Decision)
	}
	if retried := signPermlearnWriteHTTP(t, f, claude.ApplyLearningAutoAllow); retried.Code != http.StatusOK {
		t.Fatalf("retry of the saved write = %d %s", retried.Code, retried.Body.String())
	}
	if closed := permlearnCloseMarkers(t, f.rootDir, f.opener); closed != 1 {
		t.Fatalf("close markers after the retry = %d, want 1", closed)
	}
}

// Review finding: the decision file was in place and the sync of its
// directory failed. The board answered with a plain refusal, so the page said
// "Not sent ... Nothing reached" about a choice that the store holds. The
// result is unknown: the page says "Not confirmed" and offers no second send.
func TestPermlearnBoardDecisionWrittenButNotConfirmedIsNotARefusal(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withRealPermlearnWriteQuestion)
	state := filepath.Join(f.rootDir, "extensions", "permlearn", "state.json")
	before, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	// The directory sync fails only after the new decision file is in place.
	restore := fsq.SetPackageSyncDirFaultForTest(func(dir string) error {
		if after, err := os.ReadFile(state); filepath.Clean(dir) == filepath.Dir(state) && err == nil && !bytes.Equal(after, before) {
			return errors.New("directory sync failed")
		}
		return nil
	})
	result := submitPermlearnWriteForTest(t, f, func(*fsq.DeliveryRoot, string, ...func() (time.Time, error)) error {
		t.Error("the rule write ran after an unconfirmed decision write")
		return nil
	})
	restore()
	if !result.Indeterminate || result.OK || result.ID != "" || result.Outcome != "" {
		t.Fatalf("decision with an unconfirmed write = %+v", result)
	}
	learningStore, err := openBoardLearningStore(f.rootDir)
	if err != nil {
		t.Fatal(err)
	}
	record, err := learningStore.ShowDeliveredQuestion(f.opener)
	if closeErr := learningStore.Close(); err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	if record.Decision == nil || record.Decision.Kind != permlearn.KindWrite {
		t.Fatalf("the store does not hold the decision: %+v", record.Decision)
	}
}

// Bead agent-message-queue-e4lw.1 review finding: retry expiry after earlier intent must remain indeterminate without new writes.
func TestPermlearnBoardRetryExpiresBeforeFirstNewWrite(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withRealPermlearnWriteQuestion)
	application := recordPermlearnWriteMidApply(t, f, "buzz")
	before, err := os.ReadFile(application.SettingsPath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	f.env.Now = func() time.Time { return now }
	applied := false
	response := signPermlearnWriteHTTP(t, f, func(root *fsq.DeliveryRoot, questionID string, authorize ...func() (time.Time, error)) error {
		now = now.Add(time.Minute)
		if len(authorize) != 1 {
			t.Fatalf("post-lock authorizers = %d, want 1", len(authorize))
		}
		if _, err := authorize[0](); err != nil {
			return err
		}
		applied = true
		return claude.ApplyLearningAutoAllow(root, questionID)
	})
	var result board.AnswerResult
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	// PR 3063 review finding: the page reads each 4xx as "not sent", but the
	// rule can already be in the settings.
	if response.Code != http.StatusBadGateway {
		t.Fatalf("expired retry HTTP %d: %s", response.Code, response.Body)
	}
	if result.OK || !result.Indeterminate || !strings.Contains(result.Reason, "passkey challenge expired") || applied {
		t.Fatalf("expired retry = %+v applied=%t", result, applied)
	}
	after, err := os.ReadFile(application.SettingsPath)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("expired retry changed settings: %s, %v", after, err)
	}
	if closed := permlearnCloseMarkers(t, f.rootDir, f.opener); closed != 0 {
		t.Fatalf("expired retry close markers = %d, want 0", closed)
	}
	learningStore, err := openBoardLearningStore(f.rootDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = learningStore.Close() }()
	current, err := learningStore.Show(application.Key)
	if err != nil || current.Decision == nil || !current.Decision.RuleWritePending || current.Decision.Applied {
		t.Fatalf("expired retry recovery evidence = %+v, %v", current.Decision, err)
	}
}

// Review finding: a forgotten pending write must not close as a successful board retry.
func TestPermlearnBoardRetryRefusesForgottenWrite(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withRealPermlearnWriteQuestion)
	application := recordPermlearnWriteMidApply(t, f, "buzz")
	if err := os.WriteFile(application.SettingsPath, []byte(`{"autoMode":{"allow":[]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	learningStore, err := openBoardLearningStore(f.rootDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := learningStore.ForgetAutoAllow(application.Key, application.Rule); err != nil {
		t.Fatal(err)
	}
	if err := learningStore.Close(); err != nil {
		t.Fatal(err)
	}
	result := submitPermlearnWriteForTest(t, f, claude.ApplyLearningAutoAllow)
	if result.OK || !strings.Contains(result.Reason, "forgotten") {
		t.Fatalf("forgotten-write retry = %+v", result)
	}
	if closed := permlearnCloseMarkers(t, f.rootDir, f.opener); closed != 0 {
		t.Fatalf("forgotten-write retry closed the question: %d", closed)
	}
	data, err := os.ReadFile(application.SettingsPath)
	if err != nil || strings.Contains(string(data), application.Rule) {
		t.Fatalf("forgotten-write retry changed settings: %s, %v", data, err)
	}
}

// Review finding: a forget after the board snapshot must fail the fresh apply and keep the question open.
func TestPermlearnBoardRetryRefusesForgetBeforeApply(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withRealPermlearnWriteQuestion)
	application := recordPermlearnWriteMidApply(t, f, "buzz")
	learningStore, err := openBoardLearningStore(f.rootDir)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := learningStore.ShowDeliveredQuestion(f.opener)
	if err != nil || snapshot.Decision == nil || snapshot.Decision.AutoAllowForgotten {
		t.Fatalf("board snapshot = %+v, %v", snapshot.Decision, err)
	}
	if err := learningStore.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(application.SettingsPath, []byte(`{"autoMode":{"allow":[]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	apply := func(root *fsq.DeliveryRoot, questionID string, _ ...func() (time.Time, error)) error {
		store := permlearn.StoreFromRoot(root)
		if err := store.ForgetAutoAllow(application.Key, application.Rule); err != nil {
			return err
		}
		return claude.ApplyLearningAutoAllow(root, questionID)
	}
	result := submitPermlearnWriteForTest(t, f, apply)
	// The choice stays recorded, and no retry can finish a forgotten rule.
	if result.OK || result.Reason != permlearn.AutoAllowForgottenMessage || result.Outcome != board.OutcomeChoiceSaved || result.Retry {
		t.Fatalf("forgotten-write retry = %+v", result)
	}
	if closed := permlearnCloseMarkers(t, f.rootDir, f.opener); closed != 0 {
		t.Fatalf("forgotten-write retry closed the question: %d", closed)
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
	// The question is answered in another place: the page must not offer this
	// answer again.
	var refused board.AnswerResult
	if err := json.Unmarshal(response.Body.Bytes(), &refused); err != nil || refused.Outcome != "closed" || refused.Retry || refused.Indeterminate {
		t.Fatalf("different-decision outcome = %+v, %v", refused, err)
	}
	if closed := permlearnCloseMarkers(t, f.rootDir, f.opener); closed != 0 {
		t.Fatalf("different decision closed the question: %d markers", closed)
	}
}

// Review finding: an answer to a permission question whose record is gone came
// back as a plain refusal, so the card said "Not sent" and offered Try again
// for a question that is no longer open. The reply names the outcome "closed".
func TestPermlearnBoardAnswerToAQuestionThatIsGoneIsClosed(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withRealPermlearnQuestion)
	learningStore, err := openBoardLearningStore(f.rootDir)
	if err != nil {
		t.Fatal(err)
	}
	// The owner reset permission learning after the board drew the card.
	if _, err := learningStore.Reset(time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := learningStore.Close(); err != nil {
		t.Fatal(err)
	}
	response := f.serve(f.request(`{"action":"permlearn.block","item":"$ITEM","option":"Keep blocked"}`))
	var refused board.AnswerResult
	if err := json.Unmarshal(response.Body.Bytes(), &refused); err != nil || response.Code != http.StatusConflict || refused.Outcome != "closed" {
		t.Fatalf("answer to a question that is gone = %d %s, %v", response.Code, response.Body.String(), err)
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

// Review finding on the passkey design: a permission-write signature names the
// queue in which the question lies.
func TestPermlearnWriteDigestNamesTheQueue(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn", withRealPermlearnWriteQuestion)
	q := board.AnswerRequest{Action: board.ActionPermlearnWrite, Item: f.key, Option: permlearn.WriteDecisionLabel()}
	for _, item := range f.model.Inbox.Items {
		if strings.HasSuffix(item.ID, "#"+f.opener) {
			q.Item = item.ID
		}
	}
	err := f.store.WithAnswerSnapshot(t.Context(), func(state board.Snapshot) {
		message, record, learningStore, err := boardLearningRecord(state, q.Item)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = learningStore.Close() }()
		own, err := boardPermlearnWriteDigestForRecord(learningStore, message.Root, record, q)
		if err != nil {
			t.Error(err)
		}
		if other, err := boardPermlearnWriteDigestForRecord(learningStore, t.TempDir(), record, q); err != nil || other == own {
			t.Errorf("two queues share a permission-write digest: %v", err)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
}
