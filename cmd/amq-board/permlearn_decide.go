package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/ownerproof"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type permlearnDigestDocument struct {
	Domain         string
	Item           string
	Option         string
	QuestionID     string
	QuestionDigest string
	Rule           string
	SettingsPath   string
	SettingsVia    string
	IdentityDigest string
	CredentialID   string
}

func openBoardLearningStore(path string) (*permlearn.Store, error) {
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		return nil, err
	}
	root, err := fsq.OpenDeliveryRoot(path, identity)
	if err != nil {
		return nil, err
	}
	return permlearn.StoreFromRoot(root), nil
}

func boardLearningRecord(state board.Snapshot, item string) (board.Message, permlearn.PatternState, *permlearn.Store, error) {
	message, ok := state.MessageForPublicKey(item)
	if !ok || board.PermissionLearningAnswerRefusal(message) == "" {
		return board.Message{}, permlearn.PatternState{}, nil, errors.New("item is not a permission-learning question")
	}
	learningStore, err := openBoardLearningStore(message.Root)
	if err != nil {
		return board.Message{}, permlearn.PatternState{}, nil, err
	}
	record, err := learningStore.ShowDeliveredQuestion(message.ID)
	if err != nil {
		_ = learningStore.Close()
		return board.Message{}, permlearn.PatternState{}, nil, errors.New("permission-learning question is no longer open")
	}
	return message, record, learningStore, nil
}

func boardPermlearnWriteDigest(state board.Snapshot, q board.AnswerRequest, credentialID string) (string, error) {
	return boardPermlearnWriteDigestEnabled(state, q, credentialID, permlearn.BoardAutoAllowConsentEnabled())
}

func boardPermlearnWriteDigestEnabled(state board.Snapshot, q board.AnswerRequest, credentialID string, enabled bool) (string, error) {
	if !enabled {
		return "", errors.New("permission write turns on in a later release; nothing was written")
	}
	_, record, learningStore, err := boardLearningRecord(state, q.Item)
	if err != nil {
		return "", err
	}
	defer func() { _ = learningStore.Close() }()
	if q.Action != board.ActionPermlearnWrite || q.Option != permlearn.WriteDecisionLabel() ||
		!permlearn.ValidAutoAllowRule(record.Question.AutoAllowRule) || record.Question.SettingsIdentity == nil {
		return "", errors.New("permission write consent is unavailable")
	}
	if err := permlearn.VerifyDeliveredAutoAllowQuestion(learningStore.DeliveryRoot(), record); err != nil {
		return "", errors.New("permission-learning consent bytes changed")
	}
	raw, err := json.Marshal(permlearnDigestDocument{Domain: "amq-board/permlearn-write/v1", Item: q.Item, Option: q.Option,
		QuestionID: record.Question.ID, QuestionDigest: record.Question.Digest, Rule: record.Question.AutoAllowRule,
		SettingsPath: record.Question.SettingsPath, SettingsVia: record.Question.SettingsVia,
		IdentityDigest: record.Question.SettingsIdentity.Digest(), CredentialID: credentialID})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:]), nil
}

func submitPermlearnDecision(ctx context.Context, store board.Store, env board.Env, state board.Snapshot, q board.AnswerRequest, versionMatches func(context.Context) bool) board.AnswerResult {
	return submitPermlearnDecisionWithConsent(ctx, store, env, state, q, versionMatches, permlearn.BoardAutoAllowConsentEnabled())
}

func submitPermlearnDecisionWithConsent(ctx context.Context, store board.Store, env board.Env, state board.Snapshot, q board.AnswerRequest, versionMatches func(context.Context) bool, enabled bool) board.AnswerResult {
	refuse := func(reason string) board.AnswerResult { return board.AnswerResult{Reason: reason} }
	message, record, learningStore, err := boardLearningRecord(state, q.Item)
	if err != nil {
		return refuse(err.Error())
	}
	defer func() { _ = learningStore.Close() }()
	if !versionMatches(ctx) {
		return refuse(amqChanged)
	}
	if err := env.Run.(execRunner).amqValidate(ctx); err != nil {
		return refuse(ownerValidationRefusal(ctx, err))
	}
	if err := ownerproof.GuardWrite(message.Root, thread.HumanHandle); err != nil {
		return refuse("Restart the board from the service or an owner terminal")
	}
	if err := q.CheckSignoffDeadline(env.Now()); err != nil {
		result := refuse(err.Error())
		result.MarkOwnerIdentityRefusal()
		return result
	}
	decision := permlearn.Decision{Key: record.Key, At: env.Now().UTC(), Proof: permlearn.OwnerProof{
		Channel: "board", QuestionID: record.Question.ID, QuestionDigest: record.Question.Digest, OptionLabel: q.Option,
	}}
	switch q.Action {
	case board.ActionPermlearnBlock:
		if q.Option != permlearn.LabelBlock && q.Option != permlearn.DenyDecisionLabel() {
			return refuse("answer does not match the current options")
		}
		decision.Kind = permlearn.KindBlock
	case board.ActionPermlearnWrite:
		if !enabled {
			return refuse("permission write turns on in a later release; nothing was written")
		}
		signedDigest, credential := q.SignoffProof()
		if signedDigest == "" || credential == "" {
			return refuse("permission write requires passkey confirmation")
		}
		digest, err := boardPermlearnWriteDigestEnabled(state, q, credential, enabled)
		if err != nil {
			return refuse(err.Error())
		}
		if subtle.ConstantTimeCompare([]byte(digest), []byte(signedDigest)) != 1 {
			return refuse("permission-learning consent changed after passkey confirmation")
		}
		expectedIdentity := record.Question.SettingsIdentity
		if record.Decision != nil && record.Decision.SettingsIdentity != nil {
			expectedIdentity = record.Decision.SettingsIdentity
		}
		identity, err := permlearn.AutoAllowSettingsIdentity(record.Question.SettingsPath)
		if err != nil || identity.Digest() != expectedIdentity.Digest() {
			return refuse("auto-mode settings file identity changed after consent")
		}
		decision.Kind = permlearn.KindWrite
		decision.AutoAllowRule = record.Question.AutoAllowRule
	default:
		return refuse("invalid permission-learning action")
	}
	if err := q.CheckSignoffGuard(ctx); err != nil {
		result := refuse(err.Error())
		result.MarkOwnerIdentityRefusal()
		return result
	}
	if record.Decision != nil {
		existing := *record.Decision
		if existing.Kind != decision.Kind || existing.AutoAllowRule != decision.AutoAllowRule || !reflect.DeepEqual(existing.Proof, decision.Proof) {
			return refuse("permission-learning question was already decided")
		}
	} else if err := learningStore.Record(decision); err != nil {
		return refuse("permission-learning question was already decided")
	}
	applyErr := error(nil)
	if decision.Kind == permlearn.KindWrite {
		applyErr = claude.ApplyLearningAutoAllow(learningStore.DeliveryRoot(), record.Question.ID)
	}
	closeErr := learningStore.CloseQuestion(*record.Question, "The owner answered on the board.")
	result := board.AnswerResult{ID: message.ID, Thread: record.Question.Thread, Recipient: record.Question.From, OK: true}
	if applyErr != nil {
		result.Reason = "Choice remembered. Auto-mode rule was not verified."
	}
	if closeErr != nil {
		result.Indeterminate = true
		result.Reason = "decision recorded; question close was not confirmed"
	}
	return result
}
