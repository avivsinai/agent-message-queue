package machineagent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"fiatjaf.com/nostr"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	amqlock "github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzop"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type learningMentionPosts struct {
	posts
	mention string
}

func (p *learningMentionPosts) Send(ctx context.Context, message buzzop.Message) buzzop.Result {
	if message.Mention != "" {
		p.mention = message.Mention
	}
	return p.posts.Send(ctx, message)
}

func learningRecord(t *testing.T, root *fsq.DeliveryRoot, event permlearn.Event) permlearn.PatternState {
	t.Helper()
	data, err := root.ReadFile("extensions/permlearn/state.json")
	if err != nil {
		t.Fatal(err)
	}
	var state struct {
		Records map[string]permlearn.PatternState `json:"records"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	record, ok := state.Records[string(permlearn.Key(event))]
	if !ok {
		t.Fatal("learning record is missing")
	}
	return record
}

func learningClaimState(t *testing.T, f *standaloneFixture, taskRef string) askPost {
	t.Helper()
	route, ok := f.s.channelRoute(machineChanA)
	if !ok {
		t.Fatal("ask route is missing")
	}
	dir := f.s.askDir(route.Name)
	for _, candidateDir := range []string{dir, filepath.Join(dir, "done")} {
		claims, err := readAskPosts(candidateDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, claim := range claims {
			if claim.TaskRef == taskRef {
				return claim
			}
		}
	}
	t.Fatal("learning claim is missing")
	return askPost{}
}

func learningQuestion(t *testing.T) (*standaloneFixture, *fsq.DeliveryRoot, permlearn.Event, nostr.Event, askPost) {
	t.Setenv("HOME", canonicalTempDir(t))
	return learningQuestionInHome(t, nil)
}

// replyToLearningWritePost first exercises the real closed-gate owner path,
// then replays that signed claim through the enabled inner reconciliation.
func replyToLearningWritePost(t *testing.T, f *standaloneFixture, root *fsq.DeliveryRoot, event permlearn.Event, post nostr.Event, at time.Time) {
	t.Helper()
	replyToDecisionPost(t, f, post, "2", at)
	record := learningRecord(t, root, event)
	route, ok := f.s.channelRoute(machineChanA)
	if !ok {
		t.Fatal("ask route is missing")
	}
	held, found, err := readAskPost(f.s.askDir(route.Name), record.Question.ID)
	if err != nil || !found || held.LearningAfter.IsZero() {
		done, doneFound, doneErr := readAskPost(filepath.Join(f.s.askDir(route.Name), "done"), record.Question.ID)
		if doneErr != nil || !doneFound {
			t.Fatalf("write hold = %t %v / %t %v", found, err, doneFound, doneErr)
		}
		held = done
	}
	advanceLearningWriteCommit(t, f, root, event, held)
}

func advanceLearningWriteCommit(t *testing.T, f *standaloneFixture, root *fsq.DeliveryRoot, event permlearn.Event, held askPost) {
	t.Helper()
	commitAt := held.LearningAfter.Add(learningWriteGrace)
	for now := held.Answer.At; now.Before(commitAt); now = now.Add(machineScanInterval) {
		reconcileLearningWriteForTest(t, f, root, event, now, false)
		state := learningClaimState(t, f, held.TaskRef)
		if state.LearningAttempts > 0 || state.LearningRecorded || state.LearningFailed {
			return
		}
	}
	reconcileLearningWriteForTest(t, f, root, event, commitAt, false)
}

func replyToLearningDenyPost(t *testing.T, f *standaloneFixture, post nostr.Event, at time.Time) {
	t.Helper()
	replyToDecisionPost(t, f, post, "3", at)
	for _, message := range f.agentMessages(machineChanA) {
		if message.Content == learningDenyConfirmText {
			replyToDecisionPost(t, f, message, "3", at.Add(time.Second))
			return
		}
	}
	t.Fatal("Deny confirmation notice is missing")
}

func reconcileLearningWriteForTest(t *testing.T, f *standaloneFixture, root *fsq.DeliveryRoot, event permlearn.Event, now time.Time, initial bool) {
	t.Helper()
	questionID := learningRecord(t, root, event).Question.ID
	route, ok := f.s.channelRoute(machineChanA)
	if !ok {
		t.Fatal("ask route is missing")
	}
	dir := f.s.askDir(route.Name)
	f.s.asks.mu.Lock()
	defer f.s.asks.mu.Unlock()
	for _, candidate := range []string{dir, filepath.Join(dir, "done")} {
		claim, found, err := readAskPost(candidate, questionID)
		if err != nil {
			t.Fatal(err)
		}
		if !found {
			continue
		}
		if initial {
			claim.LearningAttempts = 0
			claim.LearningAfter = time.Time{}
			claim.LearningNotice = false
		}
		claim.LearningRecorded = false
		claim.LearningFailed = false
		claim.LearningApplyFailed = false
		claim.LearningConflict = false
		if !f.s.writeLearningStateLocked(candidate, questionID, claim) {
			t.Fatal("could not reset the test learning claim")
		}
		f.s.reconcileLearningAskLockedWithConsent(candidate, questionID, now, true)
		return
	}
	t.Fatal("learning claim is missing")
}

func shortLearningConsentForTest(t *testing.T, root *fsq.DeliveryRoot, event permlearn.Event, settingsPath, settingsVia string) {
	t.Helper()
	record := learningRecord(t, root, event)
	question := record.Question
	question.AutoAllowRule = "Running exactly `" + event.Part + "`"
	question.SettingsPath = settingsPath
	question.SettingsVia = settingsVia
	identity, err := permlearn.AutoAllowSettingsIdentity(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	question.SettingsIdentity = &identity
	name := question.ID + ".md"
	for _, folder := range []string{"new", "cur"} {
		path := "agents/" + thread.HumanHandle + "/inbox/" + folder + "/" + name
		data, err := root.ReadFile(path)
		if err != nil {
			continue
		}
		message, err := format.ParseMessage(data)
		if err != nil {
			t.Fatal(err)
		}
		decision, ok, err := format.ParseDecision(message.Header.Context)
		if err != nil || !ok || len(decision.Options) != 4 {
			t.Fatalf("record-only fixture options = %+v, %t, %v", decision.Options, ok, err)
		}
		write := format.DecisionOption{Label: permlearn.WriteDecisionLabel(), Summary: permlearn.WriteDecisionSummary(question)}
		decision.Options = []format.DecisionOption{
			{Label: permlearn.RememberOnlyDecisionLabel(), Summary: "Default. Record the choice and write no settings."},
			write,
			{Label: permlearn.DenyDecisionLabel(), Summary: "Deny. Write no settings."},
		}
		decision.Recommended = permlearn.RememberOnlyDecisionLabel()
		decision.Why = "Remember only is the default. Settings change requires the separate explicit write option."
		message.Header.Context[format.DecisionKey] = decision
		message.Body += "\nProposed auto-mode rule: " + question.AutoAllowRule + "\nUser settings file: " + question.SettingsPath + "\n"
		if question.SettingsVia != "" {
			message.Body += "via " + question.SettingsVia + "\n"
		}
		message.Body += "Settings file identity: " + identity.Digest() + "\n"
		data, err = message.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(data)
		question.Digest = hex.EncodeToString(digest[:])
		if _, err := root.WriteFileAtomic("agents/"+thread.HumanHandle+"/inbox/"+folder, name, data, 0o600); err != nil {
			t.Fatal(err)
		}
		stateData, err := root.ReadFile("extensions/permlearn/state.json")
		if err != nil {
			t.Fatal(err)
		}
		var state struct {
			Records map[string]permlearn.PatternState `json:"records"`
		}
		if err := json.Unmarshal(stateData, &state); err != nil {
			t.Fatal(err)
		}
		state.Records[string(record.Key)] = record
		stateData, err = json.Marshal(map[string]any{"version": 1, "records": state.Records})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := root.WriteFileAtomic("extensions/permlearn", "state.json", stateData, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Fatal("record-only fixture question is missing")
}

func learningQuestionInHome(t *testing.T, setupSettings func(home string)) (*standaloneFixture, *fsq.DeliveryRoot, permlearn.Event, nostr.Event, askPost) {
	f := standalone(t)
	binding := liveSession(t, "alpha")
	activeChannel(t, f.s, binding, machineChanA)
	f.groupState(t, machineChanA)
	if err := fsq.EnsureAgentDirs(binding.Root, binding.Handle); err != nil {
		t.Fatal(err)
	}
	root, err := openLearningRoot(binding.Root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	now := time.Now().UTC()
	event := permlearn.Event{Project: "project", ProjectRoot: "/work/project", ProjectID: strings.Repeat("1", 64), Tool: "rg", Part: "rg --count", Shape: "rg --count",
		Denied: true, Risk: permlearn.RiskOther, Reason: "other:rg", At: now}
	if _, err := permlearn.RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	mention := &learningMentionPosts{posts: f.s.posts}
	f.s.posts = mention
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(amqhome.Under(home), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(claude.SettingsPath(home)), 0o700); err != nil {
		t.Fatal(err)
	}
	if setupSettings != nil {
		setupSettings(home)
	}
	settingsPath, settingsVia, err := claude.AutoModeSettingsLocation(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := permlearn.PublishWithSettings(root, binding.Handle, event, now, settingsPath, settingsVia); err != nil {
		t.Fatal(err)
	}
	shortLearningConsentForTest(t, root, event, settingsPath, settingsVia)
	f.s.askTick(now)
	messages := f.agentMessages(machineChanA)
	if len(messages) != 1 {
		t.Fatalf("phone questions = %d", len(messages))
	}
	if mention.mention != f.s.id.Owner {
		t.Fatalf("phone mention = %q", mention.mention)
	}
	record := learningRecord(t, root, event)
	route, ok := f.s.channelRoute(machineChanA)
	if !ok {
		t.Fatal("ask route is missing")
	}
	claim, found, err := readAskPost(f.s.askDir(route.Name), record.Question.ID)
	if err != nil || !found {
		t.Fatalf("ask claim = %t, %v", found, err)
	}
	return f, root, event, messages[0], claim
}

func TestLearningNonWriteAnswersLeaveSettingsUntouched(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer string
		kind   permlearn.Kind
	}{{name: "remember only", answer: "1", kind: permlearn.Kind("remember")}, {name: "deny", answer: "3", kind: permlearn.KindBlock}} {
		t.Run(tc.name, func(t *testing.T) {
			f, root, event, post, claim := learningQuestion(t)
			startAskOwner(t, f)
			if tc.kind == permlearn.KindBlock {
				replyToLearningDenyPost(t, f, post, time.Now())
			} else {
				replyToDecisionPost(t, f, post, tc.answer, time.Now())
			}
			record := learningRecord(t, root, event)
			decision := record.Decision
			if decision == nil || decision.Kind != tc.kind || decision.Applied || decision.RuleAdded ||
				decision.RuleWritePending || decision.AutoAllowRule != "" {
				t.Fatalf("non-write decision = %+v", decision)
			}
			if state := learningClaimState(t, f, claim.TaskRef); state.LearningApplyFailed {
				t.Fatalf("non-write state = %+v", state)
			}
			if _, err := os.Stat(record.Question.SettingsPath); !os.IsNotExist(err) {
				t.Fatalf("non-write answer changed settings: %v", err)
			}
		})
	}
}

func TestLearningWriteConsentWritesExactShownRule(t *testing.T) {
	f, root, event, post, _ := learningQuestion(t)
	startAskOwner(t, f)
	replyToLearningWritePost(t, f, root, event, post, time.Now())
	record := learningRecord(t, root, event)
	if record.Decision == nil {
		t.Fatalf("decision = %+v", record.Decision)
	}
	decision := record.Decision
	if decision.Kind != permlearn.KindWrite || !decision.Applied || !decision.RuleAdded || decision.RuleWritePending ||
		decision.AutoAllowRule != record.Question.AutoAllowRule || decision.Proof.Channel != "buzz" ||
		decision.Proof.EventID == "" || decision.Proof.AnswerMessageID == "" || decision.Proof.QuestionDigest == "" {
		t.Fatalf("decision proof = %+v", decision)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	status, err := claude.VerifyAutoAllowAt(claude.SettingsPath(home), "", nil, decision.AutoAllowRule)
	if err != nil || !status.Present {
		t.Fatalf("verified auto-mode rule = %+v, %v", status, err)
	}
	if answers := inboxPrompts(t, root.Base()); len(answers) != 1 {
		t.Fatalf("answers = %d", len(answers))
	}
}

func TestLearningAllowInvalidSettingsKeepsDecisionUnapplied(t *testing.T) {
	f, root, event, post, claim := learningQuestion(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	path := claude.SettingsPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	invalid := []byte(`{"autoMode":{"allow":[]},}`)
	if err := os.WriteFile(path, invalid, 0o600); err != nil {
		t.Fatal(err)
	}
	startAskOwner(t, f)
	replyToLearningWritePost(t, f, root, event, post, time.Now())
	first := learningClaimState(t, f, claim.TaskRef)
	if first.Answer == nil || !first.LearningApplyFailed || !first.LearningRecorded || !first.LearningFailed {
		t.Fatalf("first apply failure = %+v", first)
	}
	base := first.LearningAfter
	f.s.askTick(base)
	f.s.askTick(base.Add(2 * time.Second))
	record := learningRecord(t, root, event)
	if record.Decision == nil || record.Decision.Kind != permlearn.KindWrite || record.Decision.Applied || record.Decision.RuleWritePending {
		t.Fatalf("invalid settings decision = %+v", record.Decision)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(invalid) {
		t.Fatalf("invalid settings changed: %q, %v", got, err)
	}
	state := learningClaimState(t, f, claim.TaskRef)
	if !state.LearningFailed || !state.LearningApplyFailed || !state.LearningRecorded || !state.LearningNotice {
		t.Fatalf("apply retry state = %+v", state)
	}
}

func TestLearningAllowWrongClassifyTypeStaysUnapplied(t *testing.T) {
	f, root, event, post, claim := learningQuestion(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	path := claude.SettingsPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	original := []byte(`{"autoMode":{"classifyAllShell":"yes","allow":[]}}`)
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	startAskOwner(t, f)
	replyToLearningWritePost(t, f, root, event, post, time.Now())
	first := learningClaimState(t, f, claim.TaskRef)
	if first.Answer == nil || !first.LearningApplyFailed {
		t.Fatalf("wrong-type apply = %+v", first)
	}
	record := learningRecord(t, root, event)
	if record.Decision == nil || record.Decision.Applied || record.Decision.RuleWritePending {
		t.Fatalf("wrong-type decision = %+v", record.Decision)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(original) {
		t.Fatalf("wrong-type settings changed: %q, %v", got, err)
	}
}

func TestLearningWriteChoiceSurvivesStateLockRetries(t *testing.T) {
	f, root, event, post, claim := learningQuestion(t)
	held, err := root.OpenLockFile("extensions/permlearn", "state.lock", 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	locked, err := amqlock.TryLock(held)
	if err != nil || !locked {
		t.Fatalf("learning lock = %t, %v", locked, err)
	}
	startAskOwner(t, f)
	replyToLearningWritePost(t, f, root, event, post, time.Now())
	first := learningClaimState(t, f, claim.TaskRef)
	if first.Answer == nil || first.LearningAttempts != 1 || first.LearningFailed {
		t.Fatalf("first locked write answer = %+v", first)
	}
	base := first.LearningAfter
	reconcileLearningWriteForTest(t, f, root, event, base, false)
	reconcileLearningWriteForTest(t, f, root, event, base.Add(2*time.Second), false)
	lockedState := learningClaimState(t, f, claim.TaskRef)
	if lockedState.LearningAttempts != 3 || lockedState.LearningFailed {
		t.Fatalf("locked write answer became terminal = %+v", lockedState)
	}
	if err := amqlock.Unlock(held); err != nil {
		t.Fatal(err)
	}
	reconcileLearningWriteForTest(t, f, root, event, base.Add(4*time.Second), false)
	record := learningRecord(t, root, event)
	if record.Decision == nil || !record.Decision.Applied {
		t.Fatalf("released-lock decision = %+v", record.Decision)
	}
	state := learningClaimState(t, f, claim.TaskRef)
	if !state.LearningRecorded || state.LearningFailed || state.LearningApplyFailed {
		t.Fatalf("released-lock claim = %+v", state)
	}
	settingsBefore, err := os.ReadFile(record.Question.SettingsPath)
	if err != nil {
		t.Fatal(err)
	}
	registryBefore, err := os.ReadFile(permlearn.SettingsRuleRegistryPath(record.Question.SettingsPath))
	if err != nil {
		t.Fatal(err)
	}
	reconcileLearningWriteForTest(t, f, root, event, base.Add(6*time.Second), false)
	settingsAfter, err := os.ReadFile(record.Question.SettingsPath)
	if err != nil || !bytes.Equal(settingsBefore, settingsAfter) {
		t.Fatalf("second tick rewrote settings: %v", err)
	}
	registryAfter, err := os.ReadFile(permlearn.SettingsRuleRegistryPath(record.Question.SettingsPath))
	if err != nil || !bytes.Equal(registryBefore, registryAfter) {
		t.Fatalf("second tick rewrote registry: %v", err)
	}
}

func TestLearningApplyReplaysAfterWriteDuringStateLock(t *testing.T) {
	f, root, event, post, claim := learningQuestion(t)
	held, err := root.OpenLockFile("extensions/permlearn", "state.lock", 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	locked, err := amqlock.TryLock(held)
	if err != nil || !locked {
		t.Fatalf("learning lock = %t, %v", locked, err)
	}
	startAskOwner(t, f)
	replyToLearningWritePost(t, f, root, event, post, time.Now())
	first := learningClaimState(t, f, claim.TaskRef)
	if first.Answer == nil {
		t.Fatal("answer claim is missing")
	}
	if err := amqlock.Unlock(held); err != nil {
		t.Fatal(err)
	}
	questionID := learningRecord(t, root, event).Question.ID
	if err := permlearn.RecordPhoneDecision(root, questionID, first.Answer.MessageID, first.Answer.Event, first.Answer.Label, first.QuestionDigest, first.Answer.At); err != nil {
		t.Fatal(err)
	}
	application, err := permlearn.AutoAllowForQuestion(root, questionID)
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
	before, err := os.ReadFile(application.SettingsPath)
	if err != nil {
		t.Fatal(err)
	}
	locked, err = amqlock.TryLock(held)
	if err != nil || !locked {
		t.Fatalf("post-write learning lock = %t, %v", locked, err)
	}
	route, _ := f.s.channelRoute(machineChanA)
	dir := f.s.askDir(route.Name)
	if _, found, err := readAskPost(dir, questionID); err != nil || !found {
		dir = filepath.Join(dir, "done")
	}
	state := learningClaimState(t, f, claim.TaskRef)
	state.LearningAfter = time.Time{}
	if err := f.s.writeAskPostState(dir, questionID, state); err != nil {
		t.Fatal(err)
	}
	reconcileLearningWriteForTest(t, f, root, event, time.Now().Add(time.Minute), false)
	if state := learningClaimState(t, f, claim.TaskRef); state.LearningRecorded {
		t.Fatalf("claim completed while the state lock was held: %+v", state)
	}
	if err := amqlock.Unlock(held); err != nil {
		t.Fatal(err)
	}
	reconcileLearningWriteForTest(t, f, root, event, time.Now().Add(2*time.Minute), false)
	record := learningRecord(t, root, event)
	if record.Decision == nil || !record.Decision.Applied || record.Decision.RuleWritePending {
		t.Fatalf("post-write replay decision = %+v", record.Decision)
	}
	after, err := os.ReadFile(application.SettingsPath)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("replay rewrote settings: %v", err)
	}
	registryData, err := os.ReadFile(permlearn.SettingsRuleRegistryPath(application.SettingsPath))
	if err != nil || strings.Contains(string(registryData), "pending") {
		t.Fatalf("replay left pending registry ownership: %s, %v", registryData, err)
	}
	if !record.Decision.RuleAdded {
		t.Fatal("replay lost AMQ's original add intent")
	}
	registry, err = permlearn.OpenSettingsRuleRegistry(application.SettingsPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = registry.Close() }()
	remove, _, err := registry.SettingsRuleForgetAction(application.SettingsPath, application.Rule, reference)
	if err != nil || !remove {
		t.Fatalf("replay rule is not removable AMQ ownership: %t, %v", remove, err)
	}
	store := permlearn.StoreFromRoot(root)
	removed, err := claude.CommitAutoAllowForgetAt(application.SettingsPath, application.SettingsVia, record.Decision.SettingsIdentity, application.Rule,
		func() (bool, error) { return true, nil }, func() error {
			if err := registry.CommitSettingsRuleForget(application.SettingsPath, application.Rule, reference); err != nil {
				return err
			}
			return store.ForgetAutoAllow(application.Key, application.Rule)
		})
	if err != nil || !removed {
		t.Fatalf("forget did not remove replayed AMQ rule: %t, %v", removed, err)
	}
}

func TestLearningQuestionLockRetriesEndWithOneTerminalNotice(t *testing.T) {
	f, root, event, post, claim := learningQuestion(t)
	held, err := root.OpenLockFile("extensions/permlearn", "state.lock", 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	locked, err := amqlock.TryLock(held)
	if err != nil || !locked {
		t.Fatalf("learning lock = %t, %v", locked, err)
	}
	defer func() { _ = amqlock.Unlock(held) }()
	startAskOwner(t, f)
	replyToLearningDenyPost(t, f, post, time.Now())
	first := learningClaimState(t, f, claim.TaskRef)
	if first.Answer == nil {
		t.Fatal("answer claim is missing")
	}
	if delta := first.LearningAfter.Sub(first.Answer.At); delta != 2*time.Second {
		t.Fatalf("first backoff = %s", delta)
	}
	base := first.LearningAfter
	f.s.askTick(base.Add(-time.Second))
	if state := learningClaimState(t, f, claim.TaskRef); state.LearningAttempts != 1 {
		t.Fatalf("retry ran before two seconds: %+v", state)
	}
	f.s.askTick(base)
	f.s.askTick(base.Add(2 * time.Second))
	record := learningRecord(t, root, event)
	if record.Decision != nil {
		t.Fatalf("failed answer was recorded: %+v", record.Decision)
	}
	state := learningClaimState(t, f, claim.TaskRef)
	if state.LearningAttempts != 3 || !state.LearningFailed || !state.LearningNotice {
		t.Fatalf("retry state = %+v", state)
	}
	notices := 0
	for _, message := range f.agentMessages(machineChanA) {
		if message.Content == "Not recorded. Answer in the terminal." {
			notices++
		}
	}
	if notices != 1 {
		t.Fatalf("terminal notices = %d", notices)
	}
	if answers := inboxPrompts(t, root.Base()); len(answers) != 1 {
		t.Fatalf("retry delivered another answer: %d", len(answers))
	}
	f.s.askTick(base.Add(4 * time.Second))
	noticesAfter := 0
	for _, message := range f.agentMessages(machineChanA) {
		if message.Content == "Not recorded. Answer in the terminal." {
			noticesAfter++
		}
	}
	if noticesAfter != 1 {
		t.Fatalf("terminal notices after retry = %d", noticesAfter)
	}
}

func TestLearningQuestionCloseRetriesWithoutOwnerNotice(t *testing.T) {
	f, root, event, _, claim := learningQuestion(t)
	record := learningRecord(t, root, event)
	if err := os.Remove(filepath.Join(fsq.AgentInboxNew(claim.Root, "user"), record.Question.ID+".md")); err != nil {
		t.Fatal(err)
	}
	held, err := root.OpenLockFile("extensions/permlearn", "state.lock", 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	locked, err := amqlock.TryLock(held)
	if err != nil || !locked {
		t.Fatalf("learning lock = %t, %v", locked, err)
	}
	oldStderr := os.Stderr
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = writer
	defer func() { os.Stderr = oldStderr }()
	f.s.askTick(time.Now())
	first := learningClaimState(t, f, claim.TaskRef)
	if first.LearningAttempts != 1 || first.LearningFailed || first.LearningNotice {
		t.Fatalf("first close failure = %+v", first)
	}
	base := first.LearningAfter
	f.s.askTick(base.Add(-time.Second))
	if state := learningClaimState(t, f, claim.TaskRef); state.LearningAttempts != 1 {
		t.Fatalf("close retried early: %+v", state)
	}
	f.s.askTick(base)
	f.s.askTick(base.Add(2 * time.Second))
	state := learningClaimState(t, f, claim.TaskRef)
	if state.LearningAttempts != 3 || state.LearningFailed || state.LearningNotice {
		t.Fatalf("close stopped after three attempts: %+v", state)
	}
	for _, message := range f.agentMessages(machineChanA) {
		if strings.HasPrefix(message.Content, "Not recorded") {
			t.Fatalf("close sent an owner notice: %q", message.Content)
		}
	}
	if err := amqlock.Unlock(held); err != nil {
		t.Fatal(err)
	}
	success := base.Add(4 * time.Second)
	f.s.askTick(success)
	state = learningClaimState(t, f, claim.TaskRef)
	if !state.LearningClosed || state.LearningFailed {
		t.Fatalf("close did not finish after unlock: %+v", state)
	}
	record = learningRecord(t, root, event)
	if record.Published || !record.SuppressUntil.Equal(success.Add(7*24*time.Hour)) {
		t.Fatalf("close suppression = %+v", record)
	}
	_ = writer.Close()
	os.Stderr = oldStderr
	diagnostic, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(string(diagnostic), ": attempt "); count != 1 {
		t.Fatalf("close failure logs = %d: %q", count, diagnostic)
	}
}

func TestLearningQuestionTerminalConflictSendsOneNotice(t *testing.T) {
	f, root, event, post, claim := learningQuestion(t)
	held, err := root.OpenLockFile("extensions/permlearn", "state.lock", 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	locked, err := amqlock.TryLock(held)
	if err != nil || !locked {
		t.Fatalf("learning lock = %t, %v", locked, err)
	}
	startAskOwner(t, f)
	replyToLearningWritePost(t, f, root, event, post, time.Now())
	if err := amqlock.Unlock(held); err != nil {
		t.Fatal(err)
	}
	decisionRoot, err := openLearningRoot(root.Base())
	if err != nil {
		t.Fatal(err)
	}
	store := permlearn.StoreFromRoot(decisionRoot)
	record := learningRecord(t, root, event)
	if err := store.Record(permlearn.Decision{Key: record.Key, Kind: permlearn.KindBlock,
		At: time.Now().UTC(), Proof: permlearn.OwnerProof{Channel: "terminal"}}); err != nil {
		t.Fatal(err)
	}
	_ = store.Close()
	next := learningClaimState(t, f, claim.TaskRef).LearningAfter
	reconcileLearningWriteForTest(t, f, root, event, next, false)
	f.s.askTick(next)
	state := learningClaimState(t, f, claim.TaskRef)
	if !state.LearningFailed || !state.LearningConflict || !state.LearningNotice || state.LearningAttempts != 2 {
		t.Fatalf("conflict state = %+v", state)
	}
	conflicts, generic := 0, 0
	for _, message := range f.agentMessages(machineChanA) {
		if message.Content == "Not recorded: already decided elsewhere." {
			conflicts++
		}
		if message.Content == "Not recorded. Answer in the terminal." {
			generic++
		}
	}
	if conflicts != 1 || generic != 0 {
		t.Fatalf("conflict notices = %d, generic notices = %d", conflicts, generic)
	}
	record = learningRecord(t, root, event)
	if record.Decision == nil || record.Decision.Kind != permlearn.KindBlock {
		t.Fatalf("terminal decision = %+v", record.Decision)
	}
}

type learningBlockingNoticePosts struct {
	posts
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (p *learningBlockingNoticePosts) Send(ctx context.Context, message buzzop.Message) buzzop.Result {
	if strings.HasPrefix(string(message.Key), "permlearn/failure/") {
		p.once.Do(func() { close(p.started) })
		<-p.release
		return buzzop.Result{Outcome: buzzop.NotSent}
	}
	return p.posts.Send(ctx, message)
}

func TestLearningNoticeDoesNotHoldAskLock(t *testing.T) {
	f, root, event, _, claim := learningQuestion(t)
	record := learningRecord(t, root, event)
	route, _ := f.s.channelRoute(machineChanA)
	claim.LearningFailed = true
	if err := f.s.writeAskPostState(f.s.askDir(route.Name), record.Question.ID, claim); err != nil {
		t.Fatal(err)
	}
	blocked := &learningBlockingNoticePosts{posts: f.s.posts, started: make(chan struct{}), release: make(chan struct{})}
	f.s.posts = blocked
	oldStderr := os.Stderr
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = writer
	defer func() { os.Stderr = oldStderr }()
	done := make(chan struct{})
	go func() {
		f.s.askTick(time.Now())
		close(done)
	}()
	select {
	case <-blocked.started:
	case <-time.After(5 * time.Second):
		t.Fatal("notice send did not start")
	}
	locked := f.s.asks.mu.TryLock()
	if locked {
		f.s.asks.mu.Unlock()
	}
	close(blocked.release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("notice send did not finish")
	}
	if !locked {
		t.Fatal("notice send held asks.mu")
	}
	f.s.askTick(time.Now().Add(2 * time.Second))
	_ = writer.Close()
	os.Stderr = oldStderr
	diagnostic, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(string(diagnostic), "terminal notice was not sent"); count != 1 {
		t.Fatalf("notice warnings = %d: %q", count, diagnostic)
	}
	state := learningClaimState(t, f, claim.TaskRef)
	if !state.LearningNoticeWarned || state.LearningNotice {
		t.Fatalf("unsent notice state = %+v", state)
	}
}

func TestLearningQuestionExpirySuppressesForSevenDays(t *testing.T) {
	f, root, event, _, _ := learningQuestion(t)
	record := learningRecord(t, root, event)
	route, _ := f.s.channelRoute(machineChanA)
	claims, err := readAskPosts(f.s.askDir(route.Name))
	if err != nil {
		t.Fatal(err)
	}
	claim := claims[record.Question.ID]
	if err := os.Remove(filepath.Join(fsq.AgentInboxNew(claim.Root, "user"), record.Question.ID+".md")); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	f.s.askTick(now)
	record = learningRecord(t, root, event)
	if record.Published || !record.SuppressUntil.Equal(now.Add(7*24*time.Hour)) {
		t.Fatalf("expired record = %+v", record)
	}
}
