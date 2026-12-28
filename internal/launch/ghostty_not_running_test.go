package launch

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// A user reported that amq launch --launcher tmux --dry-run --json opened the
// Ghostty app when the session's saved layout was a Ghostty one and Ghostty
// was not running. macOS starts an app for any AppleScript addressed to it by
// name, and the read-only Ghostty checks did that. With Ghostty not running,
// the dry run, the reconcile before the trust check and the launch preview must
// read no window and start no app, and a real launch must still start it.

// seedStoppedGhostty launches a two-seat session while Ghostty does not run,
// writes its binding, then quits Ghostty, which takes its windows with it.
func seedStoppedGhostty(t *testing.T) (*GhosttyBackend, *fakeGhostty, ReconcileRequest) {
	t.Helper()
	backend, fake := newFakeGhosttyBackend(t)
	fake.stopped = true
	request := reconcileFixture(t, backend)
	request.Root = tmuxTestRoot(t, "claude", "codex")
	request.AMQPath = writeGhosttySleepAMQ(t)
	request.HostIdentity = backend.Detect().HostIdentity
	request.Config.RecoverExitedSeats = true
	request.Config.Agents = append(request.Config.Agents, ProjectAgentConfig{Handle: "codex", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeEnabled})
	plan := ghosttyTestPlan(request.ProjectRoot, "019c5a10-75d8-7eef-8db7-5ee77f70a200")
	created, err := backend.Create(CreateRequest{ProjectRoot: request.ProjectRoot, Session: request.Session, Plan: plan, AMQPath: request.AMQPath, Root: request.Root})
	if err != nil || !fake.started {
		t.Fatalf("a real launch must start Ghostty: started=%v err=%v", fake.started, err)
	}
	writeGhosttyMissingSeatBinding(t, request, created.Binding)
	fake.windows, fake.stopped, fake.started = nil, true, false
	return backend, fake, request
}

func TestGhosttyDryRunStartsNoGhostty(t *testing.T) {
	_, fake, request := seedStoppedGhostty(t)
	request.Launcher = LauncherTMux
	request.Backends[LauncherTMux] = &reconcileBackend{name: LauncherTMux}
	request.ConfirmTrust = nil
	request.DryRun = true
	// The reported run: the digest is not trusted, so the dry run stops at the
	// trust check, after the seat-recovery read of the saved layout.
	untrusted, err := Reconcile(request)
	if err != nil || untrusted.Reason != "untrusted_config_digest" || fake.started {
		t.Fatalf("untrusted dry run = %#v, %v; started Ghostty %v, ops %v", untrusted, err, fake.started, fake.ops())
	}
	// A trusted dry run also detects and inspects the saved layout.
	if err := request.TrustStore.Replace(TrustRecord{SemanticDigest: untrusted.SemanticDigest}); err != nil {
		t.Fatal(err)
	}
	before := len(fake.ops())
	trusted, err := Reconcile(request)
	if err != nil || trusted.Reason == "untrusted_config_digest" || fake.started {
		t.Fatalf("trusted dry run = %#v, %v; started Ghostty %v, ops %v", trusted, err, fake.started, fake.ops()[before:])
	}
}

// The board's new-team view and amq team new preview a launch through Prepare,
// which detects and inspects the session's saved layout.
func TestGhosttyLaunchPreviewStartsNoGhostty(t *testing.T) {
	backend, fake, request := seedStoppedGhostty(t)
	// Prepare reads a session root named after the session.
	binding, err := LoadBinding(request.Root)
	if err != nil {
		t.Fatal(err)
	}
	sessionRoot := filepath.Join(t.TempDir(), request.Session)
	if err := fsq.EnsureRootDirs(sessionRoot); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(sessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	if request.Root, err = fsq.OpenDeliveryRoot(sessionRoot, identity); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = request.Root.Close() })
	writeGhosttyMissingSeatBinding(t, request, binding)
	before := len(fake.ops())
	_, err = Prepare(context.Background(), PrepareRequest{
		Target:        PrepareTarget{ProjectRoot: request.ProjectRoot, SessionRoot: sessionRoot, Session: request.Session},
		SubjectSchema: SubjectSchemaV2, Launcher: LauncherCommands, IntentDigest: "sha256:" + string(bytes.Repeat([]byte{'b'}, 64)),
		Participants: []PrepareParticipant{{Handle: "operator", Runnable: false}},
	}, PrepareDependencies{
		Backends:     map[string]Backend{LauncherCommands: &prepareTestBackend{}, LauncherGhostty: backend},
		AdapterFor:   func(provider, executable string) HarnessAdapter { return prepareTestAdapter{provider: provider} },
		HostIdentity: request.HostIdentity,
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if fake.started {
		t.Fatalf("the launch preview started Ghostty: ops %v", fake.ops()[before:])
	}
}

// A dry run after an interrupted launch classifies the launch journal, which
// reads the journaled Ghostty window and terminals.
func TestGhosttyDryRunWithLaunchJournalStartsNoGhostty(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	request := reconcileFixture(t, backend)
	request.HostIdentity = ""
	crash := errors.New("injected crash")
	request.CrashHook = func(stage string) error {
		if stage == "journal_created" {
			return crash
		}
		return nil
	}
	if _, err := Reconcile(request); !errors.Is(err, crash) {
		t.Fatalf("interrupted launch error = %v", err)
	}
	if _, err := LoadJournal(request.Root); err != nil {
		t.Fatalf("launch journal: %v", err)
	}
	fake.windows, fake.stopped = nil, true
	request.CrashHook, request.ConfirmTrust, request.DryRun = nil, nil, true
	before := len(fake.ops())
	if _, err := Reconcile(request); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if fake.started {
		t.Fatalf("the dry run started Ghostty: ops %v", fake.ops()[before:])
	}
}
