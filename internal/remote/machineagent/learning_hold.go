package machineagent

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzop"
)

const (
	learningWriteHold       = 15 * time.Second
	learningWriteGrace      = 5 * time.Second
	learningDenyArmLifetime = time.Minute
	learningWriteHoldText   = "Writing in 15 s; reply Undo to this notice or the question. No settings rule has been written."
	learningDenyConfirmText = "Confirm denial: reply Deny to this notice. No answer was sent."
)

func learningWriteHoldActive(record askPost) bool {
	return learningAsk(record) && record.Answer != nil && record.Answer.Delivered &&
		record.Answer.Label == permlearn.WriteDecisionLabel() && !record.LearningAfter.IsZero() && record.LearningAttempts == 0
}

func learningHoldKey(id string, record askPost) string {
	return id + "\x00" + record.QuestionDigest + "\x00" + record.Answer.Event
}

func learningClaimKey(dir, id string) string { return dir + "\x00" + id }

func learningStoredQuestion(record askPost, id string) (permlearn.PatternState, bool, error) {
	root, err := openLearningRoot(record.Root)
	if err != nil {
		return permlearn.PatternState{}, false, err
	}
	defer func() { _ = root.Close() }()
	stored, err := permlearn.StoreFromRoot(root).ShowDeliveredQuestion(id)
	if err != nil {
		return permlearn.PatternState{}, false, err
	}
	return stored, stored.Decision != nil, nil
}

// learningWriteCommitReady applies wall-clock sleep protection without adding
// durable fields. The caller holds asks.mu.
func (s *Agent) learningWriteCommitReady(dir, id string, record askPost, now time.Time) (askPost, bool) {
	if !learningWriteHoldActive(record) {
		return record, true
	}
	now = now.UTC().Round(0)
	key := learningHoldKey(id, record)
	last, seen := s.asks.holdChecks[key]
	commitAt := record.LearningAfter.Add(learningWriteGrace)
	lateAfterRestart := !seen && !now.Before(commitAt)
	lateAfterSleep := seen && now.Sub(last) > learningWriteGrace+2*machineScanInterval
	if lateAfterRestart || lateAfterSleep {
		_, recorded, err := learningStoredQuestion(record, id)
		if err != nil {
			return record, false
		}
		if recorded {
			delete(s.asks.holdChecks, key)
			return record, true
		}
		record.LearningAfter = now.Add(learningWriteHold)
		if !s.writeLearningStateLocked(dir, id, record) {
			return record, false
		}
		if s.asks.holdChecks == nil {
			s.asks.holdChecks = map[string]time.Time{}
		}
		s.asks.holdChecks[key] = now
		if s.asks.holdNotices == nil {
			s.asks.holdNotices = map[string]buzzop.Message{}
		}
		s.asks.holdNotices[learningClaimKey(dir, id)] = buzzop.Message{
			Key: buzzop.Key(fmt.Sprintf("permlearn/hold/%s/%d", id, now.UnixNano())), Channel: record.Channel,
			Content: "Writing in 15 s; Undo still works. No settings rule has been written.", Mention: s.id.Owner,
		}
		return record, false
	}
	if now.Before(commitAt) {
		if s.asks.holdChecks == nil {
			s.asks.holdChecks = map[string]time.Time{}
		}
		s.asks.holdChecks[key] = now
		return record, false
	}
	delete(s.asks.holdChecks, key)
	return record, true
}

func (s *Agent) learningHoldNoticeLocked(dir, id string) (buzzop.Message, bool) {
	message, ok := s.asks.holdNotices[learningClaimKey(dir, id)]
	return message, ok
}

// notifyLearningHold runs without asks.mu.
func (s *Agent) notifyLearningHold(dir, id string, message buzzop.Message) bool {
	result := s.posts.Send(context.Background(), message)
	if result.Outcome == buzzop.NotSent {
		return false
	}
	s.asks.mu.Lock()
	defer s.asks.mu.Unlock()
	key := learningClaimKey(dir, id)
	if result.EventID != "" {
		if s.asks.noticeEvents == nil {
			s.asks.noticeEvents = map[string]string{}
		}
		s.asks.noticeEvents[result.EventID] = key
	}
	delete(s.asks.holdNotices, key)
	return true
}

func learningDenyKey(id string, record askPost) string {
	return id + "\x00" + record.QuestionDigest
}

// confirmLearningDenyLocked keeps the first Deny out of durable state. The
// second must be a distinct signed event carried by the confirmation notice.
func (s *Agent) confirmLearningDenyLocked(a askReply) (bool, string, error) {
	if !learningAsk(a.post) || a.post.Answer != nil {
		return false, "", nil
	}
	key := learningDenyKey(a.id, a.post)
	now := time.Now().UTC().Round(0)
	arm, armed := s.asks.denyArms[key]
	if !armed || now.Sub(arm.at) > learningDenyArmLifetime {
		if s.asks.denyArms == nil {
			s.asks.denyArms = map[string]learningDenyArm{}
		}
		s.asks.denyArms[key] = learningDenyArm{firstEvent: a.event.ID.Hex(), at: now}
		return true, learningDenyConfirmText, nil
	}
	if arm.firstEvent == a.event.ID.Hex() {
		return true, "Deny is not confirmed. Reply Deny to the confirmation notice.", nil
	}
	if !a.viaLearningNotice {
		return true, "Deny is not confirmed. Reply Deny to the confirmation notice.", nil
	}
	delete(s.asks.denyArms, key)
	return false, "", nil
}

// undoLearningWriteLocked handles Closing and done posts before their ordinary
// closed-question refusals. The caller holds asks.mu across all three writes.
func (s *Agent) undoLearningWriteLocked(a askReply) (bool, string, string, error) {
	if !learningAsk(a.post) || !strings.EqualFold(strings.TrimSpace(a.text), "undo") {
		return false, "", "", nil
	}
	var record askPost
	var location string
	found := 0
	for _, dir := range learningClaimDirs(a.dir) {
		candidate, ok, err := readAskPost(dir, a.id)
		if err != nil {
			return true, dir, "Not recorded. Answer in the terminal.", err
		}
		if !ok {
			continue
		}
		record, location = candidate, dir
		found++
	}
	if found != 1 {
		return false, "", "", nil
	}
	if record.Answer != nil && record.Answer.Delivered && record.Answer.Label == permlearn.RememberOnlyDecisionLabel() &&
		record.Answer.Event == a.event.ID.Hex() {
		return true, location, "Undone. Remember only; no settings rule was written.", nil
	}
	now := time.Now().UTC().Round(0)
	if !learningWriteHoldActive(record) {
		return false, "", "", nil
	}
	stored, recorded, err := learningStoredQuestion(record, a.id)
	if err != nil {
		return true, location, "Not recorded. Answer in the terminal.", err
	}
	if recorded {
		s.reconcileLearningAskLockedWithConsent(location, a.id, now, permlearn.AutoAllowConsentEnabled())
		if stored.Decision.Kind == permlearn.KindWrite {
			return true, location, fmt.Sprintf("Write already recorded; Undo is closed. Run `amq permissions forget %s` to remove a verified rule.", stored.Key), nil
		}
		return true, location, "Already answered. No new answer was sent.", nil
	}
	undo := record
	undo.Answer = &askAnswer{Label: permlearn.RememberOnlyDecisionLabel(), Event: a.event.ID.Hex(), At: now, Delivered: false}
	undo.LearningFailed = true
	if !s.writeLearningStateLocked(location, a.id, undo) {
		return true, location, "Not recorded. Answer in the terminal.", fmt.Errorf("record Undo")
	}
	mainDir := learningClaimDirs(a.dir)[0]
	a.post, a.dir = record, location
	a.done = location != mainDir
	context := eventContext(a.event)
	context["question_digest"] = record.QuestionDigest
	answerID, _, err := s.publishAsk(a, permlearn.RememberOnlyDecisionLabel(), context)
	if err != nil {
		return true, location, "Not recorded. Answer in the terminal.", err
	}
	undo.Answer.MessageID = answerID
	undo.Answer.Delivered = true
	undo.LearningFailed = false
	undo.LearningAfter = time.Time{}
	if !s.writeLearningStateLocked(location, a.id, undo) {
		return true, location, "Not recorded. Answer in the terminal.", fmt.Errorf("mark Undo delivered")
	}
	delete(s.asks.denyArms, learningDenyKey(a.id, record))
	s.reconcileLearningAskLocked(location, a.id, now)
	return true, location, "Undone. Remember only; no settings rule was written.", nil
}

// learningNoticeReplyOf resolves a reply to a hold or confirmation notice.
// Buzz final keys are deterministic, so resolving an existing notice does not
// add durable fields or create a second logical post.
func (s *Agent) learningNoticeReplyOf(m ownerMsg, dir string) askReply {
	refs, _ := replyRefs(m.event)
	mainDir := dir
	candidates := map[string]askPost{}
	for _, candidateDir := range []string{mainDir, filepath.Join(mainDir, "done")} {
		posts, err := readAskPosts(candidateDir)
		if err != nil {
			return askReply{}
		}
		for id, record := range posts {
			if learningAsk(record) && record.Channel == m.channel {
				candidates[id] = record
			}
		}
	}
	target := func(id string) (askReply, bool) {
		record, ok := candidates[id]
		if !ok {
			return askReply{}, false
		}
		return askReply{post: record, id: id, viaLearningNotice: true}, true
	}
	s.asks.mu.Lock()
	noticeClaim := ""
	for _, ref := range refs {
		if claimKey, ok := s.asks.noticeEvents[ref]; ok {
			noticeClaim = claimKey
			break
		}
	}
	if noticeClaim != "" {
		_, id, ok := strings.Cut(noticeClaim, "\x00")
		s.asks.mu.Unlock()
		if ok {
			if answer, found := target(id); found {
				return answer
			}
		}
		return askReply{}
	}
	arms := map[string]learningDenyArm{}
	for id, record := range candidates {
		arms[id] = s.asks.denyArms[learningDenyKey(id, record)]
	}
	s.asks.mu.Unlock()
	for id, record := range candidates {
		messages := []buzzop.Message{}
		if learningWriteHoldActive(record) {
			messages = append(messages, buzzop.Message{Key: finalKey(record.Answer.Event), Channel: record.Channel,
				Content: learningWriteHoldText, Mention: s.id.Owner})
		}
		if arm, ok := arms[id]; ok && arm.firstEvent != "" && record.Answer == nil {
			messages = append(messages, buzzop.Message{Key: finalKey(arm.firstEvent), Channel: record.Channel,
				Content: learningDenyConfirmText, Mention: s.id.Owner})
		}
		for _, message := range messages {
			result := s.posts.Send(context.Background(), message)
			if result.EventID == "" {
				continue
			}
			for _, ref := range refs {
				if ref == result.EventID {
					if answer, found := target(id); found {
						return answer
					}
				}
			}
		}
	}
	return askReply{}
}
