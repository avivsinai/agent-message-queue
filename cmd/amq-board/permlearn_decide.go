package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"reflect"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/ownerproof"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type permlearnDigestDocument struct {
	Domain         string
	RootID         string
	Item           string
	Option         string
	QuestionID     string
	QuestionDigest string
	Rule           string
	SettingsPath   string
	SettingsVia    string
	IdentityDigest string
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
		return board.Message{}, permlearn.PatternState{}, nil, board.QuestionClosed("permission-learning question is no longer open")
	}
	return message, record, learningStore, nil
}

func boardPermlearnWriteDigest(state board.Snapshot, q board.AnswerRequest) (string, error) {
	message, record, learningStore, err := boardLearningRecord(state, q.Item)
	if err != nil {
		return "", err
	}
	defer func() { _ = learningStore.Close() }()
	return boardPermlearnWriteDigestForRecord(learningStore, message.Root, record, q)
}

func boardPermlearnWriteDigestForRecord(learningStore *permlearn.Store, root string, record permlearn.PatternState, q board.AnswerRequest) (string, error) {
	if q.Action != board.ActionPermlearnWrite || q.Option != permlearn.WriteDecisionLabel() ||
		!permlearn.ValidAutoAllowWriteRule(record.Question.AutoAllowRule) || record.Question.SettingsIdentity == nil {
		return "", errors.New("permission write consent is unavailable")
	}
	if err := permlearn.VerifyDeliveredAutoAllowQuestion(learningStore.DeliveryRoot(), record); err != nil {
		return "", errors.New("permission-learning consent bytes changed")
	}
	// The rule belongs to the queue in which the question lies, which can
	// differ from the queue that the board serves.
	rootID, err := fsq.StableTreeIdentity(root)
	if err != nil {
		return "", errors.New("permission-learning queue identity is unavailable")
	}
	raw, err := json.Marshal(permlearnDigestDocument{Domain: "amq-board/permlearn-write/v2", RootID: rootID, Item: q.Item, Option: q.Option,
		QuestionID: record.Question.ID, QuestionDigest: record.Question.Digest, Rule: record.Question.AutoAllowRule,
		SettingsPath: record.Question.SettingsPath, SettingsVia: record.Question.SettingsVia,
		IdentityDigest: record.Question.SettingsIdentity.Digest()})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:]), nil
}

// permlearnAlreadyDecided is the result of an answer that the store refused
// because the pattern already has another decision. An answer is recorded, so
// the result is never a plain refusal, which the page shows as "nothing was
// sent" with a second try. showErr is the failure to read that decision.
func permlearnAlreadyDecided(decision *permlearn.Decision, showErr error) board.AnswerResult {
	if showErr != nil || decision == nil {
		return board.AnswerResult{Indeterminate: true, Reason: "an answer is already recorded; the board could not read it"}
	}
	if decision.Kind == permlearn.KindWrite && !decision.Applied {
		// The recorded write is not finished, and only its own answer with a
		// new passkey step finishes it: this answer has no second try.
		reason := "An earlier answer to allow this is recorded and not finished."
		if decision.RuleWritePending || decision.RuleAddIntent || decision.RuleAdded {
			reason += " The rule may already be in settings."
		}
		return board.AnswerResult{Reason: reason + " Choose \"" + permlearn.WriteDecisionLabel() + "\" and confirm it with your passkey.",
			Outcome: board.OutcomeChoiceSaved}
	}
	kind := "unknown"
	if decision.Kind != "" {
		kind = string(decision.Kind)
	}
	return board.RefusedAnswer(board.QuestionClosed(fmt.Sprintf("permission-learning question was already decided: recorded kind %s", kind)))
}

func submitPermlearnDecision(ctx context.Context, store board.Store, env board.Env, state board.Snapshot, q board.AnswerRequest,
	apply func(*fsq.DeliveryRoot, string, ...func() (time.Time, error)) error, versionMatches func(context.Context) bool) board.AnswerResult {
	refuse := func(reason string) board.AnswerResult { return board.AnswerResult{Reason: reason} }
	// saved is the result when the owner's choice is recorded and its rule is
	// not written. retry says that a new passkey step can finish the write.
	saved := func(reason string, retry bool) board.AnswerResult {
		return board.AnswerResult{Reason: reason, Outcome: board.OutcomeChoiceSaved, Retry: retry}
	}
	message, record, learningStore, err := boardLearningRecord(state, q.Item)
	if err != nil {
		// A question that is no longer open carries the outcome "closed".
		return board.RefusedAnswer(err)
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
	decision := permlearn.Decision{Key: record.Key, Proof: permlearn.OwnerProof{
		Channel: "board", QuestionID: record.Question.ID, QuestionDigest: record.Question.Digest, OptionLabel: q.Option,
	}}
	switch q.Action {
	case board.ActionPermlearnBlock:
		if q.Option != permlearn.LabelBlock && q.Option != permlearn.DenyDecisionLabel() {
			return refuse("answer does not match the current options")
		}
		decision.Kind = permlearn.KindBlock
	case board.ActionPermlearnWrite:
		signedDigest, credential := q.SignoffProof()
		if signedDigest == "" || credential == "" {
			return refuse("permission write requires passkey confirmation")
		}
		digest, err := boardPermlearnWriteDigestForRecord(learningStore, message.Root, record, q)
		if err != nil {
			return refuse(err.Error())
		}
		if subtle.ConstantTimeCompare([]byte(digest), []byte(signedDigest)) != 1 {
			return refuse("permission-learning consent changed after passkey confirmation")
		}
		if err := claude.VerifyAutoAllowConsentTarget(record.Question.SettingsPath, record.Question.SettingsVia, record.Question.SettingsIdentity); err != nil {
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
	if decision.Kind == permlearn.KindWrite && record.Decision != nil && record.Decision.AutoAllowForgotten {
		return saved(permlearn.AutoAllowForgottenMessage, false)
	}
	sameDecision := false
	if record.Decision != nil {
		existing := *record.Decision
		// Fresh board proof can finish the same recorded write from any channel.
		// The original channel and proof remain unchanged.
		sameWriteRetry := existing.Kind == permlearn.KindWrite && decision.Kind == permlearn.KindWrite &&
			existing.AutoAllowRule == decision.AutoAllowRule && existing.Proof.QuestionID == decision.Proof.QuestionID &&
			existing.Proof.QuestionDigest == decision.Proof.QuestionDigest
		sameDecision = sameWriteRetry || existing.Kind == decision.Kind && existing.AutoAllowRule == decision.AutoAllowRule && reflect.DeepEqual(existing.Proof, decision.Proof)
	}
	authorize := func() (time.Time, error) {
		now := env.Now()
		if err := q.CheckSignoffDeadline(now); err != nil {
			return time.Time{}, err
		}
		return now, nil
	}
	commitNow, err := authorize()
	if err != nil {
		result := refuse(err.Error())
		result.MarkOwnerIdentityRefusal()
		return result
	}
	decision.At = commitNow.UTC()
	if !sameDecision {
		if err := learningStore.Record(decision, authorize); err != nil {
			if errors.Is(err, board.ErrSignoffDeadline) {
				result := refuse(err.Error())
				result.MarkOwnerIdentityRefusal()
				return result
			}
			// The decision file is in place and its directory sync failed: the
			// choice may be recorded, so the result is not a refusal.
			var committed *fsq.CommittedDurabilityError
			if errors.As(err, &committed) {
				log.Printf("amq-board: permission decision %s: %v", record.Question.ID, err)
				return board.AnswerResult{Indeterminate: true, Reason: "the choice was written; the board could not confirm that it is stored"}
			}
			if !errors.Is(err, permlearn.ErrDecisionExists) {
				return refuse(err.Error())
			}
			current, showErr := learningStore.Show(record.Key)
			if showErr != nil {
				log.Printf("amq-board: permission decision %s: read the recorded decision: %v", record.Question.ID, showErr)
			}
			return permlearnAlreadyDecided(current.Decision, showErr)
		}
	}
	if decision.Kind == permlearn.KindWrite {
		if err := apply(learningStore.DeliveryRoot(), record.Question.ID, authorize); err != nil {
			log.Printf("amq-board: permission write %s: apply auto-mode rule: %v", record.Question.ID, err)
			if errors.Is(err, board.ErrSignoffDeadline) {
				result := refuse(err.Error())
				current, showErr := learningStore.Show(record.Key)
				switch {
				case showErr != nil:
					result.Indeterminate = true
					result.Reason = "passkey challenge expired; auto-mode settings outcome could not be confirmed"
				case current.Decision != nil && (current.Decision.RuleWritePending || current.Decision.RuleAdded || current.Decision.Applied):
					result.Indeterminate = true
					result.Reason = "passkey challenge expired after auto-mode write intent; settings may already contain the rule. Retry with a fresh board passkey."
				default:
					// The choice is recorded and no write began: a new passkey
					// step finishes it.
					result = saved(err.Error(), true)
				}
				result.MarkOwnerIdentityRefusal()
				return result
			}
			if errors.Is(err, permlearn.ErrAutoAllowForgotten) {
				return saved(permlearn.AutoAllowForgottenMessage, false)
			}
			return saved("Choice remembered. Auto-mode rule was not verified. Fix settings and retry with the board passkey, or choose Keep blocked.", true)
		}
	}
	closeErr := learningStore.CloseQuestion(*record.Question, "The owner answered on the board.", authorize)
	result := board.AnswerResult{ID: message.ID, Thread: record.Question.Thread, Recipient: record.Question.From, OK: true}
	if closeErr != nil {
		result.Indeterminate = true
		result.Reason = "decision recorded; question close was not confirmed"
	}
	return result
}
