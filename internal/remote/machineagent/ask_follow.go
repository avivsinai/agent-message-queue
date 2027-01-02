package machineagent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/ownerask"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzop"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// followNotice is the count text of the phone notice for one result.
const followNotice = "1 followed item has a result"

// askFollows keeps the follows of a read that have a proved result or a
// proved end, and reports whether another one may still get a result. Each
// follow is judged by its own state, so a gap elsewhere holds nothing back.
func askFollows(found ownerask.Result) (kept []thread.Follow, following bool) {
	for _, follow := range found.Follows {
		switch {
		case follow.State == thread.FollowEnded,
			follow.State == thread.FollowResult && !followReplacementUnread(found.Entries, follow.Target):
			kept = append(kept, follow)
		default:
			following = true
		}
	}
	return kept, following
}

// followReplacementUnread reports whether a message replaced request target
// by one that the read does not hold. The read covers only the owner and the
// connected seats, so the replacement can be in another agent's mail, and the
// message that closed target is then not its result.
func followReplacementUnread(entries []thread.Entry, target string) bool {
	byID := func(id string) int {
		return slices.IndexFunc(entries, func(e thread.Entry) bool { return e.ID == id })
	}
	opener := byID(target)
	return opener >= 0 && slices.ContainsFunc(entries, func(e thread.Entry) bool {
		id, _ := thread.ReplacementID(&entries[opener], &e)
		return id != "" && byID(id) < 0
	})
}

// serveFollows posts each followed result once and reports whether every post
// is done. The mark of a post is a file named for the follow, in one folder
// for all seats. It stays until a read proves that the owner ended the follow,
// because a result waits for the owner without a time limit.
func (s *Agent) serveFollows(targets []dialogTarget, q askRead, now time.Time) bool {
	settled := true
	for _, follow := range q.follows {
		select {
		case <-s.asks.quit:
			return false
		default:
		}
		if fsq.ValidateMessageFilename(follow.Record.ID+".md") != nil {
			continue
		}
		path := filepath.Join(s.stateDir, "follows", follow.Record.ID+".json")
		if follow.State == thread.FollowEnded {
			delete(s.asks.edits, path)
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				settled = false
			}
			continue
		}
		if !s.postFollow(targets, q.seats, follow, path, now) {
			settled = false
		}
	}
	return settled
}

// postFollow posts the result of follow, unless its mark at path exists. The
// mark is written once the post is out or its outcome is unknown. Before
// that, the key makes a repeat the same Buzz message. A post that the relay
// did not take is tried again after a backoff.
func (s *Agent) postFollow(targets []dialogTarget, seats map[string]thread.Participant, follow thread.Follow, path string, now time.Time) bool {
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return err == nil
	}
	if now.Before(s.asks.edits[path].until) {
		return false
	}
	t, party := followTarget(targets, seats, follow)
	rec := askPost{Channel: t.channel, Text: followNotice, Created: follow.Record.Created}
	if party && follow.Result != nil {
		rec.Text += "\n" + follow.Result.From + " — " + follow.Result.Subject
	}
	result := s.posts.Send(context.Background(), buzzop.Message{Key: buzzop.Key("follow/" + follow.Record.ID + "/" + t.channel),
		Channel: t.channel, Content: rec.Text, Mention: s.id.Owner})
	if result.Outcome == buzzop.Accepted || result.Outcome == buzzop.Unknown {
		rec.Event = result.EventID
		if raw, err := json.Marshal(rec); err == nil && s.writeState(path, raw) == nil {
			delete(s.asks.edits, path)
			return true
		}
	}
	backOffEdit(&s.asks.edits, path, now)
	return false
}

// followTarget is the seat whose channel tells the owner of follow's result:
// the agent that promised it, else the one that sent the result. When neither
// is connected it is the first seat of the project, and party is false: that
// channel is about other work, so it gets only the count.
func followTarget(targets []dialogTarget, seats map[string]thread.Participant, follow thread.Follow) (t dialogTarget, party bool) {
	for _, entry := range []*thread.Entry{&follow.Record, follow.Result} {
		if entry == nil {
			continue
		}
		from := thread.FollowWriterSentMailbox(*entry)
		for _, t := range targets {
			if seats[t.name] == (thread.Participant{Session: from.Session, Handle: from.Agent}) {
				return t, true
			}
		}
	}
	return targets[0], false
}
