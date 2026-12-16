package cli

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestListWarnsOnPinnedSessionMismatch(t *testing.T) {
	parent := t.TempDir()
	baseRoot := filepath.Join(parent, ".agent-mail")
	_ = sessionRoot(t, parent, "session1", "alice")
	targetRoot := sessionRoot(t, parent, "session2", "alice")
	deliverGuardMessage(t, targetRoot, "alice", "wrong-context")

	t.Setenv("AM_ROOT", targetRoot)
	t.Setenv("AM_BASE_ROOT", baseRoot)
	t.Setenv("AM_SESSION", "session1")

	stdout, stderr, err := captureEnvOutput(t, func() error {
		return runList([]string{"--me", "alice", "--new", "--json"})
	})
	if err != nil {
		t.Fatalf("list remains an inspection path, got %v", err)
	}
	if !strings.Contains(stdout, `"id": "wrong-context"`) {
		t.Fatalf("list did not inspect resolved target: %q", stdout)
	}
	if !strings.Contains(stderr, "warning: session context mismatch") ||
		!strings.Contains(stderr, targetRoot) ||
		!strings.Contains(stderr, filepath.Join(baseRoot, "session1")) {
		t.Fatalf("list warning must name actual and pinned roots: %q", stderr)
	}
}

// PR2586 review: only an explicit --root authorizes silent own-base mailbox inspection.
func TestListWarnsWhenAmbientRootDriftsToPinnedBase(t *testing.T) {
	parent := t.TempDir()
	baseRoot := filepath.Join(parent, ".agent-mail")
	sessionRoot := sessionRoot(t, parent, "session1", "alice")
	if err := fsq.EnsureAgentDirs(baseRoot, "alice"); err != nil {
		t.Fatal(err)
	}
	deliverGuardMessage(t, baseRoot, "alice", "base-drift")
	t.Setenv("AM_ROOT", baseRoot)
	t.Setenv("AM_BASE_ROOT", baseRoot)
	t.Setenv("AM_SESSION", "session1")
	rootID, baseID := treeIdentityTokens(sessionRoot, baseRoot)
	if rootID == "" || baseID == "" {
		t.Fatal("missing test root identity")
	}
	t.Setenv("AM_ROOT_ID", rootID)
	t.Setenv("AM_BASE_ROOT_ID", baseID)
	stdout, stderr, err := captureEnvOutput(t, func() error {
		return runList([]string{"--me", "alice", "--new", "--json"})
	})
	if err != nil {
		t.Fatalf("list drift inspection failed: %v", err)
	}
	if !strings.Contains(stdout, `"id": "base-drift"`) {
		t.Fatalf("list did not inspect the base: %s", stdout)
	}
	if !strings.Contains(stderr, "warning: session context mismatch") ||
		!strings.Contains(stderr, baseRoot) || !strings.Contains(stderr, filepath.Join(baseRoot, "session1")) {
		t.Fatalf("list drift warning = %q", stderr)
	}
}

func TestListSessionFlagTargetsSiblingFromBaseRoot(t *testing.T) {
	parent := t.TempDir()
	baseRoot := filepath.Join(parent, ".agent-mail")
	siblingRoot := sessionRoot(t, parent, "session1", "alice")
	deliverGuardMessage(t, siblingRoot, "alice", "targeted")

	t.Setenv("AM_ROOT", baseRoot)
	t.Setenv("AM_BASE_ROOT", baseRoot)
	t.Setenv("AM_SESSION", "")

	stdout, _, err := captureEnvOutput(t, func() error {
		return runList([]string{"--me", "alice", "--session", "session1", "--new", "--json"})
	})
	if err != nil {
		t.Fatalf("runList --session: %v", err)
	}
	if !strings.Contains(stdout, `"id": "targeted"`) {
		t.Fatalf("session-targeted list did not return sibling message: %q", stdout)
	}
}

func TestDoctorOpsReportsSiblingBacklogMismatch(t *testing.T) {
	parent := t.TempDir()
	baseRoot := filepath.Join(parent, ".agent-mail")
	currentRoot := sessionRoot(t, parent, "collab", "alice")
	siblingRoot := sessionRoot(t, parent, "session1", "alice")
	deliverGuardMessage(t, siblingRoot, "alice", "waiting-1")
	deliverGuardMessage(t, siblingRoot, "alice", "waiting-2")
	if err := os.MkdirAll(filepath.Join(baseRoot, "meta"), 0o700); err != nil {
		t.Fatalf("mkdir base meta: %v", err)
	}
	if err := config.WriteConfig(filepath.Join(baseRoot, "meta", "config.json"), config.Config{
		Version: 1,
		Agents:  []string{"alice"},
	}, true); err != nil {
		t.Fatalf("write config: %v", err)
	}

	result := runOpsChecks(currentRoot, "env", false)
	for _, hint := range result.Hints {
		if hint.Code != "sibling_backlog" {
			continue
		}
		if hint.Status != "warn" {
			t.Fatalf("sibling backlog status = %q, want warn", hint.Status)
		}
		assertSiblingHint(t, "note: "+hint.Message, 2, "alice", "session1")
		if !strings.Contains(hint.Message, "current: collab") {
			t.Fatalf("doctor hint must identify current context: %q", hint.Message)
		}
		return
	}
	t.Fatalf("doctor ops missing sibling_backlog hint: %#v", result.Hints)
}

func assertSiblingHint(t *testing.T, stderr string, count int, handle, session string) {
	t.Helper()
	wantSummary := strings.Join([]string{
		"note:",
		strconv.Itoa(count),
		"pending for \"" + handle + "\"",
		"in sibling session \"" + session + "\"",
	}, " ")
	if !strings.Contains(stderr, wantSummary) {
		t.Fatalf("stderr missing sibling summary %q: %q", wantSummary, stderr)
	}
	wantCommand := "amq list --session " + session + " --me " + handle + " --new"
	if !strings.Contains(stderr, wantCommand) {
		t.Fatalf("stderr missing exact inspection command %q: %q", wantCommand, stderr)
	}
}
