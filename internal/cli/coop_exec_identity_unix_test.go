//go:build darwin || linux

package cli

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	boardsource "github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/roster"
)

// Bead agent-message-queue-t97.4 (research 1, Pro finding 7): coop exec
// --me reviewer left no record of the harness, so the handle stayed
// unregistered; the record must come from the common exec boundary, also
// with --no-wake, naming disabled and an unknown binary.
func TestCoopExecRecordsTheHarnessItStarts(t *testing.T) {
	root := filepath.Join(secureTempDirForTest(t), "queue")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "pi"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	sentinel := errors.New("exec sentinel")
	oldExec := coopExecProcess
	coopExecProcess = func(string, []string, []string) error { return sentinel }
	t.Cleanup(func() { coopExecProcess = oldExec })

	for _, tc := range []struct{ binary, harness string }{{"sh", "other"}, {"pi", "pi"}} {
		err := runCoopExec([]string{"--root", root, "--me", "reviewer", "--no-wake", "--named=false", "-y", tc.binary})
		if !errors.Is(err, sentinel) {
			t.Fatalf("coop exec %s: %v, want exec sentinel", tc.binary, err)
		}
		rec, err := agentidentity.Read(root, "reviewer")
		if err != nil || rec.Harness != tc.harness || rec.Wrapper != "" {
			t.Fatalf("after coop exec %s: record %+v err=%v, want harness %s", tc.binary, rec, err, tc.harness)
		}
	}
	reg := roster.ClassifyAt(roster.For(root, ""), root, "reviewer")
	if reg.Status != registrationObserved {
		t.Fatalf("reviewer registration = %q, want observed", reg.Status)
	}
}

func TestCoopExecRoleIdentity(t *testing.T) {
	clearSendMailboxTestEnv(t)
	sentinel := errors.New("exec sentinel")
	oldExec := coopExecProcess
	coopExecProcess = func(string, []string, []string) error { return sentinel }
	t.Cleanup(func() { coopExecProcess = oldExec })

	for _, tc := range []struct {
		name            string
		roles           []string
		wantRole        string
		wantErr         string
		wantIdentity    bool
		board           bool
		ticketRole      string
		initialRole     string
		corruptIdentity bool
		wantUnchanged   bool
	}{
		{name: "coordinator", roles: []string{"coordinator"}, wantRole: "coordinator", wantIdentity: true, board: true},
		{name: "lead", roles: []string{"lead"}, wantRole: "lead", wantIdentity: true, board: true},
		{name: "coder", roles: []string{"coder"}, wantRole: "coder", wantIdentity: true, board: true},
		{name: "bad value refused before anything is written", roles: []string{"not a role"}, wantErr: "launch role", wantUnchanged: true},
		{name: "no role flag", roles: []string{""}, wantIdentity: true},
		{name: "corrupt identity then plain exec", roles: []string{""}, wantIdentity: true, corruptIdentity: true},
		{name: "empty then role", roles: []string{"", "coder"}, wantRole: "coder", wantIdentity: true, board: true},
		{name: "role then omitted", roles: []string{"lead", ""}, wantRole: "lead", wantIdentity: true, board: true},
		{name: "launch role then plain exec", roles: []string{""}, wantRole: "lead", wantIdentity: true, board: true, initialRole: "lead"},
		{name: "same recorded role", roles: []string{"lead", "lead"}, wantRole: "lead", wantIdentity: true, board: true},
		{name: "different recorded role", roles: []string{"lead", "coder"}, wantRole: "lead", wantErr: "conflicts with recorded role", wantIdentity: true},
		{name: "managed ticket conflict, nothing written", roles: []string{"coder"}, wantErr: "conflicts with managed launch role", ticketRole: "lead", wantUnchanged: true},
		{name: "managed same role", roles: []string{"lead"}, wantRole: "lead", wantIdentity: true, ticketRole: "lead"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(secureTempDirForTest(t), "queue")
			if tc.initialRole != "" || tc.corruptIdentity {
				if err := fsq.EnsureRootDirs(root); err != nil {
					t.Fatal(err)
				}
				if err := fsq.EnsureAgentDirs(root, "reviewer"); err != nil {
					t.Fatal(err)
				}
				if tc.corruptIdentity {
					if err := os.WriteFile(agentidentity.Path(root, "reviewer"), []byte("{"), 0o600); err != nil {
						t.Fatal(err)
					}
				} else {
					record := agentidentity.New("reviewer", harness.Claude, "", time.Now())
					record.Launch = &agentidentity.LaunchFacts{Role: tc.initialRole, Cwd: "/work/team", Model: "provider/model"}
					publishCoopExecTestIdentity(t, root, record)
				}
			}
			if tc.ticketRole != "" {
				project := secureTempDirForTest(t)
				root = filepath.Join(project, "session")
				if err := fsq.EnsureRootDirs(root); err != nil {
					t.Fatal(err)
				}
				if err := fsq.EnsureAgentDirs(root, "reviewer"); err != nil {
					t.Fatal(err)
				}
				identity, err := fsq.SnapshotDeliveryRoot(root)
				if err != nil {
					t.Fatal(err)
				}
				deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = deliveryRoot.Close() }()
				amqExecutable, err := os.Executable()
				if err != nil {
					t.Fatal(err)
				}
				nonce := "62626262-6262-4262-8262-626262626262"
				lease, err := launch.AcquireLease(deliveryRoot, nonce)
				if err != nil {
					t.Fatal(err)
				}
				if err := lease.LockHandles("reviewer"); err != nil {
					t.Fatal(err)
				}
				ticket, err := launch.NewExecutionTicket(launch.ExecutionTicketRequest{
					Handle: "reviewer", LaunchNonce: nonce, Mode: launch.AdapterModeMint,
					Provider: launch.ClaudeProvider, Launch: &agentidentity.LaunchFacts{Role: tc.ticketRole},
					ProjectRoot: project, SessionRoot: root, Cwd: project,
					ProviderExecutable: "/usr/bin/true", AMQExecutable: amqExecutable,
					TargetArgv: []string{"/usr/bin/true"},
					Execution:  &launch.PrepareExecutionOptions{WakeMode: "disabled", AuditReason: "test"},
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := launch.WriteExecutionTicket(deliveryRoot, lease, ticket); err != nil {
					t.Fatal(err)
				}
				if err := launch.WriteConversation(deliveryRoot, lease, launch.ConversationRecord{
					Version: launch.ConversationVersion, Handle: "reviewer", State: launch.CapturePending, LaunchNonce: nonce,
				}); err != nil {
					t.Fatal(err)
				}
				if err := lease.Release(); err != nil {
					t.Fatal(err)
				}
				t.Chdir(project)
				t.Setenv(launch.InternalLaunchNonceEnv, nonce)
				self := os.Getpid()
				owner := wakeOwner{PID: self, ProcessStart: "12345", BootID: "11111111-1111-1111-1111-111111111111", SessionID: 99}
				stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
					return wakeProcessInfo{PID: pid, Running: pid == self, StartToken: owner.ProcessStart, BootID: owner.BootID}
				})
				stubWakeProcessSID(t, func(int) (int, error) { return owner.SessionID, nil })
			}
			beforeTree := ""
			if tc.wantUnchanged {
				beforeTree = snapshotTreeDigest(t, root)
			}
			for i, role := range tc.roles {
				args := []string{"--root", root, "--me", "reviewer", "--no-wake", "--named=false", "-y"}
				command := "sh"
				if tc.ticketRole != "" {
					args = []string{"--root", root, "--me", "reviewer", "--no-wake", "--managed-no-wake-reason", "test"}
					command = "/usr/bin/true"
				}
				if role != "" {
					args = append(args, "--role", role)
				}
				args = append(args, command)
				err := runCoopExec(args)
				if i == len(tc.roles)-1 && tc.wantErr != "" {
					if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), tc.wantErr) || strings.Contains(err.Error(), "\n") {
						t.Fatalf("role refusal = %v (exit %d), want one usage line containing %q", err, GetExitCode(err), tc.wantErr)
					}
					continue
				}
				if !errors.Is(err, sentinel) {
					t.Fatalf("coop exec role %q: %v, want exec sentinel", role, err)
				}
			}

			if tc.wantUnchanged {
				if afterTree := snapshotTreeDigest(t, root); afterTree != beforeTree {
					t.Fatalf("refused role changed the root tree: before %s, after %s", beforeTree, afterTree)
				}
			}

			record, err := agentidentity.Read(root, "reviewer")
			if !tc.wantIdentity {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("identity after refused role = %+v, %v; want no record", record, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantRole == "" {
				if record.Launch != nil && record.Launch.Role != "" {
					t.Fatalf("role without flag = %q, want empty", record.Launch.Role)
				}
			} else if record.Launch == nil || record.Launch.Role != tc.wantRole {
				t.Fatalf("recorded launch = %+v, want role %q", record.Launch, tc.wantRole)
			}
			if tc.initialRole != "" && (record.Launch.Cwd != "" || record.Launch.Model != "") {
				t.Fatalf("plain exec kept launch cwd or model: %+v", record.Launch)
			}
			if !tc.board {
				return
			}

			who, err := captureEnvStdout(t, func() error { return runWho([]string{"--root", root, "--json"}) })
			if err != nil {
				t.Fatal(err)
			}
			result := boardsource.BuildAMQ(boardsource.AMQCapture{
				SessionList: []byte(`{"sessions":[],"base":{"path":"/q","agents":["reviewer"]}}`),
				Who:         []byte(who),
				Doctor:      map[string][]byte{"": []byte(`{"ops":{"agents":[{"handle":"reviewer"}]}}`)},
				ThreadOpen:  []byte(`{"schema":"amq/thread-open/v1","items":[]}`),
				ObservedAt:  time.Now(),
			})
			if len(result.Roster) != 1 || result.Roster[0].Role != tc.wantRole {
				t.Fatalf("board source roster = %+v, want role %q", result.Roster, tc.wantRole)
			}
		})
	}
}

// Review finding: a conflicting role must be refused before provisioning creates queue state.
func TestCoopExecRoleConflictDoesNotProvision(t *testing.T) {
	clearSendMailboxTestEnv(t)
	root := filepath.Join(secureTempDirForTest(t), "queue")
	if err := os.MkdirAll(filepath.Join(root, "agents", "reviewer"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(root, "meta", "config.json")
	if err := os.WriteFile(configPath, []byte("{\"version\":1,\"agents\":[\"reviewer\"]}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	record := agentidentity.New("reviewer", harness.Claude, "", time.Now())
	record.Launch = &agentidentity.LaunchFacts{Role: "lead"}
	publishCoopExecTestIdentity(t, root, record)
	beforeFiles := snapshotTree(t, root)
	beforeConfig, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	oldExec := coopExecProcess
	coopExecProcess = func(string, []string, []string) error { return errors.New("unexpected exec") }
	t.Cleanup(func() { coopExecProcess = oldExec })

	err = runCoopExec([]string{"--root", root, "--me", "reviewer", "--no-wake", "--named=false", "-y", "--role", "coder", "sh"})
	if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "conflicts with recorded role") {
		t.Fatalf("role refusal = %v (exit %d), want recorded-role usage refusal", err, GetExitCode(err))
	}
	if afterFiles := snapshotTree(t, root); !slices.Equal(afterFiles, beforeFiles) {
		t.Fatalf("conflicting role changed root files:\nbefore: %v\nafter:  %v", beforeFiles, afterFiles)
	}
	afterConfig, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(afterConfig, beforeConfig) {
		t.Fatalf("conflicting role changed config.json:\nbefore: %s\nafter:  %s", beforeConfig, afterConfig)
	}
}

// Review finding: the early conflict check must inspect the selected default session, not its base root.
func TestCoopExecRoleConflictUsesDefaultSession(t *testing.T) {
	clearSendMailboxTestEnv(t)
	baseRoot := initCoopProjectForTest(t, "reviewer")
	projectRoot := filepath.Dir(baseRoot)
	record := agentidentity.New("reviewer", harness.Claude, "", time.Now())
	record.Launch = &agentidentity.LaunchFacts{Role: "lead"}
	publishCoopExecTestIdentity(t, filepath.Join(baseRoot, defaultSessionName), record)
	beforeTree := snapshotTreeDigest(t, projectRoot)
	oldExec := coopExecProcess
	coopExecProcess = func(string, []string, []string) error { return errors.New("unexpected exec") }
	t.Cleanup(func() { coopExecProcess = oldExec })

	err := runCoopExec([]string{"--me", "reviewer", "--no-wake", "--named=false", "-y", "--role", "coder", "sh"})
	if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "conflicts with recorded role") {
		t.Fatalf("default-session role refusal = %v (exit %d), want recorded-role usage refusal", err, GetExitCode(err))
	}
	if afterTree := snapshotTreeDigest(t, projectRoot); afterTree != beforeTree {
		t.Fatalf("default-session conflict changed the project tree: before %s, after %s", beforeTree, afterTree)
	}
}

// Review finding: a concurrent publisher can record a different role after the early conflict check.
func TestPublishAgentIdentityKeepsRecordedRole(t *testing.T) {
	root := filepath.Join(secureTempDirForTest(t), "queue")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root, "reviewer"); err != nil {
		t.Fatal(err)
	}
	record := agentidentity.New("reviewer", harness.Claude, "", time.Now())
	record.Launch = &agentidentity.LaunchFacts{Role: "lead"}
	publishCoopExecTestIdentity(t, root, record)
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	rootID := deliveryRootIdentityToken(deliveryRoot)
	if err := deliveryRoot.Close(); err != nil {
		t.Fatal(err)
	}

	_, stderr := captureOutput(t, func() error {
		publishAgentIdentity(root, rootID, "reviewer", harness.Invocation{
			Harness: harness.Claude,
			Launch:  &agentidentity.LaunchFacts{Role: "coder"},
		})
		return nil
	})
	record, err = agentidentity.Read(root, "reviewer")
	if err != nil {
		t.Fatal(err)
	}
	if record.Launch == nil || record.Launch.Role != "lead" {
		t.Fatalf("recorded launch = %+v, want the existing lead role", record.Launch)
	}
	if !strings.Contains(stderr, "keeping recorded role") {
		t.Fatalf("role conflict warning = %q, want a recorded-role warning", stderr)
	}
}

// PR #3332 review finding: a verified managed launch ticket must refresh a
// previously recorded seat role instead of keeping the stale role.
func TestManagedLaunchRefreshesRecordedRole(t *testing.T) {
	clearSendMailboxTestEnv(t)
	project := secureTempDirForTest(t)
	root := filepath.Join(project, "session")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root, "reviewer"); err != nil {
		t.Fatal(err)
	}
	recorded := agentidentity.New("reviewer", harness.Claude, "", time.Now())
	recorded.Launch = &agentidentity.LaunchFacts{Role: "lead", Cwd: "/work/old", Model: "old/model"}
	publishCoopExecTestIdentity(t, root, recorded)

	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = deliveryRoot.Close() }()
	amqExecutable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	nonce := "62626262-6262-4262-8262-626262626262"
	lease, err := launch.AcquireLease(deliveryRoot, nonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("reviewer"); err != nil {
		t.Fatal(err)
	}
	ticket, err := launch.NewExecutionTicket(launch.ExecutionTicketRequest{
		Handle: "reviewer", LaunchNonce: nonce, Mode: launch.AdapterModeMint,
		Provider: launch.ClaudeProvider, Launch: &agentidentity.LaunchFacts{Role: "coder", Cwd: project, Model: "new/model"},
		ProjectRoot: project, SessionRoot: root, Cwd: project,
		ProviderExecutable: "/usr/bin/true", AMQExecutable: amqExecutable,
		TargetArgv: []string{"/usr/bin/true"},
		Execution:  &launch.PrepareExecutionOptions{WakeMode: "disabled", AuditReason: "test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteExecutionTicket(deliveryRoot, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteConversation(deliveryRoot, lease, launch.ConversationRecord{
		Version: launch.ConversationVersion, Handle: "reviewer", State: launch.CapturePending, LaunchNonce: nonce,
	}); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	t.Setenv(launch.InternalLaunchNonceEnv, nonce)
	self := os.Getpid()
	owner := wakeOwner{PID: self, ProcessStart: "12345", BootID: "11111111-1111-1111-1111-111111111111", SessionID: 99}
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		return wakeProcessInfo{PID: pid, Running: pid == self, StartToken: owner.ProcessStart, BootID: owner.BootID}
	})
	stubWakeProcessSID(t, func(int) (int, error) { return owner.SessionID, nil })
	sentinel := errors.New("exec sentinel")
	oldExec := coopExecProcess
	coopExecProcess = func(string, []string, []string) error { return sentinel }
	t.Cleanup(func() { coopExecProcess = oldExec })

	err = runCoopExec([]string{"--root", root, "--me", "reviewer", "--no-wake", "--managed-no-wake-reason", "test", "/usr/bin/true"})
	if !errors.Is(err, sentinel) {
		t.Fatalf("managed coop exec = %v, want exec sentinel", err)
	}
	got, err := agentidentity.Read(root, "reviewer")
	if err != nil {
		t.Fatal(err)
	}
	if got.Launch == nil || got.Launch.Role != "coder" || got.Launch.Cwd != project || got.Launch.Model != "new/model" {
		t.Fatalf("managed launch identity = %+v, want refreshed coder launch facts", got.Launch)
	}
}

func publishCoopExecTestIdentity(t *testing.T, root string, record agentidentity.Record) {
	t.Helper()
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	if err := agentidentity.Publish(deliveryRoot, record); err != nil {
		_ = deliveryRoot.Close()
		t.Fatal(err)
	}
	if err := deliveryRoot.Close(); err != nil {
		t.Fatal(err)
	}
}

// A renamed Pi build was published as Other (agent-message-queue-yuef).
func TestCoopExecRunsTheDeclaredAlias(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	userDir := filepath.Join(home, ".amq")
	if err := os.Mkdir(userDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userDir, "harnesses.json"), []byte(`{"aliases":{"work-agent":"pi"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(home, "WORK-AGENT.exe")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(secureTempDirForTest(t), "queue")
	sentinel := errors.New("exec sentinel")
	old := coopExecProcess
	var actualPath string
	var actualArgv []string
	coopExecProcess = func(path string, argv, _ []string) error {
		actualPath, actualArgv = path, argv
		return sentinel
	}
	t.Cleanup(func() { coopExecProcess = old })
	_, stderr := captureOutput(t, func() error {
		err := runCoopExec([]string{"--root", root, "--me", "reviewer", "--no-wake", "--named", bin, "--", "--name", "user-selected", "a b"})
		if !errors.Is(err, sentinel) {
			t.Fatalf("exec: %v", err)
		}
		return nil
	})
	record, err := agentidentity.Read(root, "reviewer")
	if err != nil || record.Harness != "pi" || record.UserAlias != "WORK-AGENT.exe" {
		t.Fatalf("alias identity = %+v, err=%v", record, err)
	}
	if actualPath != bin || !slices.Equal(actualArgv, []string{bin, "--name", "user-selected", "a b"}) {
		t.Fatalf("exec path=%q argv=%q", actualPath, actualArgv)
	}
	if strings.Count(stderr, "WORK-AGENT.exe runs as harness pi (user alias)") != 1 {
		t.Fatalf("missing or duplicate alias notice: %q", stderr)
	}
	// An invalid alias declaration cannot affect a built-in or the ACP wrapper.
	if err := os.WriteFile(filepath.Join(userDir, "harnesses.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, program := range []string{"pi", "amq-acp"} {
		t.Run(program, func(t *testing.T) {
			cmd := filepath.Join(home, program)
			if err := os.Symlink(bin, cmd); err != nil {
				t.Fatal(err)
			}
			err := runCoopExec([]string{"--root", root, "--me", "reviewer", "--no-wake", "--named=false", cmd})
			if !errors.Is(err, sentinel) {
				t.Fatalf("built-in invocation consulted aliases: %v", err)
			}
		})
	}
}

func TestCoopExecRefusesAliasLaunchBeforeProvisioning(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "work-agent")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	old := coopExecProcess
	coopExecProcess = func(string, []string, []string) error { return errors.New("unexpected exec") }
	t.Cleanup(func() { coopExecProcess = old })
	write := func(data string) func(string) error {
		return func(path string) error { return os.WriteFile(path, []byte(data), 0o600) }
	}
	mode := func(bits os.FileMode) func(string) error {
		return func(path string) error {
			if err := write("{}")(path); err != nil {
				return err
			}
			return os.Chmod(path, bits)
		}
	}
	for _, tc := range []struct {
		name, reason string
		setup        func(string) error
	}{
		{"duplicate alias", "duplicate alias", write(`{"aliases":{"work-agent":"pi","work-agent":"claude"}}`)},
		{"normalized duplicate", "duplicate alias", write(`{"aliases":{"WORK-Agent.exe":"pi","work-agent":"pi"}}`)},
		{"duplicate key", "duplicate key", write(`{"aliases":{},"aliases":{}}`)},
		{"built-in", "reserved", write(`{"aliases":{"PI.exe":"claude"}}`)},
		{"stable name", "reserved", write(`{"aliases":{"cursor":"pi"}}`)},
		{"wrapper", "reserved", write(`{"aliases":{"amq-acp":"pi"}}`)},
		{"path", "invalid alias basename", write(`{"aliases":{"/bin/work-agent":"pi"}}`)},
		{"chain", "known harness", write(`{"aliases":{"work-agent":"next","next":"pi"}}`)},
		{"generic target", "known harness", write(`{"aliases":{"work-agent":"other"}}`)},
		{"array", "expected an object", write(`{"aliases":[]}`)},
		{"unknown key", "unknown key", write(`{"alias":{}}`)},
		{"trailing JSON", "invalid JSON", write("{}{}")},
		{"symlink", "symlink", func(path string) error { return os.Symlink(bin, path) }},
		{"oversize", "too large", write(strings.Repeat(" ", (64<<10)+1))},
		{"directory", "regular file", func(path string) error { return os.Mkdir(path, 0o700) }},
		{"group writable", "group/world-writable", mode(0o620)},
		{"world writable", "group/world-writable", mode(0o602)},
		{"writable parent", "group/world-writable", func(path string) error {
			if err := write("{}")(path); err != nil {
				return err
			}
			return os.Chmod(filepath.Dir(path), 0o770)
		}},
		{"foreign owner", "owned by uid", func(path string) error {
			if err := write("{}")(path); err != nil {
				return err
			}
			return os.Chown(path, os.Geteuid()+1, -1)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			dir := filepath.Join(home, ".amq")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "harnesses.json")
			if err := tc.setup(path); err != nil {
				if tc.name == "foreign owner" && errors.Is(err, os.ErrPermission) {
					t.Skip("changing file ownership requires privilege")
				}
				t.Fatal(err)
			}
			root := filepath.Join(home, "queue")
			err := runCoopExec([]string{"--root", root, "--me", "worker", "-y", "--no-wake", bin})
			if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), tc.reason) || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "correct or remove this file") {
				t.Fatalf("refusal: %v (exit %d)", err, GetExitCode(err))
			}
			if _, err := os.Stat(root); !os.IsNotExist(err) {
				t.Fatalf("queue created before refusal: %v", err)
			}
		})
	}
}

// Review of the identity-harness branch (P1): a managed launch took the
// harness from the ticket's provider executable, which the ticket stores
// symlink-resolved, so a symlinked claude install (a versions/2.1.310
// target) and a pi behind amq-acp (a node_modules cli.js target) were
// recorded as other.
func TestManagedLaunchRecordsTheHarnessOfASymlinkedInstall(t *testing.T) {
	for _, tc := range []struct {
		ticket launch.ExecutionTicket
		want   harness.Invocation
	}{
		{launch.ExecutionTicket{
			Provider:           launch.ClaudeProvider,
			Cwd:                "/work/team",
			ProviderExecutable: "/home/u/.local/share/claude/versions/2.1.310",
			TargetArgv:         []string{"/home/u/.local/bin/claude"},
		}, harness.Invocation{Harness: harness.Claude, Launch: &agentidentity.LaunchFacts{Cwd: "/work/team"}}},
		{launch.ExecutionTicket{
			Provider:           launch.ACPProvider,
			Cwd:                "/work/team",
			ProviderExecutable: "/home/u/.npm/lib/node_modules/pi/dist/cli.js",
			Wrapper:            &launch.Wrapper{Executable: "/opt/amq/amq-acp", Args: []string{"host", "--"}},
			TargetArgv:         []string{"/opt/amq/amq-acp", "host", "--", "/home/u/.npm/bin/pi", "--acp"},
		}, harness.Invocation{Harness: harness.Pi, Wrapper: "amq-acp", Launch: &agentidentity.LaunchFacts{Cwd: "/work/team"}}},
	} {
		got := managedInvocation(tc.ticket)
		if got.Launch == nil || *got.Launch != *tc.want.Launch {
			t.Fatalf("provider %s: launch %+v, want %+v", tc.ticket.Provider, got.Launch, tc.want.Launch)
		}
		got.Launch, tc.want.Launch = nil, nil
		if got != tc.want {
			t.Fatalf("provider %s: invocation %+v, want %+v", tc.ticket.Provider, got, tc.want)
		}
	}
}

// PR #1201 review (Codex P2, twice): coop exec took the expected root
// identity from a lookup of the root path, not from the directory it had
// opened and proven, so a root replaced while its mailbox was provisioned
// received identity.json.
func TestCoopExecIdentitySkipsARootReplacedAfterSelection(t *testing.T) {
	root := filepath.Join(secureTempDirForTest(t), "queue")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("exec sentinel")
	oldExec := coopExecProcess
	coopExecProcess = func(string, []string, []string) error { return sentinel }
	t.Cleanup(func() { coopExecProcess = oldExec })
	// The first directory sync is the mailbox creation inside the opened
	// root: swap a queue with that mailbox in at the root path there.
	swapped := false
	fsq.SetPackageSyncDirFaultForTest(func(string) error {
		if swapped {
			return nil
		}
		swapped = true
		if err := os.Rename(root, root+".selected"); err != nil {
			return err
		}
		return fsq.EnsureAgentDirs(root, "reviewer")
	})
	t.Cleanup(func() { fsq.SetPackageSyncDirFaultForTest(nil) })

	err := runCoopExec([]string{"--root", root, "--me", "reviewer", "--no-wake", "--named=false", "-y", "sh"})
	if !errors.Is(err, sentinel) || !swapped {
		t.Fatalf("coop exec: %v (swapped %v), want exec sentinel after the swap", err, swapped)
	}
	if _, err := os.Lstat(filepath.Join(root, "agents", "reviewer", "identity.json")); !os.IsNotExist(err) {
		t.Fatalf("identity.json in the replacement root: %v", err)
	}
}
