package machineagent

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzop"
)

const (
	learningRecordMaxAttempts = 3
	learningRecordBackoff     = 2 * time.Second
)

func learningAsk(record askPost) bool {
	return strings.HasPrefix(record.TaskRef, "permlearn/")
}

func openLearningRoot(path string) (*fsq.DeliveryRoot, error) {
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		return nil, err
	}
	return fsq.OpenDeliveryRoot(path, identity)
}

func (s *Agent) reconcileLearningAsks(target dialogTarget, now time.Time) bool {
	settled := true
	for _, dir := range []string{s.askDir(target.name), filepath.Join(s.askDir(target.name), "done")} {
		posts, err := readAskPosts(dir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "machine agent: learning answer claims in %s: %v\n", dir, err)
			settled = false
			continue
		}
		for id, record := range posts {
			if !learningAsk(record) || record.Root != target.binding.Root || record.From != target.binding.Handle {
				continue
			}
			s.asks.mu.Lock()
			if !s.reconcileLearningAskLocked(dir, id, now) {
				settled = false
			}
			notice, hasNotice, noticeErr := learningNoticeLocked(dir, id)
			holdNotice, hasHoldNotice := s.learningHoldNoticeLocked(dir, id)
			holdDir := dir
			if !hasHoldNotice {
				for _, alternate := range learningClaimDirs(dir) {
					if alternate == dir {
						continue
					}
					if holdNotice, hasHoldNotice = s.learningHoldNoticeLocked(alternate, id); hasHoldNotice {
						holdDir = alternate
						break
					}
				}
			}
			s.asks.mu.Unlock()
			if noticeErr != nil || hasNotice && !s.notifyLearningFailure(dir, id, notice) {
				settled = false
			}
			if hasHoldNotice && !s.notifyLearningHold(holdDir, id, holdNotice) {
				settled = false
			}
		}
	}
	return settled
}

func (s *Agent) writeLearningStateLocked(dir, id string, record askPost) bool {
	if err := s.writeAskPostState(dir, id, record); err != nil {
		fmt.Fprintf(os.Stderr, "machine agent: learning answer %s: record state: %v\n", id, err)
		return false
	}
	return true
}

func learningNoticeLocked(dir, id string) (askPost, bool, error) {
	record, found, err := readAskPost(dir, id)
	if err != nil {
		fmt.Fprintf(os.Stderr, "machine agent: learning answer %s: read notice state: %v\n", id, err)
		return askPost{}, false, err
	}
	if !found || !learningAsk(record) || !record.LearningFailed || record.LearningNotice {
		return askPost{}, false, nil
	}
	return record, true, nil
}

// reconcileLearningAskLocked consumes only the decision question's delivered
// claim or closed state. The caller holds asks.mu. Relay sends happen after it returns.
func (s *Agent) reconcileLearningAskLocked(dir, id string, now time.Time) bool {
	return s.reconcileLearningAskLockedWithConsent(dir, id, now, permlearn.AutoAllowConsentEnabled())
}

func (s *Agent) reconcileLearningAskLockedWithConsent(dir, id string, now time.Time, enabled bool) bool {
	record, found, err := readAskPost(dir, id)
	if err != nil {
		fmt.Fprintf(os.Stderr, "machine agent: learning answer %s: read claim: %v\n", id, err)
		return false
	}
	if !found || !learningAsk(record) {
		return true
	}
	if record.LearningRecorded || record.LearningClosed || record.LearningFailed {
		return true
	}
	if learningWriteHoldActive(record) && !enabled {
		return true
	}
	record, ready := s.learningWriteCommitReady(dir, id, record, now)
	if !ready {
		return false
	}
	if learningAsk(record) && record.Answer != nil && record.Answer.Delivered &&
		record.Answer.Label == permlearn.WriteDecisionLabel() && record.LearningAfter.IsZero() {
		decisionRoot, err := openLearningRoot(record.Root)
		if err != nil {
			return false
		}
		application, err := permlearn.AutoAllowForQuestion(decisionRoot, id)
		_ = decisionRoot.Close()
		if err != nil || !application.Verified && !application.Pending {
			return true
		}
	}
	if now.Before(record.LearningAfter) {
		return false
	}
	closing := record.Closing && (record.Answer == nil || !record.Answer.Delivered)
	if !closing && (record.Answer == nil || !record.Answer.Delivered) {
		return true
	}
	root, err := openLearningRoot(record.Root)
	if err == nil {
		if closing {
			err = permlearn.SuppressQuestionAfterClose(root, id, now)
		} else {
			err = permlearn.RecordPhoneDecision(root, id, record.Answer.MessageID, record.Answer.Event,
				record.Answer.Label, record.QuestionDigest, record.Answer.At)
			if err == nil && record.Answer.Label == permlearn.WriteDecisionLabel() {
				if enabled {
					err = applyLearningAutoAllowEnabled(root, id, true)
				} else {
					err = applyLearningAutoAllow(root, id)
				}
				record.LearningApplyFailed = err != nil
				if err != nil && !errors.Is(err, permlearn.ErrRecordLockBusy) {
					record.LearningRecorded = true
					record.LearningFailed = true
					record.LearningAfter = time.Time{}
					_ = root.Close()
					return s.writeLearningStateLocked(dir, id, record)
				}
			}
		}
		_ = root.Close()
	}
	if err == nil {
		if closing {
			record.LearningClosed = true
		} else {
			record.LearningRecorded = true
			record.LearningApplyFailed = false
		}
		record.LearningAfter = time.Time{}
		return s.writeLearningStateLocked(dir, id, record)
	}
	record.LearningAttempts++
	if !closing || !record.LearningCloseWarned {
		fmt.Fprintf(os.Stderr, "machine agent: learning answer %s: attempt %d: %v\n", id, record.LearningAttempts, err)
		if closing {
			record.LearningCloseWarned = true
		}
	}
	if closing && errors.Is(err, fs.ErrNotExist) {
		record.LearningClosed = true
		return s.writeLearningStateLocked(dir, id, record)
	}
	if closing {
		record.LearningAfter = now.Add(learningRecordBackoff)
		s.writeLearningStateLocked(dir, id, record)
		return false
	}
	if !closing && record.Answer != nil && record.Answer.Label == permlearn.WriteDecisionLabel() && errors.Is(err, permlearn.ErrRecordLockBusy) {
		record.LearningAfter = now.Add(learningRecordBackoff)
		s.writeLearningStateLocked(dir, id, record)
		return false
	}
	conflict := errors.Is(err, permlearn.ErrDecisionExists)
	if conflict {
		record.LearningConflict = true
	}
	if conflict || record.LearningAttempts >= learningRecordMaxAttempts || !closing && errors.Is(err, fs.ErrNotExist) {
		record.LearningFailed = true
		fmt.Fprintf(os.Stderr, "machine agent: learning answer %s: final failure\n", id)
		return s.writeLearningStateLocked(dir, id, record)
	}
	record.LearningAfter = now.Add(learningRecordBackoff)
	if record.LearningAttempts == 1 && record.Answer != nil {
		record.LearningAfter = record.Answer.At.Add(learningRecordBackoff)
	}
	s.writeLearningStateLocked(dir, id, record)
	return false
}

// notifyLearningFailure runs without asks.mu. The deterministic Buzz key
// reconciles an uncertain send without delivering a second logical notice.
func (s *Agent) notifyLearningFailure(dir, id string, record askPost) bool {
	if record.LearningNotice {
		return true
	}
	content := "Not recorded. Answer in the terminal."
	if record.LearningApplyFailed {
		content = "Choice remembered. Auto-mode rule was not verified."
	}
	if record.LearningConflict {
		content = "Not recorded: already decided elsewhere."
	}
	result := s.posts.Send(context.Background(), buzzop.Message{Key: buzzop.Key("permlearn/failure/" + id),
		Channel: record.Channel, Content: content, Mention: s.id.Owner})
	if result.Outcome == buzzop.NotSent {
		if record.LearningNoticeWarned {
			return false
		}
		fmt.Fprintf(os.Stderr, "machine agent: learning answer %s: terminal notice was not sent\n", id)
		_ = s.markLearningNoticeWarning(dir, id)
		return false
	}
	dirs := learningClaimDirs(dir)
	s.asks.mu.Lock()
	defer s.asks.mu.Unlock()
	for _, candidateDir := range dirs {
		fresh, found, err := readAskPost(candidateDir, id)
		if err != nil {
			fmt.Fprintf(os.Stderr, "machine agent: learning answer %s: read delivered notice: %v\n", id, err)
			return false
		}
		if !found {
			continue
		}
		fresh.LearningNotice = true
		return s.writeLearningStateLocked(candidateDir, id, fresh)
	}
	fmt.Fprintf(os.Stderr, "machine agent: learning answer %s: notice state disappeared\n", id)
	return false
}

func learningClaimDirs(dir string) []string {
	if filepath.Base(dir) == "done" {
		return []string{dir, filepath.Dir(dir)}
	}
	return []string{dir, filepath.Join(dir, "done")}
}

func (s *Agent) markLearningNoticeWarning(dir, id string) bool {
	s.asks.mu.Lock()
	defer s.asks.mu.Unlock()
	for _, candidateDir := range learningClaimDirs(dir) {
		fresh, found, err := readAskPost(candidateDir, id)
		if err != nil {
			fmt.Fprintf(os.Stderr, "machine agent: learning answer %s: read notice warning: %v\n", id, err)
			return false
		}
		if !found {
			continue
		}
		fresh.LearningNoticeWarned = true
		return s.writeLearningStateLocked(candidateDir, id, fresh)
	}
	return false
}
