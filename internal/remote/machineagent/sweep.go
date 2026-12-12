package machineagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzop"
	"github.com/avivsinai/agent-message-queue/internal/remote/mailprompt"
)

// lateReplyInterval is how often the sweep worker sweeps for late replies.
const lateReplyInterval = 30 * time.Second

// lateReplyHorizon bounds the sweep to recent mailbox claims, so it never
// scans unbounded history.
const lateReplyHorizon = 24 * time.Hour

// lateReplyBudget is how many entries of the agent's event directory one
// sweep lists to discover claims this process did not make.
const lateReplyBudget = 512

// lateReplyPosts caps the posts of one sweep; the rest wait for the next.
const lateReplyPosts = 8

// lateReplySweep is the late-reply sweep state of one agent. One worker
// runs every sweep; the ticker and prompt starts only kick it, so at most
// one sweep waits behind a running one.
//
// One sweep costs: one listing read of at most lateReplyBudget entries of
// the agent's event directory, a few small state reads per pending claim,
// one listing of
// buzz inbox/new and inbox/cur per queue root with an eligible claim, the
// headers of names not seen before, one pass over each root's cached
// headers, and at most lateReplyPosts posts. Pending claims are the ones
// this process made plus those found by the rolling listing, so a dead
// peer's claim is found within entries/lateReplyBudget sweeps. A claim
// leaves the set once it has an outcome or passes the horizon; a root's
// header cache is dropped when it has no eligible claim.
type lateReplySweep struct {
	kick chan struct{}

	pendingMu sync.Mutex
	pending   map[string]struct{}

	// Owned by the worker (or a test calling sweepLateReplies). The cursor
	// lists the agent's event directory.
	cursor *os.File
	scans  map[string][2]*mailprompt.Scan
	// inDoubt holds the events whose final post was seen sending,
	// already logged. Such events are rare and the set is not pruned.
	inDoubt map[string]struct{}
}

// add records a mailbox event this process claimed.
func (l *lateReplySweep) add(eventID string) {
	l.pendingMu.Lock()
	defer l.pendingMu.Unlock()
	if l.pending == nil {
		l.pending = map[string]struct{}{}
	}
	l.pending[eventID] = struct{}{}
}

func (l *lateReplySweep) drop(eventID string) {
	l.pendingMu.Lock()
	defer l.pendingMu.Unlock()
	delete(l.pending, eventID)
}

func (l *lateReplySweep) pendingIDs() []string {
	l.pendingMu.Lock()
	defer l.pendingMu.Unlock()
	ids := make([]string, 0, len(l.pending))
	for id := range l.pending {
		ids = append(ids, id)
	}
	return ids
}

// startLateReplySweep runs the machine agent's sweep, machine, ask, dialog and
// mirror workers and its owner turns until the returned stop is called;
// stop waits for a running sweep, so a post is never cut off.
func (s *Agent) startLateReplySweep() (stop func()) {
	kick := make(chan struct{}, 1)
	s.mu.Lock()
	s.late.kick = kick
	s.mu.Unlock()
	done, quit := make(chan struct{}), make(chan struct{})
	// A machine agent's leader reads the bindings in its own worker, so a
	// new session gets its channel without waiting behind the sweep's posts.
	// That one worker makes every relay call of the machine lifecycle, one
	// at a time. Stop cancels its context: a call in flight is cut off (an
	// unknown outcome), and no new step starts.
	machineDone := make(chan struct{})
	machineCtx, cancelMachine := context.WithCancel(context.Background())
	go s.paced(quit, machineDone, newWakeup("machine", machineScanInterval, machineIdlePoll), func(now time.Time) pace {
		return s.machineTick(machineCtx, now)
	})
	// The dialogs of a machine agent are posted in a worker of their own, so
	// a dialog never waits behind the sweep or the machine lifecycle, and
	// neither waits behind a dialog.
	dialogDone := make(chan struct{})
	s.dialogs.quit = quit
	go s.paced(quit, dialogDone, newWakeup("dialog", machineScanInterval, idlePoll), func(now time.Time) pace {
		// With no relay connection nothing is posted or read.
		if !s.dialogLead() || s.offline() {
			return pace{next: now.Add(machineScanInterval)}
		}
		return s.dialogTick(now)
	})
	askDone := make(chan struct{})
	s.asks.quit = quit
	go s.paced(quit, askDone, newWakeup("ask", machineScanInterval, idlePoll), func(now time.Time) pace {
		if !s.askLead() || s.offline() {
			return pace{next: now.Add(machineScanInterval)}
		}
		return s.askTick(now)
	})
	// A machine agent mirrors its sessions' finished turns in a worker of
	// its own, so a slow post never delays a dialog.
	mirrorDone := make(chan struct{})
	s.mirrors.quit = quit
	go s.paced(quit, mirrorDone, newWakeup("mirror", mirrorInterval, idlePoll), func(now time.Time) pace {
		if !s.mirrorLead() || s.offline() {
			return pace{next: now.Add(mirrorInterval)}
		}
		return s.mirrorTick(now)
	})
	// The owner turns run until the same quit.
	s.owners.start(quit)
	go func() {
		defer close(done)
		tick := time.NewTicker(lateReplyInterval)
		defer tick.Stop()
		for {
			select {
			case <-quit:
				return
			case <-tick.C:
			case <-kick:
			}
			s.sweepLateReplies(time.Now())
		}
	}()
	return func() {
		close(quit)
		cancelMachine()
		<-done
		<-machineDone
		<-dialogDone
		<-askDone
		<-mirrorDone
		s.owners.stop()
		s.resign()
		if s.asks.release != nil {
			s.asks.release()
			s.asks.release = nil
		}
		if s.dialogs.release != nil {
			s.dialogs.release()
			s.dialogs.release = nil
		}
		if s.mirrors.release != nil {
			s.mirrors.release()
			s.mirrors.release = nil
		}
		s.mu.Lock()
		s.late.kick = nil
		s.mu.Unlock()
		if s.late.cursor != nil {
			_ = s.late.cursor.Close()
			s.late.cursor = nil
		}
	}
}

// paced runs pass until quit closes, each pass when wake lets it, then
// closes done.
func (s *Agent) paced(quit <-chan struct{}, done chan<- struct{}, wake *wakeup, pass func(time.Time) pace) {
	defer close(done)
	defer wake.close()
	for {
		started := time.Now()
		if !wake.wait(quit, started, pass(started)) {
			return
		}
	}
}

// requestSweep asks the worker for a sweep at a prompt start without
// holding the turn. A kick already waiting covers this one; without a
// running worker it does nothing.
func (s *Agent) requestSweep() {
	s.mu.Lock()
	kick := s.late.kick
	s.mu.Unlock()
	if kick == nil {
		return
	}
	select {
	case kick <- struct{}{}:
	default:
	}
}

// sweepLateReplies posts the final reply of each recent mailbox event whose
// turn ended without one, for example on a timeout or a client that left.
// An event waits while its turn can still be open (younger than the turn
// timeout), and leaves the sweep once it has an outcome or passes the
// horizon. A turn's post and the sweep's both decide the event's outcome
// through one exclusive record, so each reply is posted at most once.
func (s *Agent) sweepLateReplies(now time.Time) {
	l := &s.late
	s.discoverClaims(now)
	byRoot := map[string]map[string]*lateClaim{}
	var resend, confirm []*lateClaim
	for _, eventID := range l.pendingIDs() {
		c, keep := s.loadLateClaim(eventID, now)
		switch {
		case !keep:
			l.drop(eventID)
		case c != nil && c.uncertain != nil:
			confirm = append(confirm, c)
		case c != nil && c.unsentReply != "":
			resend = append(resend, c)
		case c != nil:
			if byRoot[c.b.Root] == nil {
				byRoot[c.b.Root] = map[string]*lateClaim{}
			}
			byRoot[c.b.Root][c.claim.MessageID] = c
		}
	}
	// A lookup only reads: it takes no post from the budget, and has the
	// same bound of its own.
	for _, c := range confirm[:min(len(confirm), lateReplyPosts)] {
		s.confirmUncertain(c, now)
	}
	posts := 0
	for _, c := range resend {
		if posts == lateReplyPosts {
			break
		}
		posts++
		s.resendFinal(c)
	}
	scans := map[string][2]*mailprompt.Scan{}
	for root, index := range byRoot {
		if posts == lateReplyPosts {
			break
		}
		sc, ok := l.scans[root]
		if !ok {
			sc = [2]*mailprompt.Scan{mailprompt.NewScan(fsq.AgentInboxNew(root, mailboxSender)), mailprompt.NewScan(fsq.AgentInboxCur(root, mailboxSender))}
		}
		scans[root] = sc
		if sc[0].Refresh() != nil || sc[1].Refresh() != nil {
			continue
		}
		newHits, curHits := matchClaims(sc[0], index), matchClaims(sc[1], index)
		for promptID, c := range index {
			if posts == lateReplyPosts {
				break
			}
			w := &mailboxWatch{stateDir: s.stateDir, b: c.b, threadID: c.claim.Thread, promptID: promptID, created: c.created, adopt: true}
			replyID, text, _, err := w.forward(newHits[promptID], curHits[promptID])
			if err != nil || text == "" {
				continue
			}
			posts++
			_, won, err := s.decideOutcome(c.eventID, mailboxOutcome{ReplyID: replyID})
			if err != nil {
				continue
			}
			if won {
				_ = s.publishFinal(c.eventID, c.claim.Channel, buzzText(text))
			}
			l.drop(c.eventID)
		}
	}
	l.scans = scans // a root with no eligible claim loses its cache
}

// matchClaims makes one pass over a box's cached headers and returns, per
// prompt id in index, the replies to it, oldest first.
func matchClaims(sc *mailprompt.Scan, index map[string]*lateClaim) map[string][]mailprompt.Hit {
	hits := map[string][]mailprompt.Hit{}
	for name, header := range sc.Headers() {
		if header == nil {
			continue
		}
		for _, ref := range header.Refs {
			c, ok := index[ref]
			if !ok {
				continue
			}
			if hit, ok := mailprompt.ReplyTo(name, header, c.b.Handle, c.claim.Thread, c.created); ok {
				hits[ref] = append(hits[ref], hit)
			}
		}
	}
	for _, h := range hits {
		mailprompt.SortHits(h)
	}
	return hits
}

// discoverClaims lists the next lateReplyBudget entries of this agent's
// event directory and adds the recent mailbox claims among them. The
// listing resumes where the last sweep stopped and starts again after the
// end.
func (s *Agent) discoverClaims(now time.Time) {
	l := &s.late
	if l.cursor == nil {
		f, err := os.Open(s.eventDir())
		if err != nil {
			return
		}
		l.cursor = f
	}
	entries, err := l.cursor.ReadDir(lateReplyBudget)
	for _, e := range entries {
		eventID, ok := strings.CutSuffix(e.Name(), ".mailbox.json")
		if !ok || !e.Type().IsRegular() {
			continue
		}
		if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) <= uncertainHorizon {
			l.add(eventID)
		}
	}
	if err != nil || len(entries) < lateReplyBudget {
		_ = l.cursor.Close()
		l.cursor = nil
	}
}

// lateClaim is one mailbox event the sweep may post for.
type lateClaim struct {
	eventID string
	claim   mailboxClaim
	created time.Time
	b       binding.Binding
	// unsentReply is the reply id of an answer that is the event's outcome
	// but was never posted (finalUnsent).
	unsentReply string
	// uncertain is a final post the relay did not confirm, to look up
	// (confirmUncertain).
	uncertain *uncertainPost
}

// errNotMailboxEvent is mailboxEvent's answer for an event that is not this
// agent's mailbox turn.
var errNotMailboxEvent = errors.New("not this agent's mailbox event")

// mailboxEvent returns the binding and first-delivery claim of eventID. It
// returns errNotMailboxEvent for an event with no claim, one that is not a
// mailbox turn, or another agent's: another agent posts its own replies.
// Any other error is a claim that cannot be read.
func (s *Agent) mailboxEvent(eventID string) (b binding.Binding, claim mailboxClaim, err error) {
	dir := s.eventDir()
	rec, found, err := readClaim(filepath.Join(dir, eventID+".json"))
	switch {
	case err != nil:
		return b, claim, err
	case !found || !rec.Mailbox() || !s.ownsClaim(*rec):
		return b, claim, errNotMailboxEvent
	}
	if err := rec.Valid(); err != nil {
		return b, claim, fmt.Errorf("event claim: %w", err)
	}
	raw, err := readSmallRegular(filepath.Join(dir, eventID+".mailbox.json"))
	if err == nil {
		err = json.Unmarshal(raw, &claim)
	}
	if err == nil && claim.MessageID == "" {
		err = errors.New("no message id")
	}
	if err != nil {
		return b, claim, fmt.Errorf("first-delivery claim: %w", err)
	}
	return rec.binding(), claim, nil
}

// loadLateClaim returns the event's claim when the sweep may post for it
// now; keep is false when the event leaves the sweep for good.
func (s *Agent) loadLateClaim(eventID string, now time.Time) (*lateClaim, bool) {
	c := lateClaim{eventID: eventID}
	out, answered := s.mailboxAnswered(eventID)
	if answered {
		switch s.finalPostState(eventID) {
		case finalPostSending:
			if _, logged := s.late.inDoubt[eventID]; !logged {
				if s.late.inDoubt == nil {
					s.late.inDoubt = map[string]struct{}{}
				}
				s.late.inDoubt[eventID] = struct{}{}
				fmt.Fprintf(os.Stderr, "machine agent: final post of event %s is in doubt (sending, or crashed while sending); not retried\n", eventID)
			}
			return nil, false
		case finalPostUncertain:
			u, ok := s.unresolvedPost(eventID)
			if !ok {
				return nil, false
			}
			c.uncertain = &u
		default:
			if !s.finalUnsent(eventID, out) {
				return nil, false
			}
			c.unsentReply = out.ReplyID
		}
	}
	b, claim, err := s.mailboxEvent(eventID)
	if err != nil {
		return nil, false
	}
	c.b, c.claim = b, claim
	created, err := time.Parse(time.RFC3339Nano, c.claim.Created)
	limit := lateReplyHorizon
	if c.uncertain != nil {
		limit = uncertainHorizon
	}
	if err != nil || now.Sub(created) > limit {
		return nil, false
	}
	c.created = created
	turnEnds := created.Add(s.startup.Timeout)
	if d, err := time.Parse(time.RFC3339Nano, c.claim.Deadline); err == nil {
		turnEnds = d
	}
	if now.Before(turnEnds) && !answered {
		return nil, true // its turn can still be open
	}
	return &c, true
}

// resendFinal posts an answer that is its event's outcome but was never
// posted. Under the event's post lock it renames the unsent marker to
// sending before the post, so a crash during the post leaves the answer
// uncertain, never unsent. Only a post proved not sent renames it back
// for the next sweep.
func (s *Agent) resendFinal(c *lateClaim) {
	text := ""
	for _, dir := range []string{fsq.AgentInboxCur(c.b.Root, mailboxSender), fsq.AgentInboxNew(c.b.Root, mailboxSender)} {
		if msg, err := format.ReadMessageFile(filepath.Join(dir, c.unsentReply+".md")); err == nil {
			text = strings.TrimRight(msg.Body, "\n")
			break
		}
	}
	if strings.TrimSpace(text) == "" {
		return
	}
	// The report delivers an AMQ message, so it runs after the post lock.
	var report buzzop.Outcome
	_ = s.withPostLock(c.eventID, func() error {
		if out, ok := s.mailboxAnswered(c.eventID); !ok || !s.finalUnsent(c.eventID, out) {
			return nil
		}
		unsent, sending := s.finalStatePath(c.eventID, finalPostUnsent), s.finalStatePath(c.eventID, finalPostSending)
		if err := os.Rename(unsent, sending); err != nil {
			return err
		}
		if err := fsq.SyncDir(filepath.Dir(sending)); err != nil {
			return err
		}
		result, err := s.post(finalKey(c.eventID), c.claim.Channel, buzzText(text))
		if notSent(err) {
			if err := os.Rename(sending, unsent); err != nil {
				return err
			}
			return fsq.SyncDir(filepath.Dir(unsent))
		}
		_, report = s.recordFinal(c.eventID, result, err)
		return nil
	})
	if report != "" {
		s.tellUnconfirmed(c.eventID, report, "")
	}
}
