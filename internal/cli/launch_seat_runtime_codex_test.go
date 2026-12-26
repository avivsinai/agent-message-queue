package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	amqlock "github.com/avivsinai/agent-message-queue/internal/lock"
)

const codexRecoveryThread = "019c5a10-75d8-7eef-8db7-5ee77f70eabc"

func writeCodexRecoveryRollouts(t *testing.T, home, cwd string) string {
	t.Helper()
	millis, err := strconv.ParseInt(strings.ReplaceAll(codexRecoveryThread[:13], "-", ""), 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	created := time.UnixMilli(millis).Local()
	dir := filepath.Join(home, "sessions", created.Format("2006/01/02"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, version string) string {
		meta := fmt.Sprintf(`{"timestamp":"2026-10-22T16:00:45.166Z","ordinal":0,"type":"session_meta","payload":{"session_id":%q,"id":%q,"cwd":%q,"originator":"codex-tui","cli_version":%q,"source":"cli","thread_source":"user","history_mode":"paginated"}}`+"\n", codexRecoveryThread, codexRecoveryThread, cwd, version)
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(meta), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	write("rollout-"+created.Format("2006-01-02T15-04-05")+"-"+codexRecoveryThread+".jsonl", "0.163.0")
	return write("rollout-"+created.Add(time.Second).Format("2006-01-02T15-04-05")+"-"+codexRecoveryThread+"_019c5a10-75d8-7eef-8db7-ffffffffffff.jsonl", "0.179.0")
}

type codexRecoverySeed struct {
	nonce, conversationID string
	home                  string
	rolloutCwd            string
	defaultHome           bool
	providerSymlink       bool
	// homeSymlink, when set, publishes the identity record with this unresolved
	// symlink path and points CODEX_HOME at it, while the real files live in
	// home. The proof must canonicalize both sides and still find the record.
	homeSymlink string
}

func newCodexRecoveryHome(t *testing.T) string {
	t.Helper()
	home := filepath.Join(t.TempDir(), "home", ".codex")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func newCodexRecoveryTicket(t *testing.T, seed codexRecoverySeed) (launch.ExecutionTicket, launch.ConversationRecord, string) {
	t.Helper()
	session, root, _ := seedCodexNotifyCLIWithOptions(t, "0.179.0", codexNotifySeedOptions{
		nonce: seed.nonce, conversationID: seed.conversationID, providerSymlink: seed.providerSymlink,
	})
	ticket, err := launch.LoadExecutionTicket(root, "codex")
	if err != nil {
		t.Fatal(err)
	}
	// The provider home reaches the proof through the process environment, as
	// production's spawn inherits it. Mirror that here instead of TargetEnv.
	if seed.defaultHome {
		t.Setenv("CODEX_HOME", "")
		t.Setenv("HOME", filepath.Dir(seed.home))
	} else if seed.homeSymlink != "" {
		t.Setenv("CODEX_HOME", seed.homeSymlink)
	} else {
		t.Setenv("CODEX_HOME", seed.home)
	}
	if ticket.State != launch.ExecutionSpawnAttempted || ticket.ProviderProcess == nil {
		t.Fatalf("PrepareExecution did not persist the real embedded state: state=%s provider=%+v", ticket.State, ticket.ProviderProcess)
	}
	rolloutCwd := seed.rolloutCwd
	if rolloutCwd == "" {
		rolloutCwd = ticket.Cwd
	}
	rollout := writeCodexRecoveryRollouts(t, seed.home, rolloutCwd)
	if _, err := launch.RecordCodexNotify(root, "codex", ticket.AMQExecutable, seed.home, []byte(fmt.Sprintf(`{"type":"agent-turn-complete","thread-id":%q,"turn-id":"turn-1","cwd":%q,"input-messages":["reply with ok"],"last-assistant-message":"ok"}`, codexRecoveryThread, ticket.Cwd))); err != nil {
		t.Fatal(err)
	}
	rootID, err := fsq.StableTreeIdentity(session)
	if err != nil {
		t.Fatal(err)
	}
	recordHome := seed.home
	if seed.homeSymlink != "" {
		recordHome = seed.homeSymlink
	}
	if err := harnessidentity.CodexPublish(harnessidentity.CodexRecord{Thread: codexRecoveryThread, CodexHome: recordHome, Root: session, BaseRoot: session, Me: "codex", RootID: rootID, BaseRootID: rootID}); err != nil {
		t.Fatal(err)
	}
	ticket.RecoverExitedSeat = true
	ticket.SessionIdentity = rootID
	ticket.CwdIdentity = mustStableTreeIdentity(t, ticket.Cwd)
	record, err := launch.LoadConversation(root, "codex")
	if err != nil {
		t.Fatal(err)
	}
	return ticket, record, rollout
}

func codexRecoveryAttempt(ticket launch.ExecutionTicket, previous string) launch.ExecutionTicket {
	holder := *ticket.ProviderProcess
	ticket.RecoveryAttempt = &launch.TmuxSeatAttempt{PreviousGeneration: previous,
		Previous: launch.TmuxSeatProcess{Session: "$1", Window: "@1", Pane: "%1", LayoutNonce: previous, Server: holder, PaneProcess: holder, Exec: holder},
		ExitedAt: "1", Authority: "sha256:" + strings.Repeat("a", 64), Neighbors: map[string]string{}}
	return ticket
}

func mustStableTreeIdentity(t *testing.T, path string) string {
	t.Helper()
	identity, err := fsq.StableTreeIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	return identity
}

func openCodexRecoveryRollout(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func holdCodexRecoveryLock(t *testing.T, home string, check func() error) {
	t.Helper()
	lockPath := codexWriterLockPath(home, codexRecoveryThread)
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := amqlock.WithExclusiveFileLock(lockPath, check); err != nil {
		t.Fatal(err)
	}
}

// Review finding: Real embedded Codex execution stays spawn_attempted; closed and replacement proof must use the process PrepareExecution recorded.
func TestCodexEmbeddedRecoveryProof(t *testing.T) {
	home := newCodexRecoveryHome(t)
	closed, _, _ := newCodexRecoveryTicket(t, codexRecoverySeed{nonce: "78787878-7878-4787-8787-787878787878", home: home, providerSymlink: true})
	if err := proveCodexExited(closed); err != nil {
		t.Fatalf("fresh closed-seat proof: %v", err)
	}
	// While another writer holds the lock, the same good closed proof must
	// refuse. Run this directly after the passing proof above, before any other
	// subtest rewrites the home, so the refusal is caused by the held lock.
	holdCodexRecoveryLock(t, home, func() error {
		if err := proveCodexExited(closed); err == nil {
			t.Fatal("closed-seat proof accepted another live writer")
		}
		return nil
	})
	// The default-home case reads $HOME/.codex with CODEX_HOME unset. Set the
	// environment immediately before the proof call, since it is process-global.
	defaultClosed, _, _ := newCodexRecoveryTicket(t, codexRecoverySeed{nonce: "78787878-7878-4787-8787-787878787878", home: home, defaultHome: true})
	t.Setenv("CODEX_HOME", "")
	t.Setenv("HOME", filepath.Dir(home))
	if err := proveCodexExited(defaultClosed); err != nil {
		t.Fatalf("default CODEX_HOME proof: %v", err)
	}
	t.Setenv("CODEX_HOME", home)

	replacementHome := newCodexRecoveryHome(t)
	replacement, _, rolloutPath := newCodexRecoveryTicket(t, codexRecoverySeed{
		nonce: "79797979-7979-4797-9797-797979797979", conversationID: codexRecoveryThread, home: replacementHome,
	})
	t.Setenv("CODEX_HOME", replacementHome)
	if err := proveCodexExited(replacement); err != nil {
		t.Fatalf("resumed closed-seat proof: %v", err)
	}
	replacement = codexRecoveryAttempt(replacement, "78787878-7878-4787-8787-787878787878")
	openCodexRecoveryRollout(t, rolloutPath)
	if _, err := proveCodexReplacement(replacement); err == nil {
		t.Fatal("old ready record proved a replacement without its writer lock")
	}
	holdCodexRecoveryLock(t, replacementHome, func() error {
		confirmed, err := proveCodexReplacement(replacement)
		if err != nil || confirmed != codexRecoveryThread {
			return fmt.Errorf("replacement proof = %q, %v", confirmed, err)
		}
		return nil
	})

	// ~/.codex can be a symlink. A record written with the unresolved symlink
	// path must still be found: the proof canonicalizes both the environment
	// home and the recorded home before comparing them.
	symlinkTarget := newCodexRecoveryHome(t)
	symlinkHome := filepath.Join(t.TempDir(), "codex-home-link")
	if err := os.Symlink(symlinkTarget, symlinkHome); err != nil {
		t.Fatal(err)
	}
	symlinked, _, _ := newCodexRecoveryTicket(t, codexRecoverySeed{nonce: "78787878-7878-4787-8787-787878787878", home: symlinkTarget, homeSymlink: symlinkHome})
	t.Setenv("CODEX_HOME", symlinkHome)
	if err := proveCodexExited(symlinked); err != nil {
		t.Fatalf("symlinked CODEX_HOME proof: %v", err)
	}

	// A seat that already closed and reopened once must be recoverable again:
	// the next generation resumes the same conversation and the closed proof
	// still binds to the ready identity record.
	secondHome := newCodexRecoveryHome(t)
	second, _, _ := newCodexRecoveryTicket(t, codexRecoverySeed{nonce: "7a7a7a7a-7a7a-47a7-8a7a-7a7a7a7a7a7a", conversationID: codexRecoveryThread, home: secondHome})
	t.Setenv("CODEX_HOME", secondHome)
	if err := proveCodexExited(second); err != nil {
		t.Fatalf("second-reopen closed-seat proof: %v", err)
	}
}

// Hand-built argv never joins the adapter's real resume argv and empty
// TargetEnv to the real proof. This test drives NewCodexAdapter.PlanResume for
// the argv, leaves
// TargetEnv empty as production does, unsets the process AM_* environment,
// and runs the real replacement proof, so the committed-environment oracle
// (not the launcher environment) is what the proof reads.
func TestCodexReplacementProofUsesPlannedArgvAndEmptyTargetEnv(t *testing.T) {
	for _, key := range []string{"AM_ROOT", "AM_BASE_ROOT", "AM_SESSION", "AM_ME", "AM_HANDLE", "AM_SESSION_ROOT", "AM_PROJECT_ROOT", "CODEX_HOME"} {
		t.Setenv(key, "")
	}
	replacementHome := newCodexRecoveryHome(t)
	t.Setenv("CODEX_HOME", replacementHome)
	ticket, _, rolloutPath := newCodexRecoveryTicket(t, codexRecoverySeed{
		nonce: "79797979-7979-4797-9797-797979797979", conversationID: codexRecoveryThread, home: replacementHome,
	})
	openCodexRecoveryRollout(t, rolloutPath)
	plan, err := launch.NewCodexAdapter(ticket.ProviderExecutable).PlanResume(launch.ResumeRequest{
		PlanRequest: launch.PlanRequest{
			Handle: ticket.Handle, AMQExecutable: ticket.AMQExecutable, SessionRoot: ticket.SessionRoot,
			ProjectRoot: ticket.ProjectRoot, Cwd: ticket.ProjectRoot, LaunchNonce: ticket.LaunchNonce, ResumePolicy: launch.ResumeEnabled,
		},
		Conversation: launch.ConversationIdentity{Provider: launch.CodexProvider, ID: codexRecoveryThread},
	})
	if err != nil {
		t.Fatalf("PlanResume: %v", err)
	}
	// Production's committed Codex environment is empty: the adapter admits
	// only a fixed safe set, so TargetEnv stays nil and the resume argv comes
	// from the plan, never from the launcher terminal's environment.
	ticket.TargetArgv = plan.Argv
	ticket.TargetEnv = nil
	// Use the adapter's own dynamic-argument metadata, not a hand-derived index.
	ticket.DynamicArgv = plan.DynamicArgv
	replacement := codexRecoveryAttempt(ticket, "78787878-7878-4787-8787-787878787878")
	holdCodexRecoveryLock(t, replacementHome, func() error {
		confirmed, err := proveCodexReplacement(replacement)
		if err != nil || confirmed != codexRecoveryThread {
			return fmt.Errorf("replacement proof = %q, %v", confirmed, err)
		}
		return nil
	})
	// The same planned argv and empty environment must also satisfy the closed
	// (exited-seat) proof when no other writer holds the lock.
	if err := proveCodexExited(ticket); err != nil {
		t.Fatalf("closed proof with planned argv and empty env: %v", err)
	}
}

// Review finding: The managed Codex recovery design requires changed homes, working directories, generations, and execution shapes to fail closed.
func TestCodexRecoveryRefusesChangedProof(t *testing.T) {
	t.Run("old record is not replacement proof", func(t *testing.T) {
		home := newCodexRecoveryHome(t)
		replacement, _, rolloutPath := newCodexRecoveryTicket(t, codexRecoverySeed{nonce: "79797979-7979-4797-9797-797979797979", conversationID: codexRecoveryThread, home: home})
		replacement = codexRecoveryAttempt(replacement, "78787878-7878-4787-8787-787878787878")
		openCodexRecoveryRollout(t, rolloutPath)
		if _, err := proveCodexReplacement(replacement); err == nil {
			t.Fatal("old ready record replaced launch and process proof")
		}
	})
	t.Run("wrong home", func(t *testing.T) {
		// The identity record keeps the home it was written with; the process
		// runs with a different CODEX_HOME, so the proof must refuse.
		home := newCodexRecoveryHome(t)
		closed, _, _ := newCodexRecoveryTicket(t, codexRecoverySeed{nonce: "78787878-7878-4787-8787-787878787878", home: home})
		t.Setenv("CODEX_HOME", newCodexRecoveryHome(t))
		closed.Backend, closed.Profile = launch.LauncherTMux, launch.TmuxProfile().Identity()
		closed.RecoverExitedSeat = false
		_, err := checkManagedSeatRuntime(closed, launch.SeatExited, closed.SessionRoot)
		var mismatch *harnessidentity.CodexHomeMismatchError
		if !errors.As(err, &mismatch) || !strings.Contains(err.Error(), "run amq launch with CODEX_HOME="+home) {
			t.Fatalf("changed CODEX_HOME error = %v, want typed mismatch and the recorded-home launch instruction", err)
		}
	})
	t.Run("wrong cwd", func(t *testing.T) {
		closed, _, _ := newCodexRecoveryTicket(t, codexRecoverySeed{nonce: "78787878-7878-4787-8787-787878787878", home: newCodexRecoveryHome(t), rolloutCwd: t.TempDir()})
		if err := proveCodexExited(closed); err == nil {
			t.Fatal("rollout from another working directory passed")
		}
	})
	// Point 6: the closed proof runs after the old process is gone, so an
	// upgraded Codex binary at the same path must not block reopening.
	t.Run("upgraded provider executable still reopens", func(t *testing.T) {
		closed, _, _ := newCodexRecoveryTicket(t, codexRecoverySeed{nonce: "78787878-7878-4787-8787-787878787878", home: newCodexRecoveryHome(t), providerSymlink: true})
		replacement := closed.ProviderExecutable + ".replacement"
		if err := os.WriteFile(replacement, []byte("changed provider"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(replacement, closed.ProviderExecutable); err != nil {
			t.Fatal(err)
		}
		if err := proveCodexExited(closed); err != nil {
			t.Fatalf("upgraded provider blocked the closed reopen: %v", err)
		}
	})
	t.Run("daemon shape", func(t *testing.T) {
		closed, _, _ := newCodexRecoveryTicket(t, codexRecoverySeed{nonce: "78787878-7878-4787-8787-787878787878", home: newCodexRecoveryHome(t)})
		closed.PreSpawnAcquire = true
		if err := proveCodexExited(closed); err == nil {
			t.Fatal("daemon capture passed embedded proof")
		}
	})
	t.Run("wrapped shape", func(t *testing.T) {
		closed, _, _ := newCodexRecoveryTicket(t, codexRecoverySeed{nonce: "78787878-7878-4787-8787-787878787878", home: newCodexRecoveryHome(t)})
		closed.Wrapper = &launch.Wrapper{}
		if err := proveCodexExited(closed); err == nil {
			t.Fatal("wrapped capture passed embedded proof")
		}
	})
	t.Run("generation", func(t *testing.T) {
		home := newCodexRecoveryHome(t)
		replacement, _, rolloutPath := newCodexRecoveryTicket(t, codexRecoverySeed{nonce: "79797979-7979-4797-9797-797979797979", conversationID: codexRecoveryThread, home: home})
		replacement = codexRecoveryAttempt(replacement, replacement.LaunchNonce)
		// Open the rollout and hold the writer lock so the rollout and lock
		// evidence is satisfied; only the matching old/new generation may then
		// cause the refusal, isolating the generation guard.
		openCodexRecoveryRollout(t, rolloutPath)
		holdCodexRecoveryLock(t, home, func() error {
			if _, err := proveCodexReplacement(replacement); err == nil {
				t.Fatal("matching old and new generations passed")
			}
			return nil
		})
	})
	for _, shebang := range []string{
		"#!/usr/bin/env node",
		"#!/usr/bin/env -S node",
		"#!/usr/bin/env -S node --no-warnings",
		"#!/usr/bin/env --split-string node --no-warnings",
		"#!/usr/bin/env --split-string=node --no-warnings",
		"#!/usr/bin/env -Snode --no-warnings",
		"#!/usr/bin/env -P /custom/bin node",
		"#!/usr/bin/env --unset=CODEX_NODE node",
		"#!/usr/bin/env -u CODEX_NODE node",
		"#!/usr/bin/env CODEX_NODE=1 node",
	} {
		t.Run("node planned program refused "+shebang, func(t *testing.T) {
			script := filepath.Join(t.TempDir(), "codex-npm")
			if err := os.WriteFile(script, []byte(shebang+"\nrequire('codex')\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			err := refuseNodeLaunchedCodex(launch.CodexProvider, "codex", []string{script, "resume", codexRecoveryThread})
			if err == nil || !strings.Contains(err.Error(), "Node launcher") {
				t.Fatalf("node planned program error = %v, want a typed Node-launcher refusal", err)
			}
		})
	}
	t.Run("native planned program allowed over node closed ticket", func(t *testing.T) {
		// A closed seat that ran through Node still reopens when the planned
		// replacement is native: only the program about to start is judged.
		err := refuseNodeLaunchedCodex(launch.CodexProvider, "codex", []string{"/usr/local/bin/codex", "resume", codexRecoveryThread})
		if err != nil {
			t.Fatalf("native planned program refused: %v", err)
		}
	})
	t.Run("shell exec wrapper allowed", func(t *testing.T) {
		script := filepath.Join(t.TempDir(), "codex-sh")
		if err := os.WriteFile(script, []byte("#!/bin/sh\nexec codex-real \"$@\"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := refuseNodeLaunchedCodex(launch.CodexProvider, "codex", []string{script, "resume", codexRecoveryThread}); err != nil {
			t.Fatalf("shell exec wrapper refused: %v", err)
		}
	})
}

// Review finding: The managed Codex recovery design makes two open user rollouts ambiguous, so they must not prove a replacement.
func TestCodexRecoveryRejectsDuplicateOpenRollouts(t *testing.T) {
	home := newCodexRecoveryHome(t)
	replacement, _, latest := newCodexRecoveryTicket(t, codexRecoverySeed{nonce: "79797979-7979-4797-9797-797979797979", conversationID: codexRecoveryThread, home: home})
	replacement = codexRecoveryAttempt(replacement, "78787878-7878-4787-8787-787878787878")
	paths, err := filepath.Glob(filepath.Join(filepath.Dir(latest), "rollout-*.jsonl"))
	if err != nil || len(paths) != 2 {
		t.Fatalf("rollout fixtures = %v, %v", paths, err)
	}
	for _, path := range paths {
		openCodexRecoveryRollout(t, path)
	}
	holdCodexRecoveryLock(t, home, func() error {
		if _, err := proveCodexReplacement(replacement); err == nil {
			t.Fatal("two open top-level rollouts proved a replacement")
		}
		return nil
	})
}
