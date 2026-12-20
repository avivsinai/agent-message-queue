package cli

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/codexidentity"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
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

func newCodexRecoveryFixture(t *testing.T) (launch.ExecutionTicket, launch.ExecutionTicket, string, string, launch.ConversationRecord) {
	t.Helper()
	session, root, _ := seedCodexNotifyCLI(t, "0.179.0")
	homeInput := filepath.Join(t.TempDir(), "home", ".codex")
	if err := os.MkdirAll(homeInput, 0o700); err != nil {
		t.Fatal(err)
	}
	home, err := filepath.EvalSymlinks(homeInput)
	if err != nil {
		t.Fatal(err)
	}
	base, err := launch.LoadExecutionTicket(root, "codex")
	if err != nil {
		t.Fatal(err)
	}
	cwd, err := filepath.EvalSymlinks(base.Cwd)
	if err != nil {
		t.Fatal(err)
	}
	rollout := writeCodexRecoveryRollouts(t, home, cwd)
	if _, err := launch.RecordCodexNotify(root, "codex", base.AMQExecutable, home, []byte(fmt.Sprintf(`{"type":"agent-turn-complete","thread-id":%q,"turn-id":"turn-1","cwd":%q,"input-messages":["reply with ok"],"last-assistant-message":"ok"}`, codexRecoveryThread, cwd))); err != nil {
		t.Fatal(err)
	}
	rootID, err := fsq.StableTreeIdentity(session)
	if err != nil {
		t.Fatal(err)
	}
	if err := codexidentity.Publish(codexidentity.Record{Thread: codexRecoveryThread, CodexHome: home, Root: session, BaseRoot: session, Me: "codex", RootID: rootID, BaseRootID: rootID}); err != nil {
		t.Fatal(err)
	}
	makeTicket := func(nonce string) launch.ExecutionTicket {
		argv := append([]string{base.ProviderExecutable, "resume"}, base.TargetArgv[1:]...)
		argv = append(argv, codexRecoveryThread)
		ticket, err := launch.NewExecutionTicket(launch.ExecutionTicketRequest{
			Handle: "codex", LaunchNonce: nonce, Mode: launch.AdapterModeCapture, Provider: launch.CodexProvider,
			ProviderVersion: "0.179.0", ConversationID: codexRecoveryThread, Backend: base.Backend, Profile: base.Profile,
			ProjectRoot: base.ProjectRoot, SessionRoot: session, Cwd: cwd,
			ProviderExecutable: base.ProviderExecutable, AMQExecutable: base.AMQExecutable,
			TargetArgv:  argv,
			DynamicArgv: []launch.DynamicArg{{Index: len(argv) - 1, Kind: launch.DynamicArgConversationID}},
			TargetEnv:   map[string]string{"HOME": filepath.Dir(home), "CODEX_HOME": home}, State: launch.ExecutionAcknowledged, Reason: "acknowledged",
		})
		if err != nil {
			t.Fatal(err)
		}
		ticket.RecoverExitedSeat = true
		ticket.SessionIdentity, ticket.CwdIdentity = rootID, mustStableTreeIdentity(t, cwd)
		return ticket
	}
	closed := makeTicket("78787878-7878-4787-8787-787878787878")
	replacement := makeTicket("79797979-7979-4797-9797-797979797979")
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	replacement.RecoveryAttempt = &launch.TmuxSeatAttempt{PreviousGeneration: closed.LaunchNonce,
		Previous: launch.TmuxSeatProcess{Session: "$1", Window: "@1", Pane: "%1", LayoutNonce: closed.LaunchNonce, Server: holder, PaneProcess: holder, Exec: holder},
		ExitedAt: "1", Authority: "sha256:" + strings.Repeat("a", 64), Neighbors: map[string]string{}}
	record, err := launch.LoadConversation(root, "codex")
	if err != nil {
		t.Fatal(err)
	}
	return closed, replacement, home, rollout, record
}

func codexRecoveryTicketWithEnv(t *testing.T, ticket launch.ExecutionTicket, env map[string]string) launch.ExecutionTicket {
	t.Helper()
	updated, err := launch.NewExecutionTicket(launch.ExecutionTicketRequest{
		Handle: ticket.Handle, LaunchNonce: ticket.LaunchNonce, Mode: ticket.Mode, Provider: ticket.Provider,
		ProviderVersion: ticket.ProviderVersion, ConversationID: ticket.ConversationID, Backend: ticket.Backend, Profile: ticket.Profile,
		ProjectRoot: ticket.ProjectRoot, SessionRoot: ticket.SessionRoot, Cwd: ticket.Cwd,
		ProviderExecutable: ticket.ProviderExecutable, AMQExecutable: ticket.AMQExecutable,
		TargetArgv: ticket.TargetArgv, DynamicArgv: ticket.DynamicArgv, TargetEnv: env, State: ticket.State, Reason: ticket.Reason,
	})
	if err != nil {
		t.Fatal(err)
	}
	updated.RecoverExitedSeat = ticket.RecoverExitedSeat
	updated.SessionIdentity, updated.CwdIdentity = ticket.SessionIdentity, ticket.CwdIdentity
	return updated
}

func mustStableTreeIdentity(t *testing.T, path string) string {
	t.Helper()
	identity, err := fsq.StableTreeIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	return identity
}

// Review finding: The managed Codex recovery design requires the same UUID for fresh and resumed closed seats and for the live replacement.
func TestCodexEmbeddedRecoveryProof(t *testing.T) {
	closed, replacement, home, rolloutPath, record := newCodexRecoveryFixture(t)
	fresh := closed
	fresh.ConversationID = ""
	fresh.LaunchNonce = record.LaunchNonce
	fresh.TargetArgv = append([]string{closed.TargetArgv[0]}, closed.TargetArgv[2:len(closed.TargetArgv)-1]...)
	fresh.DynamicArgv = nil
	if err := proveCodexExited(fresh); err != nil {
		t.Fatalf("fresh closed-seat proof: %v", err)
	}
	t.Setenv("CODEX_HOME", t.TempDir())
	defaultEnv := maps.Clone(closed.TargetEnv)
	delete(defaultEnv, "CODEX_HOME")
	defaultHome := codexRecoveryTicketWithEnv(t, closed, defaultEnv)
	if err := proveCodexExited(defaultHome); err != nil {
		t.Fatalf("default CODEX_HOME proof: %v", err)
	}
	if err := proveCodexExited(closed); err != nil {
		t.Fatalf("closed-seat proof: %v", err)
	}
	rollout, err := os.Open(rolloutPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rollout.Close() }()
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	replacement.ProviderProcess = &holder
	if _, err := proveCodexReplacement(replacement); err == nil {
		t.Fatal("old ready record proved a replacement without its writer lock")
	}
	lockPath := codexWriterLockPath(home, codexRecoveryThread)
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := amqlock.WithExclusiveFileLock(lockPath, func() error {
		if err := proveCodexExited(closed); err == nil {
			t.Fatal("closed-seat proof accepted another live writer")
		}
		confirmed, err := proveCodexReplacement(replacement)
		if err != nil || confirmed != codexRecoveryThread {
			return fmt.Errorf("replacement proof = %q, %v", confirmed, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Review finding: The managed Codex recovery design requires changed homes, working directories, generations, and execution shapes to fail closed.
func TestCodexRecoveryRefusesChangedProof(t *testing.T) {
	closed, replacement, _, rolloutPath, _ := newCodexRecoveryFixture(t)
	rollout, err := os.Open(rolloutPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rollout.Close() }()
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	replacement.ProviderProcess = &holder
	t.Run("old record is not replacement proof", func(t *testing.T) {
		if _, err := proveCodexReplacement(replacement); err == nil {
			t.Fatal("old ready record replaced launch and process proof")
		}
	})
	t.Run("wrong home", func(t *testing.T) {
		env := maps.Clone(closed.TargetEnv)
		env["CODEX_HOME"] = t.TempDir()
		changed := codexRecoveryTicketWithEnv(t, closed, env)
		if err := proveCodexExited(changed); err == nil {
			t.Fatal("changed CODEX_HOME passed")
		}
	})
	t.Run("wrong cwd", func(t *testing.T) {
		changed := closed
		changed.Cwd = t.TempDir()
		changed.CwdIdentity = mustStableTreeIdentity(t, changed.Cwd)
		if err := proveCodexExited(changed); err == nil {
			t.Fatal("rollout from another working directory passed")
		}
	})
	t.Run("daemon shape", func(t *testing.T) {
		changed := closed
		changed.PreSpawnAcquire = true
		if err := proveCodexExited(changed); err == nil {
			t.Fatal("daemon capture passed embedded proof")
		}
	})
	t.Run("wrapped shape", func(t *testing.T) {
		changed := closed
		changed.Wrapper = &launch.Wrapper{}
		if err := proveCodexExited(changed); err == nil {
			t.Fatal("wrapped capture passed embedded proof")
		}
	})
	t.Run("generation", func(t *testing.T) {
		changed := replacement
		changed.RecoveryAttempt.PreviousGeneration = changed.LaunchNonce
		if _, err := proveCodexReplacement(changed); err == nil {
			t.Fatal("matching old and new generations passed")
		}
	})
}

// Review finding: The managed Codex recovery design makes two open user rollouts ambiguous, so they must not prove a replacement.
func TestCodexRecoveryRejectsDuplicateOpenRollouts(t *testing.T) {
	_, replacement, home, latest, _ := newCodexRecoveryFixture(t)
	paths, err := filepath.Glob(filepath.Join(filepath.Dir(latest), "rollout-*.jsonl"))
	if err != nil || len(paths) != 2 {
		t.Fatalf("rollout fixtures = %v, %v", paths, err)
	}
	for _, path := range paths {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
	}
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	replacement.ProviderProcess = &holder
	lockPath := codexWriterLockPath(home, codexRecoveryThread)
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := amqlock.WithExclusiveFileLock(lockPath, func() error {
		if _, err := proveCodexReplacement(replacement); err == nil {
			t.Fatal("two open top-level rollouts proved a replacement")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
