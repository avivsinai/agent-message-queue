package cli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/codexidentity"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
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

func codexRecoveryHome(ticket launch.ExecutionTicket) (string, error) {
	home := ticket.TargetEnv["CODEX_HOME"]
	if home == "" {
		home = filepath.Join(ticket.TargetEnv["HOME"], ".codex")
	}
	return canonicalCodexRecoveryPath(home)
}

func codexRecoveryEnvironment(ticket launch.ExecutionTicket) []string {
	env := make([]string, 0, len(ticket.TargetEnv))
	for key, value := range ticket.TargetEnv {
		env = append(env, key+"="+value)
	}
	sort.Strings(env)
	return env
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
	if closed && record.LaunchNonce != ticket.LaunchNonce {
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
	home, err := codexRecoveryHome(ticket)
	if err != nil {
		return proof, fmt.Errorf("resolve declared CODEX_HOME: %w", err)
	}
	identityRecord, err := codexidentity.Lookup(conversationID, home)
	if err != nil || identityRecord.Me != ticket.Handle || identityRecord.Thread != conversationID || !fsq.SamePersistedTreeIdentity(identityRecord.RootID, liveRootID) {
		return proof, errors.New("codex identity record does not match this seat")
	}
	recordedHome, err := canonicalCodexRecoveryPath(identityRecord.CodexHome)
	if err != nil || recordedHome != home {
		return proof, errors.New("codex identity record uses another CODEX_HOME")
	}
	cwd, err := canonicalCodexRecoveryPath(ticket.Cwd)
	if err != nil {
		return proof, errors.New("resolve ticket working directory")
	}
	cwdIdentity, err := fsq.StableTreeIdentity(cwd)
	if err != nil || ticket.CwdIdentity != "" && !fsq.SamePersistedTreeIdentity(ticket.CwdIdentity, cwdIdentity) {
		return proof, errors.New("ticket working directory identity changed")
	}
	argv, err := launch.ResolveExecutionArgv(ticket, codexRecoveryEnvironment(ticket))
	if err != nil {
		return proof, fmt.Errorf("resolve Codex resume argv: %w", err)
	}
	if len(argv) == 0 {
		return proof, errors.New("codex argv does not match the ticket")
	}
	provider, providerErr := launch.ManagedProvider(argv[0])
	argvExecutable, err := canonicalCodexRecoveryPath(argv[0])
	providerExecutable, err2 := canonicalCodexRecoveryPath(ticket.ProviderExecutable)
	// Argv keeps the selected symlink. A package upgrade that removes or
	// changes its canonical target refuses recovery and needs explicit relaunch.
	if providerErr != nil || provider != launch.CodexProvider || err != nil || err2 != nil || argvExecutable != providerExecutable {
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
