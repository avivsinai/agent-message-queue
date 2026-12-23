package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/presence"
)

func TestRunWhoRendersUserAsHuman(t *testing.T) {
	baseRoot := t.TempDir()
	root := filepath.Join(baseRoot, "collab")
	for _, agent := range []string{"claude", reservedHumanHandle} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatalf("EnsureAgentDirs(%s): %v", agent, err)
		}
	}
	if err := presence.Write(root, presence.New("claude", "busy", "reviewing", time.Now())); err != nil {
		t.Fatalf("write claude presence: %v", err)
	}

	output, err := captureEnvStdout(t, func() error {
		return runWho([]string{"--root", root, "--json"})
	})
	if err != nil {
		t.Fatalf("runWho json: %v", err)
	}
	var sessions []struct {
		Name   string `json:"name"`
		Agents []struct {
			Handle             string `json:"handle"`
			Kind               string `json:"kind"`
			PresenceApplicable bool   `json:"presence_applicable"`
			Active             bool   `json:"active"`
			Note               string `json:"note,omitempty"`
		} `json:"agents"`
	}
	if err := json.Unmarshal([]byte(output), &sessions); err != nil {
		t.Fatalf("unmarshal who json: %v (output: %s)", err, output)
	}
	if len(sessions) != 1 {
		t.Fatalf("session count = %d, want 1: %#v", len(sessions), sessions)
	}

	var claude, user *struct {
		Handle             string `json:"handle"`
		Kind               string `json:"kind"`
		PresenceApplicable bool   `json:"presence_applicable"`
		Active             bool   `json:"active"`
		Note               string `json:"note,omitempty"`
	}
	for i := range sessions[0].Agents {
		agent := &sessions[0].Agents[i]
		switch agent.Handle {
		case "claude":
			claude = agent
		case reservedHumanHandle:
			user = agent
		}
	}
	if claude == nil || user == nil {
		t.Fatalf("expected claude and user in who output: %#v", sessions[0].Agents)
	}
	if claude.Kind != "agent" || !claude.PresenceApplicable || !claude.Active {
		t.Fatalf("claude = %+v, want active agent with applicable presence", *claude)
	}
	if user.Kind != "human" || user.PresenceApplicable || user.Active {
		t.Fatalf("user = %+v, want inactive human with non-applicable presence", *user)
	}

	text, err := captureEnvStdout(t, func() error {
		return runWho([]string{"--root", root})
	})
	if err != nil {
		t.Fatalf("runWho text: %v", err)
	}
	if !strings.Contains(text, "user  human") {
		t.Fatalf("text output should render user as human, got:\n%s", text)
	}
	if strings.Contains(text, "user  stale") {
		t.Fatalf("text output should not render user as stale, got:\n%s", text)
	}
}

// Review finding: setup compatibility mailboxes looked like a second stale lead in amq who.
func TestRunWhoLabelsBaseCompatibilityMailboxes(t *testing.T) {
	base := t.TempDir()
	if err := provisionCoopBaseAndSession(base, "main", []string{"captain"}); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(base, "base-only"); err != nil {
		t.Fatal(err)
	}
	if err := presence.Write(filepath.Join(base, "main"), presence.New("captain", "idle", "", time.Now())); err != nil {
		t.Fatal(err)
	}

	out, err := captureEnvStdout(t, func() error { return runWho([]string{"--root", base}) })
	if err != nil {
		t.Fatal(err)
	}
	baseBlock, mainBlock, found := strings.Cut(out, "  main\n")
	if !found {
		t.Fatalf("who omitted main session:\n%s", out)
	}
	if !strings.Contains(baseBlock, "base root: compatibility mailboxes; seats are in sessions") {
		t.Errorf("base group lacks its compatibility-mailbox label:\n%s", out)
	}
	if !strings.Contains(baseBlock, "captain  mailbox only") || strings.Contains(baseBlock, "captain  stale") {
		t.Errorf("duplicated base handle without presence must be mailbox only, not stale:\n%s", out)
	}
	if !strings.Contains(baseBlock, "base-only  stale") {
		t.Errorf("base-only handle must keep its stale status:\n%s", out)
	}
	if !strings.Contains(mainBlock, "captain  active (recent_activity)") {
		t.Errorf("session handle must keep its real presence:\n%s", out)
	}

	t.Run("base presence distinguishes stale and active seats", func(t *testing.T) {
		base := t.TempDir()
		if err := provisionCoopBaseAndSession(base, "main", []string{"captain"}); err != nil {
			t.Fatal(err)
		}
		if err := presence.Write(base, presence.New("captain", "idle", "old", time.Now().Add(-time.Hour))); err != nil {
			t.Fatal(err)
		}
		if err := fsq.EnsureAgentDirs(base, "recent"); err != nil {
			t.Fatal(err)
		}
		if err := presence.Write(base, presence.New("recent", "idle", "now", time.Now())); err != nil {
			t.Fatal(err)
		}
		out, err := captureEnvStdout(t, func() error { return runWho([]string{"--root", base}) })
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "  (base root)") || strings.Contains(out, "compatibility mailboxes") {
			t.Errorf("base presence must keep the plain base-root heading:\n%s", out)
		}
		if !strings.Contains(out, "captain  stale") || strings.Contains(out, "captain  mailbox only") {
			t.Errorf("old base presence must stay stale, not mailbox only:\n%s", out)
		}
		if !strings.Contains(out, "recent  active (recent_activity)") || strings.Contains(out, "recent  mailbox only") {
			t.Errorf("recent base presence must be active:\n%s", out)
		}
	})

	t.Run("sessionless base keeps stale status", func(t *testing.T) {
		base := t.TempDir()
		if err := fsq.EnsureAgentDirs(base, "captain"); err != nil {
			t.Fatal(err)
		}
		out, err := captureEnvStdout(t, func() error { return runWho([]string{"--root", base}) })
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "  (base root)") || !strings.Contains(out, "captain  stale") {
			t.Errorf("sessionless base must keep its plain label and stale status:\n%s", out)
		}
	})
}

func TestRunWhoTextNotesUnreadableRoster(t *testing.T) {
	baseRoot := t.TempDir()
	root := filepath.Join(baseRoot, "collab")
	if err := fsq.EnsureAgentDirs(root, "claude"); err != nil {
		t.Fatalf("EnsureAgentDirs(claude): %v", err)
	}
	metaDir := filepath.Join(root, "meta")
	if err := os.MkdirAll(metaDir, 0o700); err != nil {
		t.Fatalf("mkdir meta: %v", err)
	}
	if err := os.WriteFile(filepath.Join(metaDir, "config.json"), []byte("corrupt{{{"), 0o600); err != nil {
		t.Fatalf("write corrupt roster: %v", err)
	}

	output, err := captureEnvStdout(t, func() error {
		return runWho([]string{"--root", root})
	})
	if err != nil {
		t.Fatalf("runWho text: %v", err)
	}
	if !strings.Contains(output, "note: ") {
		t.Fatalf("who text = %q, want a note line naming the roster failure", output)
	}
	if !strings.Contains(output, filepath.Join(root, "meta", "config.json")) {
		t.Fatalf("who text = %q, want the note to name the roster file", output)
	}
}

func TestWhoSelectsOneSession(t *testing.T) {
	base := t.TempDir()
	for _, name := range []string{"first", "second"} {
		if err := fsq.EnsureAgentDirs(filepath.Join(base, name), "lead"); err != nil {
			t.Fatal(err)
		}
	}
	out, err := captureEnvStdout(t, func() error {
		return runWho([]string{"--root", base, "--session", "second", "--json"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct{ Name string }
	if err := json.Unmarshal([]byte(out), &rows); err != nil || len(rows) != 1 || rows[0].Name != "second" {
		t.Fatalf("who --session: %v %s", err, out)
	}

	_, err = captureEnvStdout(t, func() error {
		return runWho([]string{"--root", base, "--session", "absent", "--json"})
	})
	if err == nil || GetExitCode(err) != ExitNotFound || !strings.Contains(err.Error(), "absent") {
		t.Fatalf("unknown session: %v", err)
	}
}
