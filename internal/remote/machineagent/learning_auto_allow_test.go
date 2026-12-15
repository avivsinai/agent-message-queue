package machineagent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
)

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
	replyToDecisionPost(t, f, post, "2", time.Now())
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
	replyToDecisionPost(t, f, post, "2", time.Now())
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
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".amq", "extensions", "permlearn", "settings-rules.json")); !os.IsNotExist(err) {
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
	replyToDecisionPost(t, f, post, "2", time.Now())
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
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	registry, err := permlearn.OpenSettingsRuleRegistry(home)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = registry.Close() }()
	remove, _, err := registry.SettingsRuleForgetAction(finalPath, record.Question.AutoAllowRule, permlearn.SettingsRuleReference(root, record.Key))
	if err != nil || !remove {
		t.Fatalf("final-target registry ownership = %t, %v", remove, err)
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
			replyToDecisionPost(t, f, post, "2", time.Now())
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
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	registryPath := filepath.Join(home, ".amq", "extensions", "permlearn", "settings-rules.json")
	if err := os.MkdirAll(filepath.Dir(registryPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(registryPath, []byte("bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(registryPath) })
	record := learningRecord(t, root, event)
	startAskOwner(t, f)
	replyToDecisionPost(t, f, post, "2", time.Now())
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
	replyToDecisionPost(t, f, post, "2", time.Now())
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
