package machineagent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fiatjaf.com/nostr"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	amqlock "github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzop"
)

type learningMentionPosts struct {
	posts
	mention string
}

func (p *learningMentionPosts) Send(ctx context.Context, message buzzop.Message) buzzop.Result {
	if message.Mention != "" {
		p.mention = message.Mention
	}
	return p.posts.Send(ctx, message)
}

func learningRecord(t *testing.T, root *fsq.DeliveryRoot, event permlearn.Event) permlearn.PatternState {
	t.Helper()
	data, err := root.ReadFile("extensions/permlearn/state.json")
	if err != nil {
		t.Fatal(err)
	}
	var state struct {
		Records map[string]permlearn.PatternState `json:"records"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	record, ok := state.Records[string(permlearn.Key(event))]
	if !ok {
		t.Fatal("learning record is missing")
	}
	return record
}

func learningQuestion(t *testing.T) (*standaloneFixture, *fsq.DeliveryRoot, permlearn.Event, nostr.Event, askPost) {
	f := standalone(t)
	binding := liveSession(t, "alpha")
	activeChannel(t, f.s, binding, machineChanA)
	f.groupState(t, machineChanA)
	if err := fsq.EnsureAgentDirs(binding.Root, binding.Handle); err != nil {
		t.Fatal(err)
	}
	root, err := openLearningRoot(binding.Root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	now := time.Now().UTC()
	event := permlearn.Event{ProjectID: strings.Repeat("1", 64), Tool: "rg", Part: "rg --count", Shape: "rg --count",
		Denied: true, Risk: permlearn.RiskOther, Reason: "other:rg", At: now}
	if _, err := permlearn.RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	mention := &learningMentionPosts{posts: f.s.posts}
	f.s.posts = mention
	if err := permlearn.Publish(root, binding.Handle, event, now); err != nil {
		t.Fatal(err)
	}
	f.s.askTick(now)
	messages := f.agentMessages(machineChanA)
	if len(messages) != 1 {
		t.Fatalf("phone questions = %d", len(messages))
	}
	if mention.mention != f.s.id.Owner {
		t.Fatalf("phone mention = %q", mention.mention)
	}
	record := learningRecord(t, root, event)
	route, ok := f.s.channelRoute(machineChanA)
	if !ok {
		t.Fatal("ask route is missing")
	}
	claim, found, err := readAskPost(f.s.askDir(route.Name), record.Question.ID)
	if err != nil || !found {
		t.Fatalf("ask claim = %t, %v", found, err)
	}
	return f, root, event, messages[0], claim
}

func TestLearningQuestionSignedAnswerRecordsProof(t *testing.T) {
	f, root, event, post, _ := learningQuestion(t)
	startAskOwner(t, f)
	replyToDecisionPost(t, f, post, "1", time.Now())
	record := learningRecord(t, root, event)
	if record.Decision == nil {
		t.Fatalf("decision = %+v", record.Decision)
	}
	decision := record.Decision
	if decision.Kind != permlearn.KindAllow || decision.Applied || decision.Proof.Channel != "buzz" ||
		decision.Proof.EventID == "" || decision.Proof.AnswerMessageID == "" || decision.Proof.QuestionDigest == "" {
		t.Fatalf("decision proof = %+v", decision)
	}
	if answers := inboxPrompts(t, root.Base()); len(answers) != 1 {
		t.Fatalf("answers = %d", len(answers))
	}
}

func TestLearningQuestionOtherSenderChangesNothing(t *testing.T) {
	f, root, event, post, _ := learningQuestion(t)
	startAskOwner(t, f)
	evt := signedBy(t, nostr.Generate(), "1", machineChanA, nostr.Tag{"e", post.ID.Hex(), "", "reply"})
	waitClosed(t, f.s.Owner(buzzop.Inbound{Channel: machineChanA, Event: evt}))
	record := learningRecord(t, root, event)
	if record.Decision != nil {
		t.Fatalf("other sender decision = %+v", record.Decision)
	}
	if answers := inboxPrompts(t, root.Base()); len(answers) != 0 {
		t.Fatalf("other sender answers = %d", len(answers))
	}
}

func TestLearningQuestionLockRetriesEndWithOneTerminalNotice(t *testing.T) {
	f, root, event, post, claim := learningQuestion(t)
	held, err := root.OpenLockFile("extensions/permlearn", "state.lock", 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	locked, err := amqlock.TryLock(held)
	if err != nil || !locked {
		t.Fatalf("learning lock = %t, %v", locked, err)
	}
	defer func() { _ = amqlock.Unlock(held) }()
	startAskOwner(t, f)
	replyToDecisionPost(t, f, post, "4", time.Now())
	now := time.Now()
	f.s.askTick(now.Add(learningRecordBackoff))
	f.s.askTick(now.Add(2 * learningRecordBackoff))
	route, _ := f.s.channelRoute(machineChanA)
	record := learningRecord(t, root, event)
	if record.Decision != nil {
		t.Fatalf("failed answer was recorded: %+v", record.Decision)
	}
	dir := f.s.askDir(route.Name)
	claims, err := readAskPosts(dir)
	if err != nil {
		t.Fatal(err)
	}
	done, err := readAskPosts(filepath.Join(dir, "done"))
	if err != nil {
		t.Fatal(err)
	}
	for id, candidate := range done {
		claims[id] = candidate
	}
	var state askPost
	for _, candidate := range claims {
		if candidate.TaskRef == claim.TaskRef {
			state = candidate
		}
	}
	if state.LearningAttempts != learningRecordMaxAttempts || !state.LearningFailed || !state.LearningNotice {
		t.Fatalf("retry state = %+v", state)
	}
	notices := 0
	for _, message := range f.agentMessages(machineChanA) {
		if message.Content == "Not recorded. Answer in the terminal." {
			notices++
		}
	}
	if notices != 1 {
		t.Fatalf("terminal notices = %d", notices)
	}
	if answers := inboxPrompts(t, root.Base()); len(answers) != 1 {
		t.Fatalf("retry delivered another answer: %d", len(answers))
	}
	f.s.askTick(now.Add(3 * learningRecordBackoff))
	noticesAfter := 0
	for _, message := range f.agentMessages(machineChanA) {
		if message.Content == "Not recorded. Answer in the terminal." {
			noticesAfter++
		}
	}
	if noticesAfter != 1 {
		t.Fatalf("terminal notices after retry = %d", noticesAfter)
	}
}

func TestLearningQuestionExpirySuppressesForSevenDays(t *testing.T) {
	f, root, event, _, _ := learningQuestion(t)
	record := learningRecord(t, root, event)
	route, _ := f.s.channelRoute(machineChanA)
	claims, err := readAskPosts(f.s.askDir(route.Name))
	if err != nil {
		t.Fatal(err)
	}
	claim := claims[record.Question.ID]
	if err := os.Remove(filepath.Join(fsq.AgentInboxNew(claim.Root, "user"), record.Question.ID+".md")); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	f.s.askTick(now)
	record = learningRecord(t, root, event)
	if record.Published || !record.SuppressUntil.Equal(now.Add(permlearn.ReaskDelay)) {
		t.Fatalf("expired record = %+v", record)
	}
}
