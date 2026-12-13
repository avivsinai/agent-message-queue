package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/keepalive/registry"
	"github.com/avivsinai/agent-message-queue/internal/notificationattempt"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/receipt"
)

// A board run from outside its AM_ROOT returned an empty facts document
// on a captured project with populated session and base mailboxes.
func TestDoctorFactsReadsTheSelectedProject(t *testing.T) {
	t.Chdir(t.TempDir())
	base := makeSessionBase(t)
	session := filepath.Join(base, "work")
	t.Setenv(envRoot, session)
	t.Setenv(envBaseRoot, base)
	for _, root := range []string{base, session} {
		if err := fsq.EnsureAgentDirs(root, "worker"); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := captureEnvStdout(t, func() error {
		return runDoctor([]string{"--facts", "--all-sessions", "--json"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var rows map[string]doctorFactsRow
	if err := json.Unmarshal([]byte(raw), &rows); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{base, session} {
		row := rows[root]
		if row.Ops == nil || len(row.Ops.Agents) != 1 || row.Ops.Agents[0].Handle != "worker" {
			t.Fatalf("missing worker at %s: %s", root, raw)
		}
	}
}

func TestRunOpsChecksNamesPiSeatWithoutBridge(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version string
		remedy  string
	}{
		{name: "release", version: "v0.260.1", remedy: "run pi install git:github.com/avivsinai/agent-message-queue@v0.260.1, then restart the Pi seat"},
		{name: "development", version: "dev", remedy: "install the AMQ Pi package using integrations/pi/README.md#install, then restart the Pi seat"},
		{name: "pseudo version", version: "v0.260.1-0.20261212120000-abcdefabcdef", remedy: "install the AMQ Pi package using integrations/pi/README.md#install, then restart the Pi seat"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			previousVersion := cliVersion
			cliVersion = tc.version
			defer func() { cliVersion = previousVersion }()
			root := secureTempDirForTest(t)
			if err := fsq.EnsureAgentDirs(root, "worker"); err != nil {
				t.Fatal(err)
			}
			if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{Version: 1, Agents: []string{"worker"}}, false); err != nil {
				t.Fatal(err)
			}
			if err := agentidentity.Publish(openDeliveryRootForCLITest(t, root), agentidentity.New("worker", "pi", "", time.Now())); err != nil {
				t.Fatal(err)
			}
			result := runOpsChecks(root, "test_source", false)
			if len(result.Agents) != 1 || result.Agents[0].PiBridge != "not_loaded" {
				t.Fatalf("agents = %+v, want pi bridge not loaded", result.Agents)
			}
			want := `seat worker: AMQ Pi bridge not loaded (no wake or owner channel, no in-place recovery); ` + tc.remedy
			for _, hint := range result.Hints {
				if hint.Code == "pi_bridge_not_loaded" && hint.Status == "warn" && hint.Message == want {
					return
				}
			}
			t.Fatalf("hints = %+v, want %q", result.Hints, want)
		})
	}
}

func TestRunOpsChecksHidesDisplacedHookActivity(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureAgentDirs(root, "worker"); err != nil {
		t.Fatal(err)
	}
	p := presence.New("worker", "busy", "manual", time.Now())
	p.HookActivity = &presence.HookActivity{State: "running", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano), SourceGeneration: "displaced"}
	if err := presence.Write(root, p); err != nil {
		t.Fatal(err)
	}
	writePresencePiGeneration(t, root, "worker", "replacement")
	result := runOpsChecks(root, "test_source", false)
	for _, agent := range result.Agents {
		if agent.Handle == "worker" && agent.HookActivity != nil {
			t.Fatalf("doctor showed a displaced generation: %+v", agent.HookActivity)
		}
	}
	if len(result.Agents) != 1 || result.Agents[0].PresenceStatus != "busy" {
		t.Fatalf("manual presence was discarded with hook activity: %+v", result.Agents)
	}
	p.HookActivity.SourceGeneration = "replacement"
	if err := presence.Write(root, p); err != nil {
		t.Fatal(err)
	}
	liveness := filepath.Join(root, "agents", "worker", "extensions", "pi-bridge", "bridge.liveness")
	stalled := time.Now().Add(-10 * time.Second)
	if err := os.Chtimes(liveness, stalled, stalled); err != nil {
		t.Fatal(err)
	}
	result = runOpsChecks(root, "test_source", false)
	if len(result.Agents) != 1 || result.Agents[0].HookActivity == nil || result.Agents[0].HookActivity.SourceGeneration != "replacement" {
		t.Fatalf("current owner lost its presence during a stalled heartbeat: %+v", result.Agents)
	}
}

func TestRunOpsChecks_BasicAgentStats(t *testing.T) {
	root := secureTempDirForTest(t)

	// Set up agent dirs and config
	agents := []string{"alice", "bob"}
	for _, a := range agents {
		if err := fsq.EnsureAgentDirs(root, a); err != nil {
			t.Fatalf("ensure agent dirs for %s: %v", a, err)
		}
	}
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatalf("ensure root dirs: %v", err)
	}
	cfgPath := filepath.Join(root, "meta", "config.json")
	if err := config.WriteConfig(cfgPath, config.Config{
		Version: 1,
		Agents:  agents,
	}, true); err != nil {
		t.Fatalf("write config: %v", err)
	}

	// Add unread messages for alice
	msg1 := filepath.Join(fsq.AgentInboxNew(root, "alice"), "msg1.md")
	if err := os.WriteFile(msg1, []byte("test message 1"), 0o600); err != nil {
		t.Fatalf("write msg1: %v", err)
	}
	msg2 := filepath.Join(fsq.AgentInboxNew(root, "alice"), "msg2.md")
	if err := os.WriteFile(msg2, []byte("test message 2"), 0o600); err != nil {
		t.Fatalf("write msg2: %v", err)
	}

	// Add DLQ message for bob
	dlqMsg := filepath.Join(fsq.AgentDLQNew(root, "bob"), "dlq1.md")
	if err := os.WriteFile(dlqMsg, []byte("dead letter"), 0o600); err != nil {
		t.Fatalf("write dlq: %v", err)
	}

	// Write presence for alice
	p := presence.New("alice", "busy", "working", time.Now())
	p.HookActivity = &presence.HookActivity{State: "running", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano), BackgroundActive: true, SessionID: "session-1"}
	if err := presence.Write(root, p); err != nil {
		t.Fatalf("write presence: %v", err)
	}

	result := runOpsChecks(root, "test_source", false)

	// Check root
	if result.Root.Path != root {
		t.Errorf("root path = %q, want %q", result.Root.Path, root)
	}
	if result.Root.Source != "test_source" {
		t.Errorf("root source = %q, want %q", result.Root.Source, "test_source")
	}

	// Should have 2 agents
	if len(result.Agents) != 2 {
		t.Fatalf("agent count = %d, want 2", len(result.Agents))
	}

	// Find alice
	var alice, bob *opsAgent
	for i := range result.Agents {
		switch result.Agents[i].Handle {
		case "alice":
			alice = &result.Agents[i]
		case "bob":
			bob = &result.Agents[i]
		}
	}
	if alice == nil || bob == nil {
		t.Fatalf("expected alice and bob agents")
	}

	// Alice should have 2 unread messages
	if alice.UnreadCount != 2 {
		t.Errorf("alice unread = %d, want 2", alice.UnreadCount)
	}

	// Alice should have presence
	if alice.PresenceStatus != "busy" {
		t.Errorf("alice presence = %q, want %q", alice.PresenceStatus, "busy")
	}
	if alice.HookActivity == nil || alice.HookActivity.State != "running" || !alice.HookActivity.BackgroundActive || alice.HookActivity.SessionID != "session-1" {
		t.Errorf("alice hook activity = %+v", alice.HookActivity)
	}

	// Bob should have 1 DLQ
	if bob.DLQCount != 1 {
		t.Errorf("bob dlq = %d, want 1", bob.DLQCount)
	}

	// Bob should have unknown presence (no presence written)
	if bob.PresenceStatus != "unknown" {
		t.Errorf("bob presence = %q, want %q", bob.PresenceStatus, "unknown")
	}

}

func TestRunOpsChecksProjectsDeferredNotificationAttempt(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatalf("ensure root dirs: %v", err)
	}
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatalf("ensure agent dirs: %v", err)
	}
	if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{
		Version: 1,
		Agents:  []string{"codex"},
	}, true); err != nil {
		t.Fatalf("write config: %v", err)
	}
	writer := notificationattempt.NewWriter(root, "codex")
	lifecycle, err := writer.Begin([]string{"msg-doctor-deferred"}, "external")
	if err != nil {
		t.Fatalf("begin notification attempt: %v", err)
	}
	if err := writer.Transition(lifecycle, notificationattempt.StateDeferred, "provider busy"); err != nil {
		t.Fatalf("defer notification attempt: %v", err)
	}

	result := runOpsChecks(root, "test_source", false)
	if len(result.Agents) != 1 || len(result.Agents[0].NotificationAttempts) != 1 {
		t.Fatalf("ops agents = %#v, want one projected notification attempt", result.Agents)
	}
	attempt := result.Agents[0].NotificationAttempts[0]
	if attempt.State != notificationattempt.StateDeferred || !attempt.RetryPending {
		t.Fatalf("projected notification attempt = %#v, want deferred retry-pending", attempt)
	}
	foundHint := false
	for _, hint := range result.Hints {
		if hint.Code == "notification_deferred" {
			foundHint = true
			break
		}
	}
	if !foundHint {
		t.Fatalf("ops hints = %#v, want notification_deferred warning", result.Hints)
	}
}

func TestRunOpsChecks_RejectsInvalidConfiguredHandleBeforePaths(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{
		Version: 1,
		Agents:  []string{"../escape", "good"},
	}, true); err != nil {
		t.Fatal(err)
	}
	result := runOpsChecks(root, "test", false)
	for _, agent := range result.Agents {
		if agent.Handle == "../escape" {
			t.Fatal("invalid configured handle was used")
		}
	}
	found := false
	for _, hint := range result.Hints {
		if hint.Code == "config_error" && strings.Contains(hint.Message, "../escape") {
			found = true
		}
	}
	if !found {
		t.Fatal("expected config_error hint for invalid configured handle")
	}
}

func TestRunOpsChecks_OperatorGateReportsWithoutConfig(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatalf("ensure root dirs: %v", err)
	}
	if err := fsq.EnsureAgentDirs(root, reservedHumanHandle); err != nil {
		t.Fatalf("ensure user dirs: %v", err)
	}
	gatePath := filepath.Join(fsq.AgentInboxNew(root, reservedHumanHandle), "gate.md")
	if err := os.WriteFile(gatePath, []byte("gate"), 0o600); err != nil {
		t.Fatalf("write gate: %v", err)
	}
	if err := os.Chtimes(gatePath, time.Now().Add(-44*time.Second), time.Now().Add(-44*time.Second)); err != nil {
		t.Fatalf("chtimes gate: %v", err)
	}

	result := runOpsChecks(root, "env", false)
	if result.OperatorGate == nil {
		t.Fatal("operator_gate is nil, want populated")
	}
	if result.OperatorGate.OpenCount != 1 {
		t.Fatalf("open_count = %d, want 1", result.OperatorGate.OpenCount)
	}
	if result.OperatorGate.OldestGateAgeSeconds < 43 || result.OperatorGate.OldestGateAgeSeconds > 45 {
		t.Fatalf("oldest_gate_age_seconds = %v, want about 44", result.OperatorGate.OldestGateAgeSeconds)
	}
}

func TestRunOpsChecks_ReportsStaleWakeLock(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatalf("ensure root dirs: %v", err)
	}
	if err := fsq.EnsureAgentDirs(root, "alice"); err != nil {
		t.Fatalf("ensure alice dirs: %v", err)
	}
	cfgPath := filepath.Join(root, "meta", "config.json")
	if err := config.WriteConfig(cfgPath, config.Config{
		Version: 1,
		Agents:  []string{"alice"},
	}, true); err != nil {
		t.Fatalf("write config: %v", err)
	}

	// A dead macOS wake leaves a lock that advertises loop health; review of
	// the loop-health doctor change found that path dropped the fix advice.
	lockPath := writeWakeLockForTest(t, root, "alice", wakeLock{
		PID:          999999999,
		Executable:   "/opt/homebrew/bin/amq",
		HealthSchema: wakeHealthSchema,
	})

	result := runOpsChecks(root, "test_source", false)
	if len(result.WakeLocks) != 1 {
		t.Fatalf("wake lock count = %d, want 1", len(result.WakeLocks))
	}
	got := result.WakeLocks[0]
	if got.Status != string(wakeLockStale) {
		t.Fatalf("status = %q, want stale", got.Status)
	}
	if got.Agent != "alice" {
		t.Fatalf("agent = %q, want alice", got.Agent)
	}
	if got.Reason != "pid not running" {
		t.Fatalf("reason = %q, want pid not running", got.Reason)
	}
	wantFix := doctorRootCommandForOS(root, "", runtime.GOOS, "--fix-wake-locks")
	if got.Fix != wantFix {
		t.Fatalf("fix = %q, want %q", got.Fix, wantFix)
	}
	if strings.Contains(got.Fix, "--ignore-session-pin") {
		t.Fatalf("fix advice bypasses session pin: %q", got.Fix)
	}
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("lock should not be removed without fix flag: %v", err)
	}
}

func TestRunOpsChecks_FixesStaleWakeLock(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatalf("ensure root dirs: %v", err)
	}
	if err := fsq.EnsureAgentDirs(root, "alice"); err != nil {
		t.Fatalf("ensure alice dirs: %v", err)
	}
	cfgPath := filepath.Join(root, "meta", "config.json")
	if err := config.WriteConfig(cfgPath, config.Config{
		Version: 1,
		Agents:  []string{"alice"},
	}, true); err != nil {
		t.Fatalf("write config: %v", err)
	}

	lockPath := writeWakeLockForTest(t, root, "alice", wakeLock{
		PID:        999999999,
		Executable: "/opt/homebrew/bin/amq",
	})

	result := runOpsChecks(root, "test_source", true)
	if len(result.WakeLocks) != 1 {
		t.Fatalf("wake lock count = %d, want 1", len(result.WakeLocks))
	}
	got := result.WakeLocks[0]
	if got.Status != "fixed" {
		t.Fatalf("status = %q, want fixed", got.Status)
	}
	if !got.Removed {
		t.Fatal("expected Removed=true")
	}
	if got.RepairAvailable || got.Repair != "" {
		t.Fatalf("repair should be cleared after fix: %#v", got)
	}
	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Fatalf("lock should be removed, stat err=%v", err)
	}
}

func establishDoctorWakeLifecycleGuardForTest(t *testing.T, root, agent string) {
	t.Helper()
	if err := withWakeLifecycleGuard(root, agent, func() error { return nil }); err != nil {
		t.Fatalf("establish wake lifecycle guard: %v", err)
	}
}

// TestRunOpsChecks_ReportsRemoteCompanion pins an observed gap (#815):
// doctor --ops promised visibility of companion-supervised
// amq-remote up registrations, but nothing read the keepalive registry.
// The doctor must project adapter "remote" entries for the inspected root.
func TestRunOpsChecks_ReportsRemoteCompanion(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatalf("ensure root dirs: %v", err)
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	regPath := filepath.Join(home, ".amq-keepalive", "registry.json")
	if err := os.MkdirAll(filepath.Dir(regPath), 0o700); err != nil {
		t.Fatalf("mkdir registry dir: %v", err)
	}
	if _, err := registry.New(regPath).Upsert(registry.Entry{
		Root: root, Agent: "amq-remote", Adapter: "remote", Target: root,
	}); err != nil {
		t.Fatalf("Upsert companion entry: %v", err)
	}
	// A different root's companion must not leak into this root's report.
	if _, err := registry.New(regPath).Upsert(registry.Entry{
		Root: "/tmp/other-root", Agent: "amq-remote", Adapter: "remote", Target: "/tmp/other-root",
	}); err != nil {
		t.Fatalf("Upsert other-root companion: %v", err)
	}

	result := runOpsChecks(root, "test_source", false)
	companions := result.Companions
	if len(companions) != 1 {
		t.Fatalf("companions = %#v, want exactly this root's remote entry", companions)
	}
	c := companions[0]
	if c.Agent != "amq-remote" || c.Adapter != "remote" || c.Root != root {
		t.Fatalf("companion = %#v, want amq-remote/remote/%s", c, root)
	}
	// The test's registry row holds no lifetime lock (no companion process
	// exists here). On flock platforms the lock projection reports the
	// truth: stale + not-held, never a phantom "active". On platforms
	// without a lock probe the contract is fail-closed: the recorded state
	// is kept verbatim with lock "unknown". Do not weaken
	// the Unix assertion or fake a verdict anywhere. The State field
	// is asserted too; CI runs this branch compile-only on
	// windows-latest, so its value there is compile-time.
	switch runtime.GOOS {
	case "windows", "plan9", "js":
		// prepareEntry defaults an empty State to "attached" (store.go), and
		// the row below sets none — verbatim here means "attached". The unix
		// branch never sees this value: its probe downgrades the state to
		// "stale".
		if c.State != "attached" {
			t.Fatalf("companion state = %q, want the recorded state kept verbatim on a probe-less platform", c.State)
		}
		if c.Lock != "unknown" {
			t.Fatalf("companion lock = %q, want unknown on a probe-less platform", c.Lock)
		}
		if c.ProbeError == "" {
			t.Fatalf("companion probe_error empty on a probe-less platform; the failure must be surfaced")
		}
	default:
		if c.State != "stale" || c.Lock != "not-held" {
			t.Fatalf("companion = state %q lock %q, want stale/not-held (lockless row)", c.State, c.Lock)
		}
	}
}

// TestRunOpsChecks_CompanionRegistryAbsentCreatesNothingAndUnreadableWarns
// pins an observed defect (#815): doctor used Store.Load, whose withLock
// creates the home registry directory and its lock file and chmods the lock —
// a passive diagnostic must not create files. Absence must be an empty
// companion list; a corrupt registry must surface as a hint, never silently
// read as "no companions".
func TestRunOpsChecks_CompanionRegistryAbsentCreatesNothingAndUnreadableWarns(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatalf("ensure root dirs: %v", err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	regDir := filepath.Join(home, ".amq-keepalive")

	// Absent registry: no files created, no companions projected.
	result := runOpsChecks(root, "test_source", false)
	if len(result.Companions) != 0 {
		t.Fatalf("companions for absent registry = %#v, want none", result.Companions)
	}
	for _, dir := range []string{regDir, filepath.Join(home, ".amq")} {
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("doctor created %s: stat err=%v, want absent", dir, err)
		}
	}

	// Corrupt registry: surfaced as a warn hint, not silent emptiness.
	if err := os.MkdirAll(regDir, 0o700); err != nil {
		t.Fatalf("mkdir registry dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(regDir, "registry.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatalf("write corrupt registry: %v", err)
	}
	result = runOpsChecks(root, "test_source", false)
	var warned bool
	for _, hint := range result.Hints {
		if hint.Code == "companion_registry_unreadable" && hint.Status == "warn" {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("corrupt companion registry produced no companion_registry_unreadable hint; hints=%#v", result.Hints)
	}
}

// A .DS_Store, a non-.md file, or a directory in inbox/new is not unread mail
// (audit 2026-11-10).
func TestOpsMailboxCountCountsOnlyMessageFiles(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{".DS_Store", "notes.txt", "msg.md"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "sub.md"), 0o700); err != nil {
		t.Fatal(err)
	}
	if count, _, errText := opsMailboxCount(dir, true, time.Now(), nil); count != 1 || errText != "" {
		t.Fatalf("count = %d (%q), want 1", count, errText)
	}
}

// Doctor dates a seat's newest sent message from its id and its last read
// of mail from the receipt the drain writes, not from the mail's delivery.
func TestRunOpsChecksReportsLastSentAndLastRead(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureAgentDirs(root, "alice"); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{Version: 1, Agents: []string{"alice"}}, true); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	// Review of the first build: a send time ahead of the clock gave a
	// negative age, so the seat read Working and never Stalled.
	for _, at := range []time.Time{now.Add(-2 * time.Hour), now.Add(time.Hour)} {
		id, err := format.NewMessageID(at)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(root, "alice"), id+".md"), []byte("sent"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	id, err := format.NewMessageID(now.Add(-2 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	deliverGuardMessage(t, root, "alice", id)
	delivered := filepath.Join(fsq.AgentInboxNew(root, "alice"), id+".md")
	if err := os.Chtimes(delivered, now.Add(-3*time.Hour), now.Add(-3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := drainInboxItems(openDeliveryRootForCLITest(t, root), root, "alice", false, 0, &headerValidator{}); err != nil {
		t.Fatal(err)
	}
	drainedAt := now.Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(fsq.AgentReceipts(root, "alice"), receipt.Filename(id, "alice", receipt.StageDrained)), drainedAt, drainedAt); err != nil {
		t.Fatal(err)
	}
	// Live run of the first receipt build: the wake's notification ledger
	// in receipts/ read as a read of mail seconds old on a seat with 57
	// unread messages.
	if err := os.WriteFile(filepath.Join(fsq.AgentReceipts(root, "alice"), "notification-attempts.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	result := runOpsChecks(root, "test_source", false)
	if len(result.Agents) != 1 {
		t.Fatalf("agents = %+v, want alice only", result.Agents)
	}
	a := result.Agents[0]
	if a.LastSentAgeSeconds == nil || a.LastReadAgeSeconds == nil {
		t.Fatalf("last sent age = %v, last read age = %v; want both", a.LastSentAgeSeconds, a.LastReadAgeSeconds)
	}
	if sent := *a.LastSentAgeSeconds; sent < 7100 || sent > 7300 {
		t.Fatalf("last sent age = %v, want about 7200", sent)
	}
	if read := *a.LastReadAgeSeconds; read < 3500 || read > 3700 {
		t.Fatalf("last read age = %v, want about 3600: the drain's receipt, not the delivery or another record", read)
	}
}

// A session root without its own config reads the base roster under --fix-wake-locks, with no false config_error (audit 2026-11-10).
func TestRunOpsChecksFixWakeLocksUsesBaseConfigForSessionRoot(t *testing.T) {
	parent := t.TempDir()
	baseRoot := filepath.Join(parent, ".agent-mail")
	currentRoot := filepath.Join(baseRoot, "collab")
	if err := fsq.EnsureAgentDirs(currentRoot, "alice"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(baseRoot, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(baseRoot, "meta", "config.json"), config.Config{
		Version: 1,
		Agents:  []string{"alice"},
	}, true); err != nil {
		t.Fatal(err)
	}
	result := runOpsChecks(currentRoot, "env", true)
	for _, hint := range result.Hints {
		if hint.Code == "config_error" {
			t.Fatalf("false config_error under fix: %s", hint.Message)
		}
	}
}

// doctor --ops splits one agent's unread mail by the wake rule: a passive
// message never starts a turn, and the split names both sides only when the
// passive side is not empty (agent-message-queue-9w4b).
func TestRunOpsChecksSplitsUnreadIntoEligibleAndPassive(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatalf("ensure root dirs: %v", err)
	}
	if err := fsq.EnsureAgentDirs(root, "carol"); err != nil {
		t.Fatalf("ensure agent dirs: %v", err)
	}
	if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{
		Version: 1,
		Agents:  []string{"carol"},
	}, true); err != nil {
		t.Fatalf("write config: %v", err)
	}

	deliver := func(name string, header format.Header, mtime time.Time) {
		t.Helper()
		msg := format.Message{Header: header, Body: "body"}
		data, err := msg.Marshal()
		if err != nil {
			t.Fatalf("marshal %s: %v", name, err)
		}
		path, err := deliverToInboxForTest(t, root, "carol", name, data)
		if err != nil {
			t.Fatalf("deliver %s: %v", name, err)
		}
		if !mtime.IsZero() {
			if err := os.Chtimes(path, mtime, mtime); err != nil {
				t.Fatalf("chtimes %s: %v", name, err)
			}
		}
	}
	base := format.Header{
		Schema:  1,
		From:    "dan",
		To:      []string{"carol"},
		Thread:  "p2p/carol__dan",
		Subject: "Test",
		Created: time.Now().UTC().Format(time.RFC3339Nano),
	}

	urgent := base
	urgent.ID = "urgent-1"
	urgent.Notify = format.NotifyPassive
	urgent.Priority = format.PriorityUrgent
	deliver("urgent-passive.md", urgent, time.Time{})

	for _, id := range []string{"normal-1", "normal-2"} {
		normal := base
		normal.ID = id
		deliver(id+".md", normal, time.Time{})
	}
	for _, id := range []string{"passive-1", "passive-2", "passive-3"} {
		passive := base
		passive.ID = id
		passive.Notify = format.NotifyPassive
		deliver(id+".md", passive, time.Time{})
	}

	result := runOpsChecks(root, "test_source", false)
	var carol *opsAgent
	for i := range result.Agents {
		if result.Agents[i].Handle == "carol" {
			carol = &result.Agents[i]
		}
	}
	if carol == nil {
		t.Fatal("carol missing from ops agents")
	}
	if carol.UnreadCount != 6 || carol.EligibleCount != 3 || carol.PassiveCount != 3 {
		t.Fatalf("carol unread=%d eligible=%d passive=%d, want 6/3/3", carol.UnreadCount, carol.EligibleCount, carol.PassiveCount)
	}
}

// The eligible-oldest age tracks only eligible mail (not the older passive
// neighbor), and is zero when only passive mail waits — no eligible unread
// to mark anyone stalled.
func TestRunOpsChecksComputesOldestEligibleUnreadAge(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatalf("ensure root dirs: %v", err)
	}
	if err := fsq.EnsureAgentDirs(root, "carol"); err != nil {
		t.Fatalf("ensure agent dirs: %v", err)
	}
	if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{
		Version: 1,
		Agents:  []string{"carol"},
	}, true); err != nil {
		t.Fatalf("write config: %v", err)
	}
	base := format.Header{
		Schema:  1,
		From:    "dan",
		To:      []string{"carol"},
		Thread:  "p2p/carol__dan",
		Subject: "Test",
		Created: time.Now().UTC().Format(time.RFC3339Nano),
	}
	deliver := func(name string, header format.Header, mtime time.Time) {
		t.Helper()
		msg := format.Message{Header: header, Body: "body"}
		data, err := msg.Marshal()
		if err != nil {
			t.Fatalf("marshal %s: %v", name, err)
		}
		path, err := deliverToInboxForTest(t, root, "carol", name, data)
		if err != nil {
			t.Fatalf("deliver %s: %v", name, err)
		}
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatalf("chtimes %s: %v", name, err)
		}
	}
	now := time.Now()
	// Three passives, the oldest 2 hours. One eligible, 30 minutes. The
	// oldest eligible age must be ~30 min, not 2 h.
	for i, h := range []int{2, 1, 1} {
		passive := base
		passive.ID = fmt.Sprintf("passive-%d", i)
		passive.Notify = format.NotifyPassive
		deliver(passive.ID+".md", passive, now.Add(-time.Duration(h)*time.Hour))
	}
	newer := base
	newer.ID = "newer-normal"
	deliver("newer-normal.md", newer, now.Add(-30*time.Minute))
	result := runOpsChecks(root, "test_source", false)
	var carol *opsAgent
	for i := range result.Agents {
		if result.Agents[i].Handle == "carol" {
			carol = &result.Agents[i]
		}
	}
	if carol == nil {
		t.Fatal("carol missing from ops agents")
	}
	age := carol.OldestEligibleUnreadAgeSeconds
	if age < 25*60 || age > 35*60 {
		t.Errorf("OldestEligibleUnreadAgeSeconds = %.0f, want ~1800 (oldest eligible only, not the older passive neighbor)", age)
	}
}

// When only passive mail waits, OldestEligibleUnreadAgeSeconds is zero:
// no eligible unread message exists, so there is no age to mark anyone
// stalled.
func TestRunOpsChecksOldestEligibleZeroForPassiveOnly(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatalf("ensure root dirs: %v", err)
	}
	if err := fsq.EnsureAgentDirs(root, "carol"); err != nil {
		t.Fatalf("ensure agent dirs: %v", err)
	}
	if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{
		Version: 1,
		Agents:  []string{"carol"},
	}, true); err != nil {
		t.Fatalf("write config: %v", err)
	}
	base := format.Header{
		Schema:  1,
		From:    "dan",
		To:      []string{"carol"},
		Thread:  "p2p/carol__dan",
		Subject: "Test",
		Created: time.Now().UTC().Format(time.RFC3339Nano),
	}
	passive := base
	passive.ID = "passive-1"
	passive.Notify = format.NotifyPassive
	msg := format.Message{Header: passive, Body: "body"}
	data, err := msg.Marshal()
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	path, err := deliverToInboxForTest(t, root, "carol", "passive-1.md", data)
	if err != nil {
		t.Fatalf("deliver: %v", err)
	}
	if err := os.Chtimes(path, time.Now().Add(-2*time.Hour), time.Now().Add(-2*time.Hour)); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	result := runOpsChecks(root, "test_source", false)
	var carol *opsAgent
	for i := range result.Agents {
		if result.Agents[i].Handle == "carol" {
			carol = &result.Agents[i]
		}
	}
	if carol == nil {
		t.Fatal("carol missing from ops agents")
	}
	if carol.OldestEligibleUnreadAgeSeconds != 0 {
		t.Errorf("OldestEligibleUnreadAgeSeconds = %.0f, want 0 (passive-only)", carol.OldestEligibleUnreadAgeSeconds)
	}
}
