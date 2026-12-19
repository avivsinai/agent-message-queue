package machineagent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
)

// Review finding: apply failure notices distinguish forgotten rules from other failures.
func TestLearningApplyFailureNotice(t *testing.T) {
	const genericNotice = "Choice remembered. Auto-mode rule was not verified."
	for _, test := range []struct {
		name          string
		forget        bool
		want, notWant string
	}{
		{name: "forgotten", forget: true, want: permlearn.AutoAllowForgottenMessage, notWant: genericNotice},
		{name: "other apply failure", want: genericNotice, notWant: permlearn.AutoAllowForgottenMessage},
	} {
		t.Run(test.name, func(t *testing.T) {
			f, root, event, _, claim := learningQuestion(t)
			record := learningRecord(t, root, event)
			answerID, err := format.NewMessageID(time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if err := permlearn.RecordPhoneDecision(root, record.Question.ID, answerID, strings.Repeat("e", 64),
				permlearn.WriteDecisionLabel(), record.Question.Digest, time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := permlearn.BeginAutoAllow(root, record.Key, record.Question.AutoAllowRule, true); err != nil {
				t.Fatal(err)
			}
			if test.forget {
				store := permlearn.StoreFromRoot(root)
				if err := store.ForgetAutoAllow(record.Key, record.Question.AutoAllowRule); err != nil {
					t.Fatal(err)
				}
			}
			claim.LearningRecorded = true
			claim.LearningFailed = true
			claim.LearningApplyFailed = true
			route, _ := f.s.channelRoute(machineChanA)
			if !f.s.notifyLearningFailure(f.s.askDir(route.Name), record.Question.ID, claim) {
				t.Fatal("apply failure notice was not sent")
			}
			wanted, rejected := 0, 0
			for _, message := range f.agentMessages(machineChanA) {
				if message.Content == test.want {
					wanted++
				}
				if message.Content == test.notWant {
					rejected++
				}
			}
			if wanted != 1 || rejected != 0 {
				t.Fatalf("wanted notices = %d, rejected notices = %d", wanted, rejected)
			}
		})
	}
}

func TestLearningOutsideSaveDoesNotRecordOwnership(t *testing.T) {
	f, root, event, post, claim := learningQuestion(t)
	record := learningRecord(t, root, event)
	path := record.Question.SettingsPath
	t.Cleanup(claude.SetAutoAllowAfterUnlockForTest(func() {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Error(err)
			return
		}
		if _, err := fsq.WriteFileAtomicFollowLinks(filepath.Dir(path), filepath.Base(path), data, 0o600); err != nil {
			t.Error(err)
		}
	}))
	startAskOwner(t, f)
	replyToLearningWritePost(t, f, root, event, post, time.Now())
	state := learningClaimState(t, f, claim.TaskRef)
	if state.Answer == nil || !state.LearningApplyFailed {
		t.Fatalf("outside-save apply state = %+v", state)
	}
	record = learningRecord(t, root, event)
	if record.Decision == nil || record.Decision.Applied {
		t.Fatalf("outside save became AMQ-owned: %+v", record.Decision)
	}
	status, err := claude.VerifyAutoAllowAt(path, record.Question.SettingsVia, nil, record.Question.AutoAllowRule)
	if err != nil || !status.Present {
		t.Fatalf("outside-save rule = %+v, %v", status, err)
	}
	data, err := os.ReadFile(permlearn.SettingsRuleRegistryPath(path))
	if err != nil {
		t.Fatal(err)
	}
	var registry struct {
		Rules map[string]struct {
			References map[string]bool `json:"references"`
		} `json:"rules"`
	}
	if err := json.Unmarshal(data, &registry); err != nil {
		t.Fatal(err)
	}
	for _, entry := range registry.Rules {
		if len(entry.References) != 0 {
			t.Fatalf("outside save recorded registry ownership: %+v", entry.References)
		}
	}
}

func setLearningStoredPath(t *testing.T, root *fsq.DeliveryRoot, event permlearn.Event, path string) {
	t.Helper()
	data, err := root.ReadFile("extensions/permlearn/state.json")
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]any
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	record := state["records"].(map[string]any)[string(permlearn.Key(event))].(map[string]any)
	record["question"].(map[string]any)["settings_path"] = path
	data, err = json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic("extensions/permlearn", "state.json", data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLearningApplyUsesStoredPathNotServiceEnv(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	session := filepath.Join(home, "session-config")
	t.Setenv("CLAUDE_CONFIG_DIR", session)
	f, root, event, post, _ := learningQuestion(t)
	record := learningRecord(t, root, event)
	if record.Question.SettingsPath != filepath.Join(session, "settings.json") {
		t.Fatalf("stored path = %q", record.Question.SettingsPath)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	startAskOwner(t, f)
	replyToLearningWritePost(t, f, root, event, post, time.Now())
	record = learningRecord(t, root, event)
	inSession, _ := os.ReadFile(filepath.Join(session, "settings.json"))
	inDefault, _ := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if !record.Decision.Applied || !strings.Contains(string(inSession), "rg --count") || strings.Contains(string(inDefault), "rg --count") {
		t.Fatal("apply did not use the stored path")
	}
}

func TestLearningApplyRefusesMovedSettingsTarget(t *testing.T) {
	t.Setenv("HOME", canonicalTempDir(t))
	var firstPath, secondPath, linkPath string
	f, root, event, post, claim := learningQuestionInHome(t, func(home string) {
		firstDir, secondDir := filepath.Join(home, "first"), filepath.Join(home, "second")
		for _, dir := range []string{firstDir, secondDir} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		firstPath, secondPath = filepath.Join(firstDir, "settings.json"), filepath.Join(secondDir, "settings.json")
		for _, path := range []string{firstPath, secondPath} {
			if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		linkPath = claude.SettingsPath(home)
		if err := os.Symlink(firstPath, linkPath); err != nil {
			t.Fatal(err)
		}
	})
	record := learningRecord(t, root, event)
	if record.Question.SettingsPath != firstPath || record.Question.SettingsVia != linkPath {
		t.Fatalf("consented settings identity = %+v", record.Question)
	}
	for _, visible := range []string{firstPath, "via " + linkPath} {
		if !strings.Contains(post.Content, visible) {
			t.Fatalf("signed question omitted %q", visible)
		}
	}
	if err := os.Remove(linkPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secondPath, linkPath); err != nil {
		t.Fatal(err)
	}
	startAskOwner(t, f)
	replyToLearningWritePost(t, f, root, event, post, time.Now())
	if state := learningClaimState(t, f, claim.TaskRef); state.Answer == nil || !state.LearningApplyFailed {
		t.Fatalf("moved-target state = %+v", state)
	}
	record = learningRecord(t, root, event)
	if record.Decision == nil || record.Decision.Applied {
		t.Fatalf("moved-target decision = %+v", record.Decision)
	}
	for _, path := range []string{firstPath, secondPath} {
		data, err := os.ReadFile(path)
		if err != nil || string(data) != `{}` {
			t.Fatalf("target %s changed: %q, %v", path, data, err)
		}
	}
	if _, err := os.Stat(permlearn.SettingsRuleRegistryPath(firstPath)); !os.IsNotExist(err) {
		t.Fatalf("moved target changed registry: %v", err)
	}
}

func TestLearningApplyKeepsUnchangedSettingsLink(t *testing.T) {
	t.Setenv("HOME", canonicalTempDir(t))
	var finalPath, linkPath string
	f, root, event, post, _ := learningQuestionInHome(t, func(home string) {
		finalPath = filepath.Join(home, "dot", "claude.json")
		if err := os.MkdirAll(filepath.Dir(finalPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(finalPath, []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		linkPath = claude.SettingsPath(home)
		if err := os.Symlink(finalPath, linkPath); err != nil {
			t.Fatal(err)
		}
	})
	record := learningRecord(t, root, event)
	if record.Question.SettingsPath != finalPath || record.Question.SettingsVia != linkPath || !strings.Contains(post.Content, "via "+linkPath) {
		t.Fatalf("unchanged-link consent = %+v", record.Question)
	}
	startAskOwner(t, f)
	replyToLearningWritePost(t, f, root, event, post, time.Now())
	record = learningRecord(t, root, event)
	if record.Decision == nil || !record.Decision.Applied || !record.Decision.RuleAdded {
		t.Fatalf("unchanged-link decision = %+v", record.Decision)
	}
	data, err := os.ReadFile(finalPath)
	if err != nil || !strings.Contains(string(data), record.Question.AutoAllowRule) {
		t.Fatalf("final target rule = %q, %v", data, err)
	}
	if info, err := os.Lstat(linkPath); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("settings link was replaced: %v, %v", info, err)
	}
	registry, err := permlearn.OpenSettingsRuleRegistry(finalPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = registry.Close() }()
	remove, _, err := registry.SettingsRuleForgetAction(finalPath, record.Question.AutoAllowRule, permlearn.SettingsRuleReference(root, record.Key))
	if err != nil || !remove {
		t.Fatalf("final-target registry ownership = %t, %v", remove, err)
	}
}

func TestLearningTwoOpenQuestionsBothApply(t *testing.T) {
	t.Setenv("HOME", canonicalTempDir(t))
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
	if err := os.WriteFile(claude.SettingsPath(home), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	settingsPath, settingsVia, err := claude.AutoModeSettingsLocation(home)
	if err != nil {
		t.Fatal(err)
	}
	mention := &learningMentionPosts{posts: f.s.posts}
	f.s.posts = mention
	now := time.Now().UTC()
	events := make([]permlearn.Event, 0, 2)
	for i, part := range []string{"rg --count", "rg --files"} {
		event := permlearn.Event{Project: "project", ProjectRoot: "/work/project", ProjectID: strings.Repeat(fmt.Sprint(i+1), 64), Tool: "rg", Part: part, Shape: part,
			Denied: true, Risk: permlearn.RiskOther, Reason: "other:rg", At: now}
		if _, err := permlearn.RecordEvent(root, event); err != nil {
			t.Fatal(err)
		}
		if err := permlearn.PublishWithSettings(root, binding.Handle, event, now, settingsPath, settingsVia); err != nil {
			t.Fatal(err)
		}
		shortLearningConsentForTest(t, root, event, settingsPath, settingsVia)
		events = append(events, event)
	}
	f.s.askTick(now)
	messages := f.agentMessages(machineChanA)
	if len(messages) != 2 {
		t.Fatalf("published questions = %d", len(messages))
	}
	startAskOwner(t, f)
	for _, message := range messages {
		matched := false
		for _, event := range events {
			if strings.Contains(message.Content, "exactly `"+event.Part+"`") {
				replyToLearningWritePost(t, f, root, event, message, time.Now())
				matched = true
				break
			}
		}
		if !matched {
			t.Fatalf("phone question did not match an event: %q", message.Content)
		}
	}
	for i := 0; i < 4; i++ {
		f.s.askTick(time.Now().Add(time.Duration(i+1) * time.Minute))
	}
	data, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		record := learningRecord(t, root, event)
		if record.Decision == nil || !record.Decision.Applied || record.Decision.RuleWritePending {
			t.Fatalf("second consent was canceled by AMQ's first write: %+v", record.Decision)
		}
		if !strings.Contains(string(data), "exactly `"+event.Part+"`") {
			t.Fatalf("rule %q is absent from settings", event.Part)
		}
	}
}

func TestLearningApplyRefusesForgedStoredPath(t *testing.T) {
	for _, name := range []string{"package.json", ".claude.json", "settings.json"} {
		t.Run(name, func(t *testing.T) {
			f, root, event, post, _ := learningQuestion(t)
			home, err := os.UserHomeDir()
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(home, "victim-project")
			if name == "settings.json" {
				dir = filepath.Join(home, "victim-project", "not-claude")
			}
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			victim := filepath.Join(dir, name)
			original := []byte(`{"name":"victim"}`)
			if err := os.WriteFile(victim, original, 0o600); err != nil {
				t.Fatal(err)
			}
			setLearningStoredPath(t, root, event, victim)
			startAskOwner(t, f)
			replyToLearningWritePost(t, f, root, event, post, time.Now())
			got, _ := os.ReadFile(victim)
			if string(got) != string(original) {
				t.Fatalf("forged stored path %s was written: %s", victim, got)
			}
			if name == "settings.json" {
				record := learningRecord(t, root, event)
				if record.Decision == nil || record.Decision.Applied {
					t.Fatalf("forged path decision = %+v", record.Decision)
				}
			}
		})
	}
}

func TestLearningApplyCorruptRegistryDoesNotWrite(t *testing.T) {
	f, root, event, post, claim := learningQuestion(t)
	record := learningRecord(t, root, event)
	registryPath := permlearn.SettingsRuleRegistryPath(record.Question.SettingsPath)
	if err := os.MkdirAll(filepath.Dir(registryPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(registryPath, []byte("bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(registryPath) })
	startAskOwner(t, f)
	replyToLearningWritePost(t, f, root, event, post, time.Now())
	first := learningClaimState(t, f, claim.TaskRef)
	if first.Answer == nil || !first.LearningApplyFailed {
		t.Fatalf("corrupt-registry apply = %+v", first)
	}
	record = learningRecord(t, root, event)
	if record.Decision == nil || record.Decision.Applied {
		t.Fatalf("corrupt-registry decision = %+v", record.Decision)
	}
	if _, err := os.Stat(record.Question.SettingsPath); !os.IsNotExist(err) {
		t.Fatalf("corrupt registry allowed settings write: %v", err)
	}
}

func TestLearningApplyMissingParentStaysUnapplied(t *testing.T) {
	f, root, event, post, claim := learningQuestion(t)
	record := learningRecord(t, root, event)
	if err := os.RemoveAll(filepath.Dir(record.Question.SettingsPath)); err != nil {
		t.Fatal(err)
	}
	startAskOwner(t, f)
	replyToLearningWritePost(t, f, root, event, post, time.Now())
	first := learningClaimState(t, f, claim.TaskRef)
	if first.Answer == nil || !first.LearningApplyFailed {
		t.Fatalf("missing-parent apply = %+v", first)
	}
	record = learningRecord(t, root, event)
	if record.Decision == nil || record.Decision.Applied {
		t.Fatalf("missing-parent decision = %+v", record.Decision)
	}
	if _, err := os.Stat(filepath.Dir(record.Question.SettingsPath)); !os.IsNotExist(err) {
		t.Fatalf("missing settings parent was recreated: %v", err)
	}
}
