package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/presence"
)

func TestRulesChangeStepsByRole(t *testing.T) {
	for _, tc := range []struct {
		role string
		want string
	}{
		{"lead", "the amq-lead and amq-cli skills"},
		{"builder", "the amq-builder and amq-cli skills"},
		{"coder", "the amq-builder and amq-cli skills"},
		{"reviewer", "the amq-reviewer and amq-cli skills"},
		{"", "your role skill and the amq-cli skill"},
		{"other", "your role skill and the amq-cli skill"},
	} {
		t.Run(tc.role, func(t *testing.T) {
			body := rulesChangeSteps(tc.role, "v1.4.0")
			if !strings.Contains(body, "AMQ v1.4.0 rules changed") || !strings.Contains(body, tc.want) ||
				!strings.Contains(body, "run amq doctor") || !strings.Contains(body, "restart the agent") {
				t.Fatalf("steps = %q, want version, %q, doctor and restart", body, tc.want)
			}
		})
	}
}

func TestCurrentRulesVersionUsesNewerInstalledSkill(t *testing.T) {
	t.Chdir(t.TempDir())
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeRulesChangeSkill(t, home, "1.4.0")
	if got := currentRulesVersion("1.3.0"); got != "v1.4.0" {
		t.Fatalf("rules version = %q, want v1.4.0", got)
	}
	if got := currentRulesVersion("dev"); got != "" {
		t.Fatalf("development rules version = %q, want none", got)
	}
}

func TestCoopSessionStartAnnouncesSkillChangeOnce(t *testing.T) {
	clearSendMailboxTestEnv(t)
	t.Chdir(t.TempDir())
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := initializedSendMailboxRoot(t, "coder", "peer")
	t.Setenv(envRoot, root)
	t.Setenv(envMe, "coder")
	writeRulesChangeIdentity(t, root, "coder", "coder")
	writeRulesChangeIdentity(t, root, "peer", "reviewer")
	if err := presence.Write(root, presence.New("peer", "active", "", time.Now())); err != nil {
		t.Fatal(err)
	}
	writeRulesChangeSkill(t, home, "1.3.0")
	oldVersion := cliVersion
	cliVersion = "1.3.0"
	t.Cleanup(func() { cliVersion = oldVersion })

	// The first SessionStart establishes a baseline without calling it a change.
	_, baselineStderr, err := captureEnvOutput(t, func() error {
		return writeCoopSessionStart(os.Stdout, strings.NewReader("{}"), time.Now())
	})
	if err != nil {
		t.Fatalf("baseline SessionStart: %v", err)
	}
	for _, seat := range []string{"coder", "peer"} {
		if got := len(rulesChangeInboxMessages(t, root, seat)); got != 0 {
			t.Fatalf("baseline delivered %d notices to %s", got, seat)
		}
	}
	if baselineStderr != "" {
		t.Fatalf("baseline SessionStart stderr = %q", baselineStderr)
	}

	writeRulesChangeSkill(t, home, "1.4.0")
	for run := 0; run < 2; run++ {
		_, stderr, err := captureEnvOutput(t, func() error {
			return writeCoopSessionStart(os.Stdout, strings.NewReader("{}"), time.Now())
		})
		if err != nil || stderr != "" {
			t.Fatalf("SessionStart run %d: stderr=%q err=%v", run+1, stderr, err)
		}
	}
	for _, seat := range []string{"coder", "peer"} {
		messages := rulesChangeInboxMessages(t, root, seat)
		if len(messages) != 1 {
			t.Fatalf("%s inbox has %d messages, want one after the change and one repeat", seat, len(messages))
		}
		if messages[0].Header.Subject != "AMQ rules changed: v1.4.0" {
			t.Fatalf("%s subject = %q", seat, messages[0].Header.Subject)
		}
	}
	if body := rulesChangeInboxMessages(t, root, "peer")[0].Body; !strings.Contains(body, "amq-reviewer") {
		t.Fatalf("reviewer steps = %q", body)
	}
}

func TestCoopSessionStartSeedsFirstVersionWithoutNotice(t *testing.T) {
	for _, tc := range []struct {
		name          string
		matchingSkill bool
	}{
		{name: "matching skill", matchingSkill: true},
		{name: "no skill"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearSendMailboxTestEnv(t)
			t.Chdir(t.TempDir())
			home := t.TempDir()
			t.Setenv("HOME", home)
			root := initializedSendMailboxRoot(t, "coder", "peer")
			t.Setenv(envRoot, root)
			t.Setenv(envMe, "coder")
			if err := presence.Write(root, presence.New("peer", "active", "", time.Now())); err != nil {
				t.Fatal(err)
			}
			if tc.matchingSkill {
				writeRulesChangeSkill(t, home, "1.4.0")
			}
			oldVersion := cliVersion
			cliVersion = "1.4.0"
			t.Cleanup(func() { cliVersion = oldVersion })

			var stderr string
			for run := 0; run < 2; run++ {
				_, runStderr, err := captureEnvOutput(t, func() error {
					return writeCoopSessionStart(os.Stdout, strings.NewReader("{}"), time.Now())
				})
				if err != nil {
					t.Fatalf("SessionStart run %d: %v", run+1, err)
				}
				stderr += runStderr
			}
			for _, seat := range []string{"coder", "peer"} {
				if got := len(rulesChangeInboxMessages(t, root, seat)); got != 0 {
					t.Fatalf("fresh %s received %d notices, want none", seat, got)
				}
				state, recorded, err := readRulesChangeState(root, seat)
				if err != nil || !recorded || state.Version != "v1.4.0" {
					t.Fatalf("%s baseline = %+v, recorded=%t, err=%v", seat, state, recorded, err)
				}
			}
			if stderr != "" {
				t.Fatalf("SessionStart stderr = %q", stderr)
			}
		})
	}
}

func TestRulesChangeNoticeRetriesFailedDelivery(t *testing.T) {
	clearSendMailboxTestEnv(t)
	t.Chdir(t.TempDir())
	t.Setenv("HOME", t.TempDir())
	root := initializedSendMailboxRoot(t, "coder")
	if err := presence.Write(root, presence.New("coder", "active", "", time.Now())); err != nil {
		t.Fatal(err)
	}
	sent := fsq.AgentOutboxSent(root, "coder")
	if err := os.RemoveAll(sent); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sent, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := notifyLiveSeatsRulesChanged(root, "", "v1.4.0", false, true); err == nil {
		t.Fatal("delivery through a malformed outbox succeeded")
	}
	if got := len(rulesChangeInboxMessages(t, root, "coder")); got != 0 {
		t.Fatalf("inbox has %d messages after refused delivery", got)
	}
	if _, err := os.Stat(filepath.Join(fsq.AgentBase(root, "coder"), rulesChangeStateFile)); !os.IsNotExist(err) {
		t.Fatalf("failed delivery left a version record: %v", err)
	}

	if err := os.Remove(sent); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root, "coder"); err != nil {
		t.Fatal(err)
	}
	if err := notifyLiveSeatsRulesChanged(root, "", "v1.4.0", false, true); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if got := len(rulesChangeInboxMessages(t, root, "coder")); got != 1 {
		t.Fatalf("inbox has %d messages after retry, want one", got)
	}
}

func TestRulesChangeConcurrentTriggersSendOnce(t *testing.T) {
	clearSendMailboxTestEnv(t)
	t.Chdir(t.TempDir())
	t.Setenv("HOME", t.TempDir())
	root := initializedSendMailboxRoot(t, "coder")
	if err := presence.Write(root, presence.New("coder", "active", "", time.Now())); err != nil {
		t.Fatal(err)
	}
	const triggers = 4
	errs := make(chan error, triggers)
	for range triggers {
		go func() { errs <- notifyLiveSeatsRulesChanged(root, "", "v1.4.0", false, true) }()
	}
	for range triggers {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if got := len(rulesChangeInboxMessages(t, root, "coder")); got != 1 {
		t.Fatalf("concurrent triggers delivered %d messages, want one", got)
	}
}

func writeRulesChangeSkill(t *testing.T, home, version string) {
	t.Helper()
	dir := filepath.Join(home, ".agents", "skills", "amq-cli")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	contents := "---\nname: amq-cli\nversion: " + version + "\n---\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeRulesChangeIdentity(t *testing.T, root, seat, role string) {
	t.Helper()
	record := agentidentity.New(seat, "claude", "", time.Now())
	record.Launch = &agentidentity.LaunchFacts{Role: role}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agentidentity.Path(root, seat), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func rulesChangeInboxMessages(t *testing.T, root, seat string) []format.Message {
	t.Helper()
	entries, err := os.ReadDir(fsq.AgentInboxNew(root, seat))
	if err != nil {
		t.Fatal(err)
	}
	messages := make([]format.Message, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".md" {
			continue
		}
		message, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, seat), entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		messages = append(messages, message)
	}
	return messages
}
