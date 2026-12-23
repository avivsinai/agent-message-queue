package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/codex"
	"github.com/avivsinai/agent-message-queue/internal/writerlock"
)

type codexRecoveryProof struct {
	record         launch.ConversationRecord
	conversationID string
	home           string
	cwd            string
	lock           string
}

func canonicalCodexRecoveryPath(path string) (string, error) {
	if path == "" || !filepath.IsAbs(path) {
		return "", errors.New("path is not absolute")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	return filepath.Abs(resolved)
}

// codexRecoveryHome resolves the provider home from the environment AMQ runs
// in ($CODEX_HOME or $HOME/.codex), matching where the Codex identity record
// was published. The committed execution environment (ticket.TargetEnv) never
// carries HOME or CODEX_HOME for Codex: the adapter admits only a fixed safe
// set. The identity record written at notify time is the authority; the proof
// requires its recorded home to equal this path. Note the respawned Codex
// takes the environment of the tmux pane, not of `amq launch`; the rollout
// proof after respawn catches any mismatch.
func codexRecoveryHome() (string, error) {
	home, err := harness.UserCodexHome()
	if err != nil {
		return "", err
	}
	return canonicalCodexRecoveryPath(home)
}

// refuseNodeLaunchedCodex refuses the dispatch of an embedded Codex recovery
// when the PLANNED replacement program is a Node script. We cannot know before
// the start whether a codex.js keeps its PID, so AMQ cannot prove before the
// start that the reopened process is Codex; the refusal stays for every Node
// launcher. A shell wrapper that ends in exec keeps the PID and still works.
// The closed seat's own launcher is irrelevant: only the program about to
// start is judged. Runs in recoverSeat via CheckReplacementExecutable.
func refuseNodeLaunchedCodex(provider, handle string, plannedArgv []string) error {
	if provider != launch.CodexProvider || len(plannedArgv) == 0 {
		return nil
	}
	path := plannedArgv[0]
	if path == "" {
		return nil
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	first, err := bufio.NewReader(f).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return nil
	}
	if !strings.HasPrefix(first, "#!") {
		return nil
	}
	interpreter := strings.Fields(strings.TrimSpace(strings.TrimPrefix(first, "#!")))
	if len(interpreter) == 0 {
		return nil
	}
	program := codexShebangProgram(interpreter)
	if program == "node" {
		return fmt.Errorf("seat %s starts Codex through a Node launcher, so AMQ cannot prove before the start that the reopened process is Codex; install the native Codex binary and make sure it is first on PATH, then launch again", handle)
	}
	return nil
}

// codexShebangProgram resolves the interpreter named directly or through env.
// env -S splits its next word as a command line; env -u consumes the following
// variable name. Skip those operands and NAME=value assignments so they cannot
// hide Node or be mistaken for it.
func codexShebangProgram(interpreter []string) string {
	if len(interpreter) == 0 {
		return ""
	}
	if filepath.Base(interpreter[0]) != "env" {
		return filepath.Base(interpreter[0])
	}
	words := interpreter[1:]
	for len(words) > 0 {
		word := words[0]
		words = words[1:]
		switch {
		case word == "-S" || word == "--split-string":
			if len(words) == 0 {
				return ""
			}
			words = append(strings.Fields(words[0]), words[1:]...)
		case strings.HasPrefix(word, "--split-string="):
			words = append(strings.Fields(strings.TrimPrefix(word, "--split-string=")), words...)
		case word == "-u" || word == "--unset" || word == "-C" || word == "--chdir" || word == "-P" || word == "--path":
			if len(words) == 0 {
				return ""
			}
			words = words[1:]
		case strings.HasPrefix(word, "-S"):
			words = append(strings.Fields(strings.TrimPrefix(word, "-S")), words...)
		case strings.HasPrefix(word, "-P") || strings.HasPrefix(word, "-C"):
			continue
		case strings.HasPrefix(word, "-") || strings.Contains(word, "="):
			continue
		default:
			return filepath.Base(word)
		}
	}
	return ""
}

func loadCodexRecoveryProof(ticket launch.ExecutionTicket, closed bool) (codexRecoveryProof, error) {
	var proof codexRecoveryProof
	if ticket.Provider != launch.CodexProvider || ticket.Mode != launch.AdapterModeCapture || ticket.PreSpawnAcquire || ticket.Wrapper != nil {
		return proof, errors.New("execution is not an embedded Codex capture")
	}
	identity, err := fsq.SnapshotDeliveryRoot(ticket.SessionRoot)
	if err != nil {
		return proof, err
	}
	root, err := fsq.OpenDeliveryRoot(ticket.SessionRoot, identity)
	if err != nil {
		return proof, err
	}
	defer func() { _ = root.Close() }()
	liveRootID, err := fsq.StableTreeIdentity(ticket.SessionRoot)
	if err != nil || ticket.SessionIdentity != "" && !fsq.SamePersistedTreeIdentity(ticket.SessionIdentity, liveRootID) {
		return proof, errors.New("session root identity changed")
	}
	record, err := launch.LoadConversation(root, ticket.Handle)
	if err != nil || record.State != launch.CaptureReady || record.Handle != ticket.Handle || record.Identity.Provider != launch.CodexProvider {
		return proof, errors.New("saved Codex conversation does not match the ticket")
	}
	// A fresh closed seat must be the same launch generation as its saved
	// record. A resumed seat keeps the original record's launch nonce while the
	// ticket carries a new one, so the generation check applies only to a fresh
	// ticket; a resume binds by exact conversation id and identity record below.
	if closed && ticket.ConversationID == "" && record.LaunchNonce != ticket.LaunchNonce {
		return proof, errors.New("saved Codex conversation is from another launch generation")
	}
	capture, err := launch.ReadConversationCapture(root, record)
	if err != nil || capture.Source != launch.CodexNotifyV1 {
		return proof, errors.New("saved Codex conversation lacks embedded notify evidence")
	}
	conversationID := ticket.ConversationID
	if conversationID == "" {
		conversationID = record.Identity.ID
		if record.LaunchNonce != ticket.LaunchNonce {
			return proof, errors.New("fresh Codex ticket and ready capture belong to different launches")
		}
	} else if record.Identity.ID != conversationID {
		return proof, errors.New("saved Codex conversation does not match the ticket")
	}
	home, err := codexRecoveryHome()
	if err != nil {
		return proof, fmt.Errorf("resolve CODEX_HOME: %w", err)
	}
	identityRecord, err := harnessidentity.CodexLookup(conversationID, home)
	if errors.Is(err, harnessidentity.ErrCodexNone) {
		return proof, fmt.Errorf("seat %s has no Codex identity record for this conversation, so it cannot be reopened; the Codex startup and prompt hooks write the record at start or at a prompt, which a closed seat never reaches, so run amq coop install-hooks --harness codex and approve the hook to let later seats reopen, and start this seat fresh with seat replace", ticket.Handle)
	}
	if err != nil {
		// Preserve CodexHomeMismatchError for the launch result: its remedy is
		// selecting the recorded home, never discarding the conversation.
		return proof, fmt.Errorf("codex identity record does not match this seat: %w", err)
	}
	if identityRecord.Me != ticket.Handle || identityRecord.Thread != conversationID || !fsq.SamePersistedTreeIdentity(identityRecord.RootID, liveRootID) {
		return proof, errors.New("codex identity record does not match this seat")
	}
	cwd, err := canonicalCodexRecoveryPath(ticket.Cwd)
	if err != nil {
		return proof, errors.New("resolve ticket working directory")
	}
	cwdIdentity, err := fsq.StableTreeIdentity(cwd)
	if err != nil || ticket.CwdIdentity != "" && !fsq.SamePersistedTreeIdentity(ticket.CwdIdentity, cwdIdentity) {
		return proof, errors.New("ticket working directory identity changed")
	}
	// Only the replacement proof checks the ticket's executable: the closed
	// proof runs after the old process is gone, and a Codex upgrade must not
	// block reopening. The new ticket's executable is validated at exec time
	// (PrepareExecution).
	if !closed {
		if err := launch.ValidateProviderExecutable(ticket); err != nil {
			return proof, err
		}
	}
	// Read the ticket's committed argv directly rather than resolving it: the
	// AM_* identity slots fill from the environment of whoever runs `amq
	// launch`, which this proof must not depend on. For a resume, argv[1] is
	// "resume" and exactly one conversation-id slot carries the saved id; for a
	// fresh ticket neither is present.
	argv := ticket.TargetArgv
	if len(argv) == 0 {
		return proof, errors.New("codex argv does not match the ticket")
	}
	conversationSlots := 0
	for _, dynamic := range ticket.DynamicArgv {
		if dynamic.Kind == launch.DynamicArgConversationID && dynamic.Index >= 0 && dynamic.Index < len(argv) && argv[dynamic.Index] == conversationID {
			conversationSlots++
		}
	}
	if ticket.ConversationID == "" {
		if len(argv) > 1 && argv[1] == "resume" || conversationSlots != 0 {
			return proof, errors.New("fresh Codex ticket unexpectedly contains resume argv")
		}
	} else if len(argv) < 2 || argv[1] != "resume" || conversationSlots != 1 {
		return proof, errors.New("codex resume argv does not name the saved conversation exactly once")
	}
	proof = codexRecoveryProof{record: record, conversationID: conversationID, home: home, cwd: cwd, lock: codexWriterLockPath(home, conversationID)}
	return proof, nil
}

func matchCodexRollout(proof codexRecoveryProof, path string) error {
	if path == "" || codex.SessionsDir(path) == "" {
		return errors.New("codex rollout is missing")
	}
	home, err := canonicalCodexRecoveryPath(filepath.Dir(codex.SessionsDir(path)))
	if err != nil || home != proof.home {
		return errors.New("codex rollout uses another CODEX_HOME")
	}
	metadata, ok := codex.RolloutMetadata(path)
	if !ok || metadata.MetaSource != "cli" || metadata.ThreadSource != "user" || metadata.HistoryMode != "paginated" {
		return errors.New("codex rollout is not a top-level user conversation")
	}
	if !strings.EqualFold(metadata.SessionID, proof.conversationID) {
		return errors.New("codex rollout names another conversation")
	}
	cwd, err := canonicalCodexRecoveryPath(metadata.Cwd)
	if err != nil || cwd != proof.cwd {
		return errors.New("codex rollout uses another working directory")
	}
	return nil
}

func proveCodexExited(ticket launch.ExecutionTicket) error {
	proof, err := loadCodexRecoveryProof(ticket, true)
	if err != nil {
		return err
	}
	if err := matchCodexRollout(proof, codex.Rollout(proof.home, proof.conversationID)); err != nil {
		return err
	}
	held, err := writerlock.Held(context.Background(), proof.lock)
	if err != nil {
		return fmt.Errorf("inspect Codex writer lock: %w", err)
	}
	if held {
		return errors.New("another Codex process holds this conversation")
	}
	return nil
}

func proveCodexReplacement(ticket launch.ExecutionTicket) (string, error) {
	proof, err := loadCodexRecoveryProof(ticket, false)
	if err != nil {
		return "", err
	}
	attempt := ticket.RecoveryAttempt
	if attempt == nil || attempt.PreviousGeneration == "" || attempt.PreviousGeneration == ticket.LaunchNonce || ticket.ProviderProcess == nil {
		return "", errors.New("codex replacement lacks its launch generation and provider process")
	}
	if attempt.PriorConversation != nil && !reflect.DeepEqual(*attempt.PriorConversation, proof.record) {
		return "", errors.New("codex replacement changed the saved conversation")
	}
	if attempt.PriorTicket != nil && attempt.PriorTicket.LaunchNonce != attempt.PreviousGeneration {
		return "", errors.New("codex replacement generation does not match its attempt")
	}
	rollout, err := codex.HolderRolloutAndLock(*ticket.ProviderProcess, proof.lock)
	if err != nil {
		return "", err
	}
	if err := matchCodexRollout(proof, rollout); err != nil {
		return "", err
	}
	return proof.conversationID, nil
}
