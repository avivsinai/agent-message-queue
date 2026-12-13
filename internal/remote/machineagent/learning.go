package machineagent

import (
	"context"
	"errors"
	"io/fs"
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
			s.asks.mu.Unlock()
		}
	}
	return settled
}

// reconcileLearningAskLocked consumes only W19's delivered claim or closed
// state. The caller holds asks.mu.
func (s *Agent) reconcileLearningAskLocked(dir, id string, now time.Time) bool {
	record, found, err := readAskPost(dir, id)
	if err != nil || !found || !learningAsk(record) {
		return err == nil
	}
	if record.LearningRecorded || record.LearningClosed {
		return true
	}
	if record.LearningFailed {
		return s.notifyLearningFailureLocked(dir, id, record)
	}
	if now.Before(record.LearningAfter) {
		return true
	}
	closing := record.Closing && (record.Answer == nil || !record.Answer.Delivered)
	if !closing && (record.Answer == nil || !record.Answer.Delivered) {
		return true
	}
	root, err := openLearningRoot(record.Root)
	if err == nil {
		if closing {
			err = permlearn.SuppressQuestion(root, id, now)
		} else {
			err = permlearn.RecordPhoneDecision(root, id, record.Answer.MessageID, record.Answer.Event,
				record.Answer.Label, record.QuestionDigest, record.Answer.At)
		}
		_ = root.Close()
	}
	record.LearningAttempts++
	if err == nil || errors.Is(err, permlearn.ErrDecisionExists) {
		if closing {
			record.LearningClosed = true
		} else {
			record.LearningRecorded = true
		}
		record.LearningAfter = time.Time{}
		return s.writeAskPostState(dir, id, record) == nil
	}
	if closing && errors.Is(err, fs.ErrNotExist) {
		record.LearningClosed = true
		return s.writeAskPostState(dir, id, record) == nil
	}
	if record.LearningAttempts >= learningRecordMaxAttempts || !closing && errors.Is(err, fs.ErrNotExist) {
		record.LearningFailed = true
		if writeErr := s.writeAskPostState(dir, id, record); writeErr != nil {
			return false
		}
		return s.notifyLearningFailureLocked(dir, id, record)
	}
	record.LearningAfter = now.Add(learningRecordBackoff)
	return s.writeAskPostState(dir, id, record) == nil
}

func (s *Agent) notifyLearningFailureLocked(dir, id string, record askPost) bool {
	if record.LearningNotice {
		return true
	}
	result := s.posts.Send(context.Background(), buzzop.Message{Key: buzzop.Key("permlearn/failure/" + id),
		Channel: record.Channel, Content: "Not recorded. Answer in the terminal.", Mention: s.id.Owner})
	if result.Outcome == buzzop.NotSent {
		return false
	}
	record.LearningNotice = true
	return s.writeAskPostState(dir, id, record) == nil
}
