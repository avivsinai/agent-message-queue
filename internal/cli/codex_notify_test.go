package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

const codexNotifyTestID = "019c8a2f-2b13-7000-8000-000000000001"

// TestCodexNotifyRecordsBeforeForwardAndIgnoresForwardFailure also reproduces
// the observed defect where managed Codex capture was refused for a missing
// launch nonce (design review 2026-10-21): AMQ strips the nonce from the
// provider environment, so the receiver must bind through the seat ticket.
func TestCodexNotifyRecordsBeforeForwardAndIgnoresForwardFailure(t *testing.T) {
	t.Setenv(launch.InternalLaunchNonceEnv, "")
	session, root, amq := seedCodexNotifyCLI(t, "0.147.0")
	writeCodexRolloutCLI(t, codexNotifyTestID, filepath.Join(session, "work"))
	payload := []byte(`{"type":"agent-turn-complete","thread-id":"` + codexNotifyTestID + `","turn-id":"turn-1","cwd":"` + filepath.Join(session, "work") + `","input-messages":["reply with ok"],"last-assistant-message":"ok"}`)
	original := codexNotifyForward
	t.Cleanup(func() { codexNotifyForward = original })
	wantForwardErr := errors.New("operator hook failed")
	codexNotifyForward = func(gotAMQ string, gotPayload []byte) error {
		gotIdentity, gotErr := fsq.StableFileIdentity(gotAMQ)
		wantIdentity, wantErr := fsq.StableFileIdentity(amq)
		if gotErr != nil || wantErr != nil || gotIdentity != wantIdentity || !reflect.DeepEqual(gotPayload, payload) {
			t.Fatalf("forward = %q %q", gotAMQ, gotPayload)
		}
		record, err := launch.LoadConversation(root, "codex")
		if err != nil || record.State != launch.CaptureReady || record.Identity.ID != codexNotifyTestID || len(record.EvidenceRefs) != 1 {
			t.Fatalf("conversation before forward = %#v, %v", record, err)
		}
		if _, _, err := launch.ReadEvidence(root, record.EvidenceRefs[0]); err != nil {
			t.Fatalf("evidence before forward: %v", err)
		}
		return wantForwardErr
	}
	if err := Run([]string{"__codex-notify", "--root", session, "--handle", "codex", string(payload)}, "test"); err != nil {
		t.Fatalf("run notify with failed operator hook: %v", err)
	}
}

// TestCodexNotifyHonorsVerifiedVersionFloor protects the verified-floor
// contract at the __codex-notify boundary: a ticket minted on codex-cli
// 0.154.0, above the floor, records the 0.154.0 notify payload and keeps the
// observed version. Issue #1107.
func TestCodexNotifyHonorsVerifiedVersionFloor(t *testing.T) {
	original := codexNotifyForward
	t.Cleanup(func() { codexNotifyForward = original })
	codexNotifyForward = func(string, []byte) error { return nil }
	const threadID = "01a15ab3-228d-7003-9961-befa20b739a6"
	session, root, _ := seedCodexNotifyCLI(t, "0.154.0")
	writeCodexRolloutCLI(t, threadID, filepath.Join(session, "work"))
	payload := `{"type":"agent-turn-complete","thread-id":"` + threadID + `","turn-id":"01a15ab3-22e7-7a40-91a6-116eb12eb612","cwd":"` + filepath.Join(session, "work") + `","client":"codex_exec","input-messages":["Reply with exactly the word OK and nothing else."],"last-assistant-message":"OK"}`
	if err := Run([]string{"__codex-notify", "--root", session, "--handle", "codex", payload}, "test"); err != nil {
		t.Fatalf("notify at 0.154.0: %v", err)
	}
	record, err := launch.LoadConversation(root, "codex")
	if err != nil || record.State != launch.CaptureReady || record.Identity.ID != threadID || record.ProviderVersion != "0.154.0" {
		t.Fatalf("conversation at 0.154.0 = %#v, %v", record, err)
	}
}

// agent-message-queue-mdb: the previous test spawned a shell and timed out
// under load. The runner records the argv the forward would execute.
func TestForwardOperatorCodexNotifyUsesIdenticalPayload(t *testing.T) {
	home := t.TempDir()
	hook := filepath.Join(t.TempDir(), "notify")
	if err := os.WriteFile(hook, []byte("not run"), 0o700); err != nil {
		t.Fatal(err)
	}
	config := "notify = [" + tomlQuote(hook) + "]\n"
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", home)
	amq, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte(`{"type":"agent-turn-complete","thread-id":"` + codexNotifyTestID + `"}`)
	original := runOperatorCodexNotify
	t.Cleanup(func() { runOperatorCodexNotify = original })
	var gotName string
	var gotArgs []string
	runOperatorCodexNotify = func(_ context.Context, name string, args []string) error {
		gotName = name
		gotArgs = append([]string(nil), args...)
		return nil
	}
	if err := forwardOperatorCodexNotify(amq, payload); err != nil {
		t.Fatal(err)
	}
	if gotName != hook || !reflect.DeepEqual(gotArgs, []string{string(payload)}) {
		t.Fatalf("forward = %q %q", gotName, gotArgs)
	}
}

// writeCodexRolloutCLI points CODEX_HOME at a temp dir holding the first
// rollout line codex-cli 0.163.0 writes for a top-level TUI thread.
func writeCodexRolloutCLI(t *testing.T, threadID, cwd string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	millis, err := strconv.ParseInt(strings.ReplaceAll(threadID[:13], "-", ""), 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	created := time.UnixMilli(millis).Local()
	dir := filepath.Join(home, "sessions", created.Format("2006/01/02"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	meta, err := json.Marshal(map[string]any{"type": "session_meta", "payload": map[string]any{
		"id": threadID, "cwd": cwd, "source": "cli", "thread_source": "user", "cli_version": "0.163.0",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "rollout-"+created.Format("2006-01-02T15-04-05")+"-"+threadID+".jsonl"), append(meta, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

type codexNotifySeedOptions struct {
	nonce, conversationID, home  string
	defaultHome, providerSymlink bool
}

func seedCodexNotifyCLI(t *testing.T, providerVersion string) (string, *fsq.DeliveryRoot, string) {
	t.Helper()
	return seedCodexNotifyCLIWithOptions(t, providerVersion, codexNotifySeedOptions{})
}

func seedCodexNotifyCLIWithOptions(t *testing.T, providerVersion string, options codexNotifySeedOptions) (string, *fsq.DeliveryRoot, string) {
	t.Helper()
	project := t.TempDir()
	session := filepath.Join(t.TempDir(), "collab")
	cwd := filepath.Join(session, "work")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(session, "codex"); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(session)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(session, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	amq, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	amq, err = filepath.EvalSymlinks(amq)
	if err != nil {
		t.Fatal(err)
	}
	session, err = filepath.EvalSymlinks(session)
	if err != nil {
		t.Fatal(err)
	}
	provider := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(provider, []byte("provider"), 0o700); err != nil {
		t.Fatal(err)
	}
	if options.providerSymlink {
		target := provider + "-real"
		if err := os.Rename(provider, target); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, provider); err != nil {
			t.Fatal(err)
		}
	}
	nonce := options.nonce
	if nonce == "" {
		nonce = "78787878-7878-4787-8787-787878787878"
	}
	notifyArgv := []string{amq, "__codex-notify", "--root", session, "--handle", "codex"}
	encoded, err := json.Marshal(notifyArgv)
	if err != nil {
		t.Fatal(err)
	}
	targetArgv := []string{provider, "-c", "notify=" + string(encoded)}
	var dynamicArgv []launch.DynamicArg
	if options.conversationID != "" {
		targetArgv = []string{provider, "resume", "-c", "notify=" + string(encoded), options.conversationID}
		dynamicArgv = []launch.DynamicArg{{Index: 4, Kind: launch.DynamicArgConversationID}}
	}
	// Production's committed execution environment never carries HOME or
	// CODEX_HOME for Codex: the adapter admits only a fixed safe set, so the
	// ticket leaves TargetEnv empty. The provider home comes from the process
	// environment (see codexRecoveryHome), which the recovery fixtures set.
	var targetEnv map[string]string
	ticket, err := launch.NewExecutionTicket(launch.ExecutionTicketRequest{
		Handle: "codex", LaunchNonce: nonce, Mode: launch.AdapterModeCapture, Provider: launch.CodexProvider,
		ProviderVersion: providerVersion, Backend: launch.CommandsBackendName, Profile: launch.CommandsProfile().Identity(),
		ProjectRoot: project, SessionRoot: session, Cwd: cwd, ProviderExecutable: provider, AMQExecutable: amq,
		TargetArgv: targetArgv, DynamicArgv: dynamicArgv, TargetEnv: targetEnv, ConversationID: options.conversationID, State: launch.ExecutionPending,
	})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := launch.AcquireLease(root, nonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("codex"); err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteExecutionTicket(root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteConversation(root, lease, launch.ConversationRecord{
		Version: launch.ConversationVersion, Handle: "codex", State: launch.CapturePending,
		ProviderVersion: providerVersion, LaunchNonce: nonce,
	}); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	environment := os.Environ()
	if targetEnv != nil {
		environment = nil
		for key, value := range targetEnv {
			environment = append(environment, key+"="+value)
		}
	}
	// The test process stands in for __launch-exec: it records the spawn
	// and so becomes the provider process the notify receiver runs under.
	if _, err := launch.PrepareExecution(root, "codex", nonce, launch.ExecutionEnvelope{
		Cwd: cwd, AMQExecutable: amq, ProviderExecutable: provider, TargetArgv: ticket.TargetArgv, Environment: environment,
	}); err != nil {
		t.Fatal(err)
	}
	return session, root, amq
}

func tomlQuote(value string) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}
