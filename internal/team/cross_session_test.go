package team

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestCrossSessionDrainReplyRoundTrip(t *testing.T) {
	// The layer depends on AMQ's child-session routing for lead/seat mail.
	// Exercise the real CLI boundary rather than duplicating its route logic.
	bin := filepath.Join(t.TempDir(), "amq")
	if output, err := exec.Command("go", "build", "-o", bin, "../../cmd/amq").CombinedOutput(); err != nil {
		t.Fatalf("build amq: %v\n%s", err, output)
	}
	base := initializedRoot(t)
	a := crossSessionRoot(t, base, "team-a", "alice")
	b := crossSessionRoot(t, base, "team-b", "bob")
	t.Setenv("AMQ_NO_UPDATE_CHECK", "1")
	unsetEnvForTest(t, "AM_ROOT_ID")
	unsetEnvForTest(t, "AM_BASE_ROOT_ID")
	t.Setenv("AM_ME", "")
	t.Setenv("AM_BASE_ROOT", base)
	t.Setenv("AM_ROOT", a)
	t.Setenv("AM_SESSION", "team-a")
	runAMQ(t, bin, "send", "--root", a, "--me", "alice", "--to", "bob", "--session", "team-b", "--body", "question", "--json")
	entries, err := os.ReadDir(fsq.AgentInboxNew(b, "bob"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("target inbox = %v, %d", err, len(entries))
	}
	header, err := format.ReadHeaderFile(filepath.Join(fsq.AgentInboxNew(b, "bob"), entries[0].Name()))
	if err != nil || header.ReplyTo != "alice@team-a" {
		t.Fatalf("reply_to = %q, %v", header.ReplyTo, err)
	}

	t.Setenv("AM_ROOT", b)
	t.Setenv("AM_SESSION", "team-b")
	if got := drainCount(t, bin, b, "bob"); got != 1 {
		t.Fatalf("target drained %d", got)
	}
	runAMQ(t, bin, "reply", "--root", b, "--me", "bob", "--id", header.ID, "--body", "answer")
	t.Setenv("AM_ROOT", a)
	t.Setenv("AM_SESSION", "team-a")
	if got := drainCount(t, bin, a, "alice"); got != 1 {
		t.Fatalf("source drained %d replies", got)
	}
}

func unsetEnvForTest(t *testing.T, key string) {
	t.Helper()
	value, present := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if present {
			_ = os.Setenv(key, value)
		} else {
			_ = os.Unsetenv(key)
		}
	})
}

func crossSessionRoot(t *testing.T, base, name, handle string) string {
	t.Helper()
	root := filepath.Join(base, name)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{handle, "user"} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatal(err)
		}
	}
	if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{Version: 1, Agents: []string{handle}}, false); err != nil {
		t.Fatal(err)
	}
	return root
}

func runAMQ(t *testing.T, bin string, args ...string) []byte {
	t.Helper()
	output, err := exec.Command(bin, args...).Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			t.Fatalf("amq %v: %v\n%s", args, err, exit.Stderr)
		}
		t.Fatal(err)
	}
	return output
}

func drainCount(t *testing.T, bin, root, handle string) int {
	t.Helper()
	var result struct {
		Count int `json:"count"`
	}
	if err := json.Unmarshal(runAMQ(t, bin, "drain", "--root", root, "--me", handle, "--json"), &result); err != nil {
		t.Fatal(err)
	}
	return result.Count
}
