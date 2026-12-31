package cli

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

func probeZapRoot(t *testing.T) (root, control string) {
	t.Helper()
	clearSendMailboxTestEnv(t)
	root = t.TempDir()
	control = t.TempDir()
	if err := runInit([]string{"--root", root, "--agents", "alice,bob"}); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.SlotAdd(root, control, "e", "i"); err != nil {
		t.Fatal(err)
	}
	return root, control
}

func countDir(t *testing.T, dir string) int {
	entries, _ := os.ReadDir(dir)
	return len(entries)
}

// Review found a new session could be created through a paused parent.
func TestProbeInitNewChildUnderPausedBase(t *testing.T) {
	root, _ := probeZapRoot(t)
	if err := zapgate.Pause(root); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(root, "late")
	err := runInit([]string{"--root", child, "--agents", "alice"})
	if err == nil {
		t.Fatal("init accepted a paused parent")
	}
	if _, err := os.Lstat(child); !os.IsNotExist(err) {
		t.Fatalf("child exists after refusal: %v", err)
	}
}

// Wake follow-up promotion has no admission: a due follow-up is delivered
// into a paused root.
func TestProbeFollowUpPromotionWritesPausedRoot(t *testing.T) {
	root, _ := probeZapRoot(t)
	if err := runSend([]string{"--root", root, "--me", "alice", "--to", "bob", "--kind", "todo", "--subject", "x", "--body", "y", "--follow-up", "1m"}); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.Pause(root); err != nil {
		t.Fatal(err)
	}
	before := countDir(t, fsq.AgentInboxNew(root, "alice"))
	err := promoteFollowUpsAtPath(root, "alice", time.Now().Add(2*time.Hour))
	after := countDir(t, fsq.AgentInboxNew(root, "alice"))
	t.Logf("promote err=%v alice inbox/new %d -> %d", err, before, after)
	if err != nil || after != before {
		t.Fatalf("paused promotion: before=%d after=%d err=%v", before, after, err)
	}
	if err := zapgate.Resume(root); err != nil {
		t.Fatal(err)
	}
	if err := promoteFollowUpsAtPath(root, "alice", time.Now().Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if countDir(t, fsq.AgentInboxNew(root, "alice")) != before+1 {
		t.Fatal("resume did not deliver the pending timer")
	}
}

// Under one handle, the second send in the same admitted unit must
// SUCCEED (handle reuse; Acceptance 5). Pause must wait until the owner
// releases the handle.
func TestProbeSendOutgoingReleasesCallerHandle(t *testing.T) {
	root, control := probeZapRoot(t)
	var pauseErr error
	pauseDone := make(chan struct{})
	err := runSendStep([]string{"--root", root, "--me", "alice", "--to", "bob", "--subject", "x", "--body", "y"}, nil, func(m outgoingMessage) error {
		// First send under the handle.
		if _, err := sendOutgoing(m); err != nil {
			return err
		}
		// Start pause in a goroutine; it must block until the handle
		// is released.
		go func() { pauseErr = zapgate.Pause(root); close(pauseDone) }()
		waitForGate := time.Now().Add(3 * time.Second)
		for {
			g, err := zapgate.ReadGate(control)
			if err != nil {
				t.Fatal(err)
			}
			if g.State == zapgate.StateClosing {
				break
			}
			if g.State == zapgate.StateClosed || time.Now().After(waitForGate) {
				t.Fatalf("expected closing while admitted, got %s", g.State)
			}
			time.Sleep(time.Millisecond)
		}
		// Second send under the same handle must SUCCEED.
		before := countDir(t, fsq.AgentInboxNew(root, "bob"))
		_, err := sendOutgoing(m)
		after := countDir(t, fsq.AgentInboxNew(root, "bob"))
		t.Logf("second send err=%v bob new %d -> %d", err, before, after)
		if err != nil {
			t.Errorf("second send under same handle must succeed, got: %v", err)
		}
		if after != before+1 {
			t.Errorf("second send must deliver: bob new %d -> %d", before, after)
		}
		// Pause must still be waiting (handle not yet released).
		select {
		case <-pauseDone:
			t.Fatal("pause completed before owner released handle")
		default:
			// Good: pause is still waiting.
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// After runSendStep returns, the handle is released. Pause must
	// now complete.
	select {
	case <-pauseDone:
		if pauseErr != nil {
			t.Fatalf("pause after release: %v", pauseErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pause did not complete after handle release")
	}
}

// Cross-project send --wait-for: AdmitAll's second handle (the registered
// target) is never released before the receipt wait, so pause on the target
// blocks for the whole wait (forever with --wait-timeout 0), holding
// control.lock, while the recipient's drain refuses on the closing gate.
func TestProbeCrossProjectWaitHoldsTargetAdmission(t *testing.T) {
	t.Setenv("AM_ROOT", "")
	t.Setenv("AM_BASE_ROOT", "")
	srcProjectDir := filepath.Join(t.TempDir(), "src-project")
	srcSessionRoot := filepath.Join(srcProjectDir, ".agent-mail", "collab")
	peerBaseRoot := filepath.Join(t.TempDir(), "peer-project", ".agent-mail")
	peerSessionRoot := filepath.Join(peerBaseRoot, "collab")
	for _, agent := range []string{"claude", "codex"} {
		if err := fsq.EnsureAgentDirs(peerSessionRoot, agent); err != nil {
			t.Fatal(err)
		}
		if err := fsq.EnsureAgentDirs(srcSessionRoot, agent); err != nil {
			t.Fatal(err)
		}
	}
	rc := []byte(`{"root":".agent-mail","project":"src-project","peers":{"peer-project":"` + peerBaseRoot + `"}}`)
	if err := os.WriteFile(filepath.Join(srcProjectDir, ".amqrc"), rc, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.SlotAdd(peerBaseRoot, t.TempDir(), "e", "i"); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	resetAmqrcCache()
	defer resetAmqrcCache()
	sendDone := make(chan error, 1)
	go func() {
		sendDone <- runSend([]string{"--me", "claude", "--root", srcSessionRoot, "--to", "codex", "--project", "peer-project", "--body", "hi", "--wait-for", "drained", "--wait-timeout", "4s"})
	}()
	for i := 0; i < 200 && countDir(t, fsq.AgentInboxNew(peerSessionRoot, "codex")) == 0; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	start := time.Now()
	pauseErr := zapgate.Pause(peerBaseRoot)
	pauseDuration := time.Since(start)
	t.Logf("pause err=%v took %s", pauseErr, pauseDuration)
	// Drain the message so that the sender's receipt wait ends now.
	if err := zapgate.Resume(peerBaseRoot); err != nil {
		t.Fatal(err)
	}
	if _, _, err := captureEnvOutput(t, func() error {
		return runDrain([]string{"--me", "codex", "--root", peerSessionRoot})
	}); err != nil {
		t.Fatal(err)
	}
	t.Logf("send err=%v", <-sendDone)
	if pauseErr != nil || pauseDuration > 2*time.Second {
		t.Errorf("BUG: pause on target blocked for the sender's receipt wait (took %s)", pauseDuration)
	}
}

// Review found the notice was delivered but its deduplication state was refused.
func TestRegisteredRulesChangeOnce(t *testing.T) {
	root, _ := probeZapRoot(t)
	for range 2 {
		if err := notifyRulesChangeSeat(root, "bob", "9.9.9", false, true); err != nil {
			t.Fatal(err)
		}
	}
	if n := countDir(t, fsq.AgentInboxNew(root, "bob")); n != 1 {
		t.Fatalf("got %d notices, want one", n)
	}
	// Review found a current version warned about a pause despite owing no notice.
	if err := zapgate.Pause(root); err != nil {
		t.Fatal(err)
	}
	if err := notifyRulesChangeSeat(root, "bob", "9.9.9", false, true); err != nil {
		t.Fatalf("current rules warned during pause: %v", err)
	}
}

// Review found that an unrelated project file blocked unregistered queues.
func TestProjectMetaFileAllowsInitAndSend(t *testing.T) {
	clearSendMailboxTestEnv(t)
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, "meta"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(project, ".agent-mail")
	if err := runInit([]string{"--root", root, "--agents", "alice,bob"}); err != nil {
		t.Fatal(err)
	}
	if err := runSend([]string{"--root", root, "--me", "alice", "--to", "bob", "--body", "hello", "--subject", "hello"}); err != nil {
		t.Fatal(err)
	}
}
