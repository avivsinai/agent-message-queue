package machineagent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"fiatjaf.com/nostr"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzop"
)

func selectLearningReply(t *testing.T, f *standaloneFixture, evt nostr.Event) askReply {
	t.Helper()
	selected, ok := f.s.askReplyOf(ownerMsg{channel: machineChanA, event: evt})
	if !ok || selected.kind != decidedAsk {
		t.Fatalf("learning reply did not select its question: kind=%q ok=%t", selected.kind, ok)
	}
	return selected.ask
}

func deliverLearningReply(t *testing.T, f *standaloneFixture, post nostr.Event, text string, at time.Time, replyTo nostr.Event) (string, error) {
	t.Helper()
	target := post
	if replyTo.ID != nostr.ZeroID {
		target = replyTo
	}
	evt := f.ownerSignedAt(t, machineChanA, text, at, nostr.Tag{"e", target.ID.Hex(), "", "reply"})
	return f.s.deliverAsk(selectLearningReply(t, f, evt))
}

func learningSettingsAbsent(t *testing.T, root *fsq.DeliveryRoot, event permlearn.Event) {
	t.Helper()
	record := learningRecord(t, root, event)
	if record.Decision != nil {
		t.Fatalf("decision committed before the hold ended: %+v", record.Decision)
	}
	if _, err := os.Stat(record.Question.SettingsPath); !os.IsNotExist(err) {
		t.Fatalf("settings changed before the hold ended: %v", err)
	}
}

func writeLearningClaimForTest(t *testing.T, f *standaloneFixture, questionID string, claim askPost) {
	t.Helper()
	route, ok := f.s.channelRoute(machineChanA)
	if !ok {
		t.Fatal("ask route is missing")
	}
	dir := f.s.askDir(route.Name)
	for _, candidate := range []string{dir, filepath.Join(dir, "done")} {
		if _, found, err := readAskPost(candidate, questionID); err != nil {
			t.Fatal(err)
		} else if found {
			if err := f.s.writeAskPostState(candidate, questionID, claim); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatal("learning claim is missing")
}

func TestLearningWriteWindowUsesMacReceiptTime(t *testing.T) {
	for _, skew := range []time.Duration{-30 * time.Second, 30 * time.Second} {
		t.Run(skew.String(), func(t *testing.T) {
			f, root, event, post, claim := learningQuestion(t)
			startAskOwner(t, f)
			at := time.Now().UTC()
			if _, err := deliverLearningReply(t, f, post, "2", at.Add(skew), nostr.Event{}); err != nil {
				t.Fatal(err)
			}
			held := learningClaimState(t, f, claim.TaskRef)
			if held.Answer == nil || !held.Answer.Delivered {
				t.Fatalf("write claim = %+v", held.Answer)
			}
			if delta := held.LearningAfter.Sub(held.Answer.At); delta != 15*time.Second {
				t.Fatalf("Undo window = %s, want 15s from Mac receipt", delta)
			}
			learningSettingsAbsent(t, root, event)
			advanceLearningWriteCommit(t, f, root, event, held)
			record := learningRecord(t, root, event)
			if record.Decision == nil || record.Decision.Kind != permlearn.KindWrite || !record.Decision.Applied {
				t.Fatalf("committed decision = %+v", record.Decision)
			}
		})
	}
}

func TestLearningUndoAfterDeadlineBeforeRearm(t *testing.T) {
	f, root, event, post, claim := learningQuestion(t)
	startAskOwner(t, f)
	at := time.Now().UTC()
	if _, err := deliverLearningReply(t, f, post, "2", at, nostr.Event{}); err != nil {
		t.Fatal(err)
	}
	held := learningClaimState(t, f, claim.TaskRef)
	held.LearningAfter = time.Now().UTC().Add(-time.Hour)
	writeLearningClaimForTest(t, f, learningRecord(t, root, event).Question.ID, held)
	ack, err := deliverLearningReply(t, f, post, "undo", time.Now().UTC(), nostr.Event{})
	if err != nil || !strings.Contains(ack, "Undone") {
		t.Fatalf("late Undo before reconcile = %q, %v", ack, err)
	}
	record := learningRecord(t, root, event)
	if record.Decision == nil || record.Decision.Kind != permlearn.Kind("remember") {
		t.Fatalf("late Undo decision = %+v", record.Decision)
	}
	if _, err := os.Stat(record.Question.SettingsPath); !os.IsNotExist(err) {
		t.Fatalf("late Undo wrote settings: %v", err)
	}
}

func TestLearningUndoDuringGraceWorksFromDone(t *testing.T) {
	f, root, event, post, claim := learningQuestion(t)
	startAskOwner(t, f)
	at := time.Now().UTC()
	if _, err := deliverLearningReply(t, f, post, "2", at, nostr.Event{}); err != nil {
		t.Fatal(err)
	}
	held := learningClaimState(t, f, claim.TaskRef)
	f.s.askTick(at.Add(time.Second))
	if _, err := deliverLearningReply(t, f, post, "undo", held.LearningAfter.Add(4*time.Second), nostr.Event{}); err != nil {
		t.Fatal(err)
	}
	record := learningRecord(t, root, event)
	if record.Decision == nil || record.Decision.Kind != permlearn.Kind("remember") || record.Decision.Applied {
		t.Fatalf("Undo decision = %+v", record.Decision)
	}
	if _, err := os.Stat(record.Question.SettingsPath); !os.IsNotExist(err) {
		t.Fatalf("Undo wrote settings: %v", err)
	}
	route, _ := f.s.channelRoute(machineChanA)
	dir := f.s.askDir(route.Name)
	mainClaims, err := readAskPosts(dir)
	if err != nil {
		t.Fatal(err)
	}
	doneClaims, err := readAskPosts(filepath.Join(dir, "done"))
	if err != nil {
		t.Fatal(err)
	}
	if len(mainClaims)+len(doneClaims) != 1 {
		t.Fatalf("Undo left duplicate claims: main=%d done=%d", len(mainClaims), len(doneClaims))
	}
}

func TestLearningLateResumeStartsFreshWindow(t *testing.T) {
	f, root, event, post, claim := learningQuestion(t)
	startAskOwner(t, f)
	at := time.Now().UTC()
	if _, err := deliverLearningReply(t, f, post, "2", at, nostr.Event{}); err != nil {
		t.Fatal(err)
	}
	held := learningClaimState(t, f, claim.TaskRef)
	late := held.LearningAfter.Add(time.Hour)
	reconcileLearningWriteForTest(t, f, root, event, late, false)
	f.s.askTick(late)
	learningSettingsAbsent(t, root, event)
	rearmed := learningClaimState(t, f, claim.TaskRef)
	if delta := rearmed.LearningAfter.Sub(late); delta != 15*time.Second {
		t.Fatalf("late-resume window = %s, want a fresh 15s", delta)
	}
	foundNotice := false
	for _, message := range f.agentMessages(machineChanA) {
		if strings.Contains(message.Content, "Undo still works") {
			foundNotice = true
		}
	}
	if !foundNotice {
		t.Fatal("late resume did not restore the owner's Undo notice")
	}
}

func TestLearningSleepGapRearmsBeforeCommit(t *testing.T) {
	f, root, event, post, claim := learningQuestion(t)
	startAskOwner(t, f)
	at := time.Now().UTC()
	if _, err := deliverLearningReply(t, f, post, "2", at, nostr.Event{}); err != nil {
		t.Fatal(err)
	}
	held := learningClaimState(t, f, claim.TaskRef)
	questionID := learningRecord(t, root, event).Question.ID
	now := held.LearningAfter.Add(learningWriteGrace + time.Minute)
	f.s.asks.holdChecks = map[string]time.Time{learningHoldKey(questionID, held): now.Add(-time.Minute)}
	reconcileLearningWriteForTest(t, f, root, event, now, false)
	rearmed := learningClaimState(t, f, claim.TaskRef)
	if !rearmed.LearningAfter.Equal(now.Add(learningWriteHold)) {
		t.Fatalf("sleep-gap window = %s, want %s", rearmed.LearningAfter, now.Add(learningWriteHold))
	}
	learningSettingsAbsent(t, root, event)
	f.s.askTick(now)
	foundNotice := false
	for _, message := range f.agentMessages(machineChanA) {
		if strings.Contains(message.Content, "Undo still works") {
			foundNotice = true
		}
	}
	if !foundNotice {
		t.Fatal("sleep-gap re-arm did not restore the Undo notice")
	}
	ack, err := deliverLearningReply(t, f, post, "undo", time.Now().UTC(), nostr.Event{})
	if err != nil || !strings.Contains(ack, "Undone") {
		t.Fatalf("Undo after sleep-gap re-arm = %q, %v", ack, err)
	}
	record := learningRecord(t, root, event)
	if record.Decision == nil || record.Decision.Kind != permlearn.Kind("remember") {
		t.Fatalf("sleep-gap Undo decision = %+v", record.Decision)
	}
	if _, err := os.Stat(record.Question.SettingsPath); !os.IsNotExist(err) {
		t.Fatalf("sleep-gap Undo wrote settings: %v", err)
	}
}

func TestLearningUndoCrashStateNotifiesWithoutClosing(t *testing.T) {
	f, root, event, _, claim := learningQuestion(t)
	record := learningRecord(t, root, event)
	now := time.Now().UTC()
	claim.Closing = true
	claim.Answer = &askAnswer{Label: "Remember only", Event: strings.Repeat("a", 64), At: now, Delivered: false}
	claim.LearningAfter = now.Add(15 * time.Second)
	claim.LearningFailed = true
	route, _ := f.s.channelRoute(machineChanA)
	if err := f.s.writeAskPostState(f.s.askDir(route.Name), record.Question.ID, claim); err != nil {
		t.Fatal(err)
	}
	f.s.askTick(now)
	learningSettingsAbsent(t, root, event)
	state := learningClaimState(t, f, claim.TaskRef)
	if state.LearningClosed || !state.LearningFailed {
		t.Fatalf("in-flight Undo became a phone close: %+v", state)
	}
	foundNotice := false
	for _, message := range f.agentMessages(machineChanA) {
		if message.Content == "Not recorded. Answer in the terminal." {
			foundNotice = true
		}
	}
	if !foundNotice {
		t.Fatal("in-flight Undo had no owner notice")
	}
}

func TestLearningCrashAfterApplyDoesNotRearmOrUndo(t *testing.T) {
	f, root, event, post, claim := learningQuestion(t)
	startAskOwner(t, f)
	at := time.Now().UTC()
	if _, err := deliverLearningReply(t, f, post, "2", at, nostr.Event{}); err != nil {
		t.Fatal(err)
	}
	held := learningClaimState(t, f, claim.TaskRef)
	questionID := learningRecord(t, root, event).Question.ID
	if err := permlearn.RecordPhoneDecision(root, questionID, held.Answer.MessageID, held.Answer.Event,
		held.Answer.Label, held.QuestionDigest, held.Answer.At); err != nil {
		t.Fatal(err)
	}
	if err := applyLearningAutoAllowEnabled(root, questionID, true); err != nil {
		t.Fatal(err)
	}
	held.LearningAfter = time.Now().UTC().Add(-time.Hour)
	writeLearningClaimForTest(t, f, questionID, held)
	f.s.asks.holdChecks = nil
	reconcileLearningWriteForTest(t, f, root, event, time.Now().UTC(), false)
	state := learningClaimState(t, f, claim.TaskRef)
	if !state.LearningRecorded || len(f.s.asks.holdNotices) != 0 {
		t.Fatalf("post-apply restart re-armed: %+v", state)
	}
	writeLearningClaimForTest(t, f, questionID, held)
	f.s.asks.holdChecks = nil
	ack, err := deliverLearningReply(t, f, post, "undo", time.Now().UTC(), nostr.Event{})
	if err != nil || !strings.Contains(ack, "Write already recorded") || strings.Contains(ack, "no settings rule was written") {
		t.Fatalf("post-apply Undo = %q, %v", ack, err)
	}
	record := learningRecord(t, root, event)
	if record.Decision == nil || record.Decision.Kind != permlearn.KindWrite || !record.Decision.Applied {
		t.Fatalf("post-apply decision = %+v", record.Decision)
	}
	if _, err := os.Stat(record.Question.SettingsPath); err != nil {
		t.Fatalf("post-apply settings = %v", err)
	}
}

func TestLearningAnswerReplaysKeepCommittedOutcome(t *testing.T) {
	t.Run("Undo", func(t *testing.T) {
		f, root, event, post, _ := learningQuestion(t)
		startAskOwner(t, f)
		at := time.Now().UTC()
		writeEvent := f.ownerSignedAt(t, machineChanA, "2", at, nostr.Tag{"e", post.ID.Hex(), "", "reply"})
		write := selectLearningReply(t, f, writeEvent)
		if _, err := f.s.deliverAsk(write); err != nil {
			t.Fatal(err)
		}
		held := learningClaimState(t, f, write.post.TaskRef)
		undoEvent := f.ownerSignedAt(t, machineChanA, "undo", held.LearningAfter.Add(time.Second), nostr.Tag{"e", post.ID.Hex(), "", "reply"})
		undo := selectLearningReply(t, f, undoEvent)
		if _, err := f.s.deliverAsk(undo); err != nil {
			t.Fatal(err)
		}
		before := learningRecord(t, root, event)
		if _, err := f.s.deliverAsk(write); err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.deliverAsk(undo); err != nil {
			t.Fatal(err)
		}
		after := learningRecord(t, root, event)
		if after.Decision == nil || after.Decision.Kind != permlearn.Kind("remember") || len(inboxPrompts(t, root.Base())) != 2 {
			t.Fatalf("replays changed Undo outcome: before=%+v after=%+v", before.Decision, after.Decision)
		}
		if _, err := os.Stat(after.Question.SettingsPath); !os.IsNotExist(err) {
			t.Fatalf("replays wrote settings: %v", err)
		}
	})
	t.Run("commit", func(t *testing.T) {
		f, root, event, post, _ := learningQuestion(t)
		startAskOwner(t, f)
		at := time.Now().UTC()
		writeEvent := f.ownerSignedAt(t, machineChanA, "2", at, nostr.Tag{"e", post.ID.Hex(), "", "reply"})
		write := selectLearningReply(t, f, writeEvent)
		if _, err := f.s.deliverAsk(write); err != nil {
			t.Fatal(err)
		}
		held := learningClaimState(t, f, write.post.TaskRef)
		advanceLearningWriteCommit(t, f, root, event, held)
		record := learningRecord(t, root, event)
		before, err := os.ReadFile(record.Question.SettingsPath)
		if err != nil {
			t.Fatal(err)
		}
		undoEvent := f.ownerSignedAt(t, machineChanA, "undo", held.LearningAfter.Add(learningWriteGrace+time.Second), nostr.Tag{"e", post.ID.Hex(), "", "reply"})
		if _, err := f.s.deliverAsk(selectLearningReply(t, f, undoEvent)); err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.deliverAsk(write); err != nil {
			t.Fatal(err)
		}
		after, err := os.ReadFile(record.Question.SettingsPath)
		if err != nil || string(before) != string(after) || len(inboxPrompts(t, root.Base())) != 1 {
			t.Fatalf("late Undo or replay changed commit: answers=%d err=%v", len(inboxPrompts(t, root.Base())), err)
		}
	})
}

func TestLearningUndoAndCommitSerialize(t *testing.T) {
	f, root, event, post, claim := learningQuestion(t)
	startAskOwner(t, f)
	at := time.Now().UTC()
	if _, err := deliverLearningReply(t, f, post, "2", at, nostr.Event{}); err != nil {
		t.Fatal(err)
	}
	held := learningClaimState(t, f, claim.TaskRef)
	commitAt := held.LearningAfter.Add(learningWriteGrace)
	for now := held.Answer.At; now.Before(commitAt.Add(-machineScanInterval)); now = now.Add(machineScanInterval) {
		reconcileLearningWriteForTest(t, f, root, event, now, false)
	}
	undoEvent := f.ownerSignedAt(t, machineChanA, "undo", commitAt, nostr.Tag{"e", post.ID.Hex(), "", "reply"})
	undo := selectLearningReply(t, f, undoEvent)
	questionID := learningRecord(t, root, event).Question.ID
	route, _ := f.s.channelRoute(machineChanA)
	dir := f.s.askDir(route.Name)
	start := make(chan struct{})
	undoAck := make(chan string, 1)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		ack, _ := f.s.deliverAsk(undo)
		undoAck <- ack
	}()
	go func() {
		defer wg.Done()
		<-start
		f.s.asks.mu.Lock()
		defer f.s.asks.mu.Unlock()
		for _, candidate := range []string{dir, filepath.Join(dir, "done")} {
			if _, found, err := readAskPost(candidate, questionID); err == nil && found {
				f.s.reconcileLearningAskLockedWithConsent(candidate, questionID, commitAt, true)
				return
			}
		}
	}()
	close(start)
	wg.Wait()
	ack := <-undoAck
	record := learningRecord(t, root, event)
	if record.Decision == nil {
		t.Fatal("same-tick race left no committed outcome")
	}
	switch record.Decision.Kind {
	case permlearn.KindWrite:
		if !record.Decision.Applied {
			t.Fatalf("commit won without verifying settings: %+v", record.Decision)
		}
		if strings.Contains(ack, "Undone") {
			t.Fatalf("write won but the owner was told %q", ack)
		}
	case permlearn.Kind("remember"):
		if _, err := os.Stat(record.Question.SettingsPath); !os.IsNotExist(err) {
			t.Fatalf("Undo won and still wrote settings: %v", err)
		}
		if !strings.Contains(ack, "Undone") {
			t.Fatalf("Undo won but the owner was told %q", ack)
		}
	default:
		t.Fatalf("unexpected race outcome: %+v", record.Decision)
	}
}

func TestLearningTerminalBlockPreemptsWriteHold(t *testing.T) {
	f, root, event, post, claim := learningQuestion(t)
	startAskOwner(t, f)
	at := time.Now().UTC()
	if _, err := deliverLearningReply(t, f, post, "2", at, nostr.Event{}); err != nil {
		t.Fatal(err)
	}
	held := learningClaimState(t, f, claim.TaskRef)
	record := learningRecord(t, root, event)
	store := permlearn.StoreFromRoot(root)
	if err := store.Record(permlearn.Decision{Key: record.Key, Kind: permlearn.KindBlock,
		At: at.Add(time.Second), Proof: permlearn.OwnerProof{Channel: "terminal"}}); err != nil {
		t.Fatal(err)
	}
	reconcileLearningWriteForTest(t, f, root, event, held.Answer.At, false)
	reconcileLearningWriteForTest(t, f, root, event, held.Answer.At.Add(12*time.Second), false)
	reconcileLearningWriteForTest(t, f, root, event, held.LearningAfter.Add(learningWriteGrace), false)
	record = learningRecord(t, root, event)
	if record.Decision == nil || record.Decision.Kind != permlearn.KindBlock || record.Decision.Proof.Channel != "terminal" {
		t.Fatalf("terminal decision = %+v", record.Decision)
	}
	if _, err := os.Stat(record.Question.SettingsPath); !os.IsNotExist(err) {
		t.Fatalf("terminal preemption wrote settings: %v", err)
	}
}

func TestLearningRecordedWriteWithoutHoldDoesNotApply(t *testing.T) {
	f, root, event, _, claim := learningQuestion(t)
	record := learningRecord(t, root, event)
	now := time.Now().UTC()
	claim.Answer = &askAnswer{Label: permlearn.WriteDecisionLabel(), Event: strings.Repeat("b", 64),
		MessageID: "2026-12-17T00-00-00.000Z_pid1_abcdef12", At: now, Delivered: true}
	claim.LearningAfter = time.Time{}
	claim.LearningRecorded = false
	route, _ := f.s.channelRoute(machineChanA)
	if err := f.s.writeAskPostState(f.s.askDir(route.Name), record.Question.ID, claim); err != nil {
		t.Fatal(err)
	}
	if err := permlearn.RecordPhoneDecision(root, record.Question.ID, claim.Answer.MessageID, claim.Answer.Event,
		claim.Answer.Label, claim.QuestionDigest, now); err != nil {
		t.Fatal(err)
	}
	reconcileLearningWriteForTest(t, f, root, event, now, false)
	record = learningRecord(t, root, event)
	if record.Decision == nil || record.Decision.Applied || record.Decision.RuleWritePending {
		t.Fatalf("holdless write applied: %+v", record.Decision)
	}
	if _, err := os.Stat(record.Question.SettingsPath); !os.IsNotExist(err) {
		t.Fatalf("holdless write created settings: %v", err)
	}
}

func TestLearningDenyNeedsTwoDistinctSignedEvents(t *testing.T) {
	f, root, event, post, claim := learningQuestion(t)
	startAskOwner(t, f)
	at := time.Now().UTC()
	firstEvent := f.ownerSignedAt(t, machineChanA, "3", at, nostr.Tag{"e", post.ID.Hex(), "", "reply"})
	firstReply := selectLearningReply(t, f, firstEvent)
	ack, err := f.s.deliverAsk(firstReply)
	if err != nil || !strings.Contains(ack, "Confirm") {
		t.Fatalf("first Deny acknowledgement = %q, %v", ack, err)
	}
	learningSettingsAbsent(t, root, event)
	first := learningClaimState(t, f, claim.TaskRef)
	if first.Answer != nil {
		t.Fatalf("first Deny was stored as an uncertain answer: %+v", first.Answer)
	}
	if ack, err := f.s.deliverAsk(firstReply); err != nil || !strings.Contains(ack, "not confirmed") {
		t.Fatalf("duplicate Deny event = %q, %v", ack, err)
	}
	learningSettingsAbsent(t, root, event)
	notice := f.s.posts.Send(context.Background(), buzzop.Message{Key: finalKey(firstEvent.ID.Hex()), Channel: machineChanA, Content: learningDenyConfirmText})
	if notice.EventID == "" {
		t.Fatal("confirmation notice has no event id")
	}
	secondEvent := f.ownerSignedAt(t, machineChanA, "3", at.Add(time.Second), nostr.Tag{"e", notice.EventID, "", "reply"})
	if ack, err := f.s.deliverAsk(selectLearningReply(t, f, secondEvent)); err != nil || ack != "Answered." {
		t.Fatalf("second Deny = %q, %v", ack, err)
	}
	record := learningRecord(t, root, event)
	if record.Decision == nil || record.Decision.Kind != permlearn.KindBlock {
		t.Fatalf("confirmed Deny = %+v", record.Decision)
	}
}

func TestLearningDenyExpiryRejectsOldConfirmation(t *testing.T) {
	f, root, event, post, claim := learningQuestion(t)
	startAskOwner(t, f)
	at := time.Now().UTC()
	firstEvent := f.ownerSignedAt(t, machineChanA, "3", at, nostr.Tag{"e", post.ID.Hex(), "", "reply"})
	if _, err := f.s.deliverAsk(selectLearningReply(t, f, firstEvent)); err != nil {
		t.Fatal(err)
	}
	oldNotice := f.s.posts.Send(context.Background(), buzzop.Message{Key: finalKey(firstEvent.ID.Hex()), Channel: machineChanA, Content: learningDenyConfirmText})
	key := learningDenyKey(learningRecord(t, root, event).Question.ID, learningClaimState(t, f, claim.TaskRef))
	f.s.asks.mu.Lock()
	arm := f.s.asks.denyArms[key]
	arm.at = time.Now().Add(-2 * learningDenyArmLifetime)
	f.s.asks.denyArms[key] = arm
	f.s.asks.mu.Unlock()
	secondEvent := f.ownerSignedAt(t, machineChanA, "3", at.Add(time.Second), nostr.Tag{"e", post.ID.Hex(), "", "reply"})
	if _, err := f.s.deliverAsk(selectLearningReply(t, f, secondEvent)); err != nil {
		t.Fatal(err)
	}
	staleEvent := f.ownerSignedAt(t, machineChanA, "3", at.Add(2*time.Second), nostr.Tag{"e", oldNotice.EventID, "", "reply"})
	if _, ok := f.s.askReplyOf(ownerMsg{channel: machineChanA, event: staleEvent}); ok {
		t.Fatal("expired confirmation notice resolved to the new Deny arm")
	}
	learningSettingsAbsent(t, root, event)
	ack, err := deliverLearningReply(t, f, post, "3", at.Add(3*time.Second), nostr.Event{})
	if err != nil || !strings.Contains(ack, "not confirmed") {
		t.Fatalf("direct Deny without the new notice = %q, %v", ack, err)
	}
	learningSettingsAbsent(t, root, event)
}

func TestLearningDenyRestartNeedsTwoNewTaps(t *testing.T) {
	f, root, event, post, _ := learningQuestion(t)
	startAskOwner(t, f)
	at := time.Now().UTC()
	if _, err := deliverLearningReply(t, f, post, "3", at, nostr.Event{}); err != nil {
		t.Fatal(err)
	}
	f.s.asks.mu.Lock()
	f.s.asks.denyArms = nil
	f.s.asks.mu.Unlock()
	if ack, err := deliverLearningReply(t, f, post, "3", at.Add(time.Second), nostr.Event{}); err != nil || !strings.Contains(ack, "Confirm") {
		t.Fatalf("post-restart first Deny = %q, %v", ack, err)
	}
	learningSettingsAbsent(t, root, event)
	if answers := inboxPrompts(t, root.Base()); len(answers) != 0 {
		t.Fatalf("post-restart Deny sent %d answers", len(answers))
	}
}
