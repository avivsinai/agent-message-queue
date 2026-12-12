package machineagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/relay"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzop"
	"github.com/avivsinai/agent-message-queue/internal/remote/mailprompt"
	"github.com/avivsinai/agent-message-queue/internal/remote/mirror"
)

// A machine agent's chat reply exists only if the agent publishes it, so the
// agent posts every text the owner must read into the channel of the turn
// itself.

// defaultPostTimeout bounds one post (Config.PostTimeout).
const defaultPostTimeout = 30 * time.Second

// publish posts text for the owner when the turn came from Buzz. It reports
// the outcome for the result meta: "posted", "" when there is no Buzz
// channel, or the error.
func (s *Agent) publish(channel, text string) string {
	result, _ := s.post(noteKey(), channel, text)
	return result
}

// finalPost is the outbound state of an event's final post, kept as a
// marker beside the final marker. accepted, uncertain and unsent are created
// once a post returns; a retry renames unsent to sending before it posts. A
// final marker with no unsent marker is a post in flight, interrupted, or
// made by an older build: never posted again.
type finalPost string

const (
	finalPostNone      finalPost = ""
	finalPostAccepted  finalPost = "accepted"
	finalPostUncertain finalPost = "uncertain"
	finalPostUnsent    finalPost = "unsent"
	// finalPostSending alone is a retry that crashed while it posted: in
	// doubt, never posted again.
	finalPostSending finalPost = "sending"
	// finalPostReported marks an uncertain post the agent was told about
	// (tellUnconfirmed). It is not a state: finalPostState never returns it.
	finalPostReported finalPost = "reported"
)

// publishFinal is publish for an event's final text: it also records what
// the post proves. Only a post the transport did not send is unsent, and
// the late-reply sweep may make it again (resendFinal) under the same key.
func (s *Agent) publishFinal(eventID, channel, text string) string {
	s.stopWorking(channel)
	result, err := s.post(finalKey(eventID), channel, text)
	if eventID == "" || channel == "" || strings.TrimSpace(text) == "" {
		return result
	}
	result, report := s.recordFinal(eventID, result, err)
	if report != "" {
		s.tellUnconfirmed(eventID, report, "")
	}
	return result
}

// frameBudget bounds a post's JSON-encoded text, so its signed event fits
// the relay client's frame limit; 1 KiB is kept for the event's other fields.
const frameBudget = relay.DefaultMaxOutbound - 1024

// buzzText is a session's reply text as Buzz takes it: no textual mentions,
// and short enough for the relay frame, cut by mirror.CutAt where it is not.
// Unmention runs first because its word joiners count toward the bound. Only
// the session reply paths call it (mailbox final and status replies, late
// replies and their resend); the machine agent's own texts stay as written.
func buzzText(text string) string {
	text = mirror.Unmention(text)
	fits := func(text string) bool {
		encoded, _ := json.Marshal(text)
		return len(encoded) <= frameBudget
	}
	if fits(text) {
		return text
	}
	// The longest cut that fits. CutAt(text, 0), the cut note alone, fits.
	lo, hi := 0, len(text)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if fits(mirror.CutAt(text, mid)) {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return mirror.CutAt(text, lo)
}

// uncertainPost is the content of an uncertain marker. EventID is the signed
// event of a post whose outcome is unknown, which the late-reply sweep looks
// up (confirmUncertain).
type uncertainPost struct {
	At      time.Time      `json:"at"`
	Outcome buzzop.Outcome `json:"outcome"`
	EventID string         `json:"event_id,omitempty"`
}

// recordFinal records what a final post proves, logs a post that failed,
// and returns its result and the outcome the caller must report now
// (tellUnconfirmed, outside any post lock), "" for none. That is an uncertain
// post this call recorded with no signed event of unknown outcome; one with
// such an event waits for the late-reply sweep (confirmUncertain). Only the
// call that records the state logs it, so one post gives one line.
func (s *Agent) recordFinal(eventID, result string, err error) (string, buzzop.Outcome) {
	state := finalPostAccepted
	record := timestampLine()
	w := writeResult(err)
	signed := ""
	switch {
	case err == nil:
	case w.Outcome == buzzop.NotSent:
		state = finalPostUnsent
	default:
		state = finalPostUncertain
		if w.Outcome == buzzop.Unknown {
			signed = w.EventID
		}
		record, _ = json.Marshal(uncertainPost{At: time.Now().UTC(), Outcome: w.Outcome, EventID: signed})
	}
	won, cerr := createExclusive(s.finalStatePath(eventID, state), record)
	switch {
	case cerr != nil:
		// With no state marker the post is neither retried nor reported.
		fmt.Fprintf(os.Stderr, "machine agent: final post of event %s: record its post state %s: %v\n", eventID, state, cerr)
		return result + "; record post state: " + cerr.Error(), ""
	case won && state == finalPostUnsent:
		fmt.Fprintf(os.Stderr, "machine agent: final post of event %s was not sent (cause=%s)\n", eventID, mailboxPostFailureCause(result))
	case won && state == finalPostUncertain:
		fmt.Fprintf(os.Stderr, "machine agent: final post of event %s is uncertain (outcome=%s signed=%q)\n", eventID, w.Outcome, signed)
		if signed == "" {
			return result, w.Outcome
		}
	}
	return result, ""
}

// reportUncertain makes a final post the relay did not confirm visible: for
// a mailbox reply, one notice to the replying handle, and a log line when
// the notice cannot be delivered. The notice is not from buzz: a message from buzz is an
// owner message that the agent answers with `amq reply`, and the mirror
// then takes that turn as answered in Buzz (fromBuzz).
func (s *Agent) reportUncertain(eventID string, outcome buzzop.Outcome) {
	if err := s.noticeUncertain(eventID, outcome); err != nil {
		fmt.Fprintf(os.Stderr, "machine agent: final post of event %s: the uncertain-post notice was not delivered: %v\n", eventID, err)
	}
}

// noticeUncertain delivers the notice about the event's uncertain reply to
// the handle that wrote it. An event that is not this agent's mailbox turn,
// or whose final text is not the agent's reply, gets none.
func (s *Agent) noticeUncertain(eventID string, outcome buzzop.Outcome) error {
	b, claim, err := s.mailboxEvent(eventID)
	if errors.Is(err, errNotMailboxEvent) {
		return nil
	}
	if err != nil {
		return err
	}
	out, ok := s.mailboxAnswered(eventID)
	if out.damaged != nil {
		return out.damaged
	}
	if !ok || out.ReplyID == "" {
		return nil
	}
	now := time.Now()
	id, err := format.NewMessageID(now)
	if err != nil {
		return err
	}
	// Only a post of unknown outcome is sent again (machineRun.replay).
	fate := "While the outcome is unknown, the machine server sends the same post again, so it may still arrive late. "
	ask := "If the owner still needs the answer"
	if outcome != buzzop.Unknown {
		fate = "It is not sent again, so it will not arrive. "
		ask = "To reach the owner"
	}
	return publishPromptAt(b.Root, id, now, mailprompt.Prompt{
		To:      b.Handle,
		From:    mailprompt.LocalCarrier,
		Thread:  claim.Thread,
		Subject: "Buzz reply not confirmed",
		Refs:    []string{out.ReplyID},
		Labels:  []string{"buzz", "post-uncertain", "nostr:" + eventID},
		Body: fmt.Sprintf("Your reply %s to the owner's Buzz message %s is not confirmed in Buzz: the relay did not confirm the post (outcome %s). "+
			fate+"A second `amq reply` to that message is dropped.\n\n"+
			ask+", send the answer as a request that starts with \"May be a repeat:\": `amq send --to user --kind question --body <text>`. "+
			"Do not close that request yourself: the machine agent posts only open requests, so one closed before it is posted is never shown. The owner's reply closes it.",
			out.ReplyID, claim.MessageID, outcome),
	})
}

// post is publish that also returns the post's error. key names the post.
// An agent with no transport never posts: its result is a post that was
// not sent.
func (s *Agent) post(key buzzop.Key, channel, text string) (string, error) {
	if channel == "" || strings.TrimSpace(text) == "" {
		return "", nil
	}
	var err error
	if s.posts == nil {
		err = resultError(buzzop.Result{Outcome: buzzop.NotSent, Reason: "this server has no Buzz transport"})
	} else {
		err = resultError(s.posts.Send(context.Background(), buzzop.Message{Key: key, Channel: channel, Content: text}))
	}
	if err != nil {
		return "error: " + err.Error(), err
	}
	return "posted", nil
}

func (s *Agent) finalStatePath(eventID string, state finalPost) string {
	return filepath.Join(s.eventDir(), eventID+".posted."+postFinal+"."+string(state))
}

// finalPostState reads the event's final-post state: accepted wins over
// uncertain, over unsent, over sending. A marker that cannot be read as
// present or absent makes the state uncertain, so it is never posted again.
func (s *Agent) finalPostState(eventID string) finalPost {
	for _, state := range []finalPost{finalPostAccepted, finalPostUncertain, finalPostUnsent, finalPostSending} {
		_, err := os.Lstat(s.finalStatePath(eventID, state))
		switch {
		case err == nil:
			return state
		case !errors.Is(err, os.ErrNotExist):
			return finalPostUncertain
		}
	}
	return finalPostNone
}

// finalUnsent reports whether the event's final answer is a reply that was
// definitely never posted.
func (s *Agent) finalUnsent(eventID string, out mailboxOutcome) bool {
	return out.ReplyID != "" && out.damaged == nil && s.finalPostState(eventID) == finalPostUnsent
}
