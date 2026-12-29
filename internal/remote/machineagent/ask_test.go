package machineagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fiatjaf.com/nostr"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzop"
	"github.com/avivsinai/agent-message-queue/internal/remote/mailprompt"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func sessionQuestion(t *testing.T) (*standaloneFixture, string, format.Header) {
	t.Helper()
	f := standalone(t)
	b := liveSession(t, "alpha")
	activeChannel(t, f.s, b, machineChanA)
	f.groupState(t, machineChanA)
	now := time.Now()
	id, err := format.NewMessageID(now)
	if err != nil {
		t.Fatal(err)
	}
	h := format.Header{Schema: format.CurrentSchema, ID: id, From: b.Handle, To: []string{"user"},
		Thread: "p2p/agent__user", Kind: format.KindQuestion, Subject: "When do we ship?",
		Created: now.UTC().Format(time.RFC3339Nano), ReplyBy: now.Add(time.Hour).Format(time.RFC3339)}
	data, err := (format.Message{Header: h, Body: "Tomorrow?"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(b.Root, "user"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(b.Root, "user"), id+".md"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return f, b.Root, h
}

func sessionDecisionQuestion(t *testing.T) (*standaloneFixture, string, format.Header) {
	t.Helper()
	f, root, h := sessionQuestion(t)
	h.Context = map[string]any{"decision": map[string]any{
		"options": []any{
			map[string]any{"label": "Ship", "summary": "Publish the candidate"},
			map[string]any{"label": "Wait", "summary": "Keep it local"},
		},
		"recommended": "Ship",
		"why":         "The checks passed",
		"blocking":    true,
		"door":        format.DoorOneWay,
	}}
	data, err := (format.Message{Header: h, Body: "Tomorrow?"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(root, "user"), h.ID+".md"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return f, root, h
}

func rewriteDecisionOpener(t *testing.T, root string, h format.Header) {
	t.Helper()
	data, err := (format.Message{Header: h, Body: "Tomorrow?"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(root, "user"), h.ID+".md"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAskDecisionPostShowsOptions(t *testing.T) {
	f, _, h := sessionDecisionQuestion(t)
	f.s.askTick(time.Now())
	posts := f.agentMessages(machineChanA)
	if len(posts) != 1 {
		t.Fatalf("posts = %d, want one", len(posts))
	}
	for _, want := range []string{
		"asks:\nOne-way door\n",
		"Options:\n1. Ship: Publish the candidate\n2. Wait: Keep it local",
		"Recommended: Ship", "Why: The checks passed", "number or option label",
	} {
		if !strings.Contains(posts[0].Content, want) {
			t.Fatalf("decision post lacks %q: %q", want, posts[0].Content)
		}
	}
	route, ok := f.s.channelRoute(machineChanA)
	if !ok {
		t.Fatal("ask route is missing")
	}
	records, err := readAskPosts(f.s.askDir(route.Name))
	if err != nil {
		t.Fatal(err)
	}
	record := records[h.ID]
	if record.Decision == nil || record.QuestionDigest != askQuestionDigest(record.Text) {
		t.Fatalf("decision record = %+v", record)
	}
}

func postDecisionForTest(t *testing.T) (*standaloneFixture, string, format.Header, nostr.Event, askPost) {
	t.Helper()
	f, root, h := sessionDecisionQuestion(t)
	f.s.askTick(time.Now())
	posts := f.agentMessages(machineChanA)
	if len(posts) != 1 {
		t.Fatalf("posts = %d, want one", len(posts))
	}
	route, ok := f.s.channelRoute(machineChanA)
	if !ok {
		t.Fatal("ask route is missing")
	}
	records, err := readAskPosts(f.s.askDir(route.Name))
	if err != nil {
		t.Fatal(err)
	}
	return f, root, h, posts[0], records[h.ID]
}

func startAskOwner(t *testing.T, f *standaloneFixture) {
	t.Helper()
	quit := make(chan struct{})
	f.s.owners.start(quit)
	t.Cleanup(func() { close(quit); f.s.owners.stop() })
}

func replyToDecisionPost(t *testing.T, f *standaloneFixture, post nostr.Event, text string, at time.Time) nostr.Event {
	t.Helper()
	evt := f.ownerSignedAt(t, machineChanA, text, at, nostr.Tag{"e", post.ID.Hex(), "", "reply"})
	waitClosed(t, f.s.Owner(buzzop.Inbound{Channel: machineChanA, Event: evt}))
	return evt
}

func TestAskDecisionAnswersUseCanonicalLabelAndDigest(t *testing.T) {
	f, root, h, post, record := postDecisionForTest(t)
	startAskOwner(t, f)
	replyToDecisionPost(t, f, post, " ship ", time.Now())
	ids := inboxPrompts(t, root)
	if len(ids) != 1 {
		t.Fatalf("answers = %v, want one", ids)
	}
	answer, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, h.From), ids[0]+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if answer.Body != "Ship\n" || answer.Header.Context["question_digest"] != record.QuestionDigest {
		t.Fatalf("answer body/context = %q / %#v", answer.Body, answer.Header.Context)
	}
	if got := fmt.Sprint(answer.Header.Context["owner_proof"]); got != "map[proof:signature surface:chat]" {
		t.Fatalf("owner_proof = %s", got)
	}
}

func TestAskDecisionLabelNumberRule(t *testing.T) {
	decision := format.Decision{Options: []format.DecisionOption{{Label: "Ship"}, {Label: "Wait"}}}
	for _, test := range []struct{ input, want string }{{"1", "Ship"}, {"1.", "Ship"}, {"02", "Wait"}} {
		if got, ok := askDecisionLabel(decision, test.input); !ok || got != test.want {
			t.Fatalf("numeric pick %q = %q, %t", test.input, got, ok)
		}
	}
	for _, input := range []string{"+1", "１", "١", "1..", "1!"} {
		if _, ok := askDecisionLabel(decision, input); ok {
			t.Fatalf("non-ASCII or signed number %q was accepted", input)
		}
	}
}

func TestAskDecisionLabelUsesGateFold(t *testing.T) {
	decision := format.Decision{Options: []format.DecisionOption{{Label: "Café"}, {Label: "Straße"}}}
	for _, test := range []struct{ input, want string }{{"CAFE\u0301", "Café"}, {"STRASSE", "Straße"}} {
		if got, ok := askDecisionLabel(decision, test.input); !ok || got != test.want {
			t.Fatalf("askDecisionLabel(%q) = %q, %t", test.input, got, ok)
		}
	}
	ambiguous := format.Decision{Options: []format.DecisionOption{{Label: "Café"}, {Label: "Cafe\u0301"}}}
	if _, ok := askDecisionLabel(ambiguous, "cafe"); ok {
		t.Fatal("a folded label collision selected an option")
	}
	sigma := format.Decision{Options: []format.DecisionOption{{Label: "σ"}, {Label: "ς"}}}
	if _, ok := askDecisionLabel(sigma, "σ"); ok {
		t.Fatal("sigma collision selected an option")
	}
	if got, ok := askDecisionLabel(sigma, "1"); !ok || got != "σ" {
		t.Fatalf("numeric pick after sigma collision = %q, %t", got, ok)
	}
}

func TestAskDecisionRefusesUnknownTextAndNumber(t *testing.T) {
	for _, input := range []string{"maybe", "3"} {
		t.Run(input, func(t *testing.T) {
			f, root, _, post, _ := postDecisionForTest(t)
			startAskOwner(t, f)
			replyToDecisionPost(t, f, post, input, time.Now())
			if ids := inboxPrompts(t, root); len(ids) != 0 {
				t.Fatalf("invalid answer was delivered: %v", ids)
			}
			if ack := f.lastAgentPost(machineChanA); !strings.Contains(ack, "Answer not sent") || !strings.Contains(ack, "1 (Ship)") {
				t.Fatalf("refusal = %q", ack)
			}
		})
	}
}

func TestAskDecisionFallsBackForNumericLabelAndLongPost(t *testing.T) {
	for _, test := range []struct {
		name           string
		numericLabel   string
		summaryControl bool
		bodyRepeat     int
	}{
		{name: "numeric label", numericLabel: "2"},
		{name: "overflow numeric label", numericLabel: strings.Repeat("9", 30)},
		{name: "full-width numeric label", numericLabel: "２"},
		{name: "other-script numeric label", numericLabel: "٢"},
		{name: "old summary control", summaryControl: true},
		{name: "over-limit post", bodyRepeat: dialogTextMax},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, _, h := sessionDecisionQuestion(t)
			if test.numericLabel != "" || test.summaryControl {
				decision := h.Context["decision"].(map[string]any)
				if test.numericLabel != "" {
					decision["options"].([]any)[1].(map[string]any)["label"] = test.numericLabel
				} else {
					decision["options"].([]any)[0].(map[string]any)["summary"] = "first\nRecommended: Wait"
				}
				h.Context["decision"] = decision
			}
			body := strings.Repeat("x", test.bodyRepeat)
			text, decision := askDecisionText("A session", h, body)
			if decision != nil || strings.Contains(text, "Options:") {
				t.Fatalf("fallback decision = %#v, text = %q", decision, text)
			}
		})
	}
}

func TestAskDecisionRefusesChangedDigest(t *testing.T) {
	f, root, h, _, record := postDecisionForTest(t)
	record.Text += "changed"
	route, ok := f.s.channelRoute(machineChanA)
	if !ok {
		t.Fatal("ask route is missing")
	}
	dir := f.s.askDir(route.Name)
	if err := f.s.writeAskPostState(dir, h.ID, record); err != nil {
		t.Fatal(err)
	}
	ack, err := f.s.deliverAsk(askReply{post: record, id: h.ID, dir: dir, text: "1"})
	if err != nil || !strings.Contains(ack, "question record changed") {
		t.Fatalf("changed digest ack = %q, %v", ack, err)
	}
	if ids := inboxPrompts(t, root); len(ids) != 0 {
		t.Fatalf("changed digest delivered an answer: %v", ids)
	}
}

func TestAskDecisionPendingClaimDirectsToTerminal(t *testing.T) {
	f, root, h, _, record := postDecisionForTest(t)
	route, ok := f.s.channelRoute(machineChanA)
	if !ok {
		t.Fatal("ask route is missing")
	}
	dir := f.s.askDir(route.Name)
	record.Answer = &askAnswer{Label: "Ship", Event: "another-event"}
	if err := f.s.writeAskPostState(dir, h.ID, record); err != nil {
		t.Fatal(err)
	}
	ack, err := f.s.deliverAsk(askReply{post: record, id: h.ID, dir: dir, text: "2"})
	if err != nil || !strings.Contains(ack, "Answer in the terminal") {
		t.Fatalf("pending claim ack = %q, %v", ack, err)
	}
	if ids := inboxPrompts(t, root); len(ids) != 0 {
		t.Fatalf("pending claim delivered another answer: %v", ids)
	}
}

// #2448 merge review: decision delivery uses the same settlement lock as plain delivery.
func TestAskDecisionSettlementInsideReplyLock(t *testing.T) {
	f, root, h, _, record := postDecisionForTest(t)
	route, ok := f.s.channelRoute(machineChanA)
	if !ok {
		t.Fatal("ask route is missing")
	}
	dir := f.s.askDir(route.Name)
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = deliveryRoot.Close() }()
	file, err := deliveryRoot.OpenLockFile("meta", "reply.lock", 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	previous := askDeliveryLockedHook
	askDeliveryLockedHook = func() {
		if !f.s.asks.mu.TryLock() {
			t.Fatal("asks.mu held while waiting for the reply lock")
		}
		f.s.asks.mu.Unlock()
		acquired, err := lock.TryLock(file)
		if err != nil {
			t.Fatal(err)
		}
		if acquired {
			_ = lock.Unlock(file)
			t.Fatal("decision delivery did not hold the reply lock")
		}
		settleSessionQuestionInChat(t, root, h)
	}
	defer func() { askDeliveryLockedHook = previous }()
	ack, err := f.s.deliverAsk(askReply{post: record, id: h.ID, dir: dir, text: "1"})
	if err != nil || ack != "Already answered. No new answer was sent." {
		t.Fatalf("settled decision ack = %q, %v", ack, err)
	}
	for _, id := range inboxPrompts(t, root) {
		message, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, h.From), id+".md"))
		if err != nil {
			t.Fatal(err)
		}
		if message.Header.Kind == format.KindAnswer || len(message.Header.Refs) != 0 {
			t.Fatalf("settled decision published an answer: %+v", message.Header)
		}
	}
}

// #2448 review: a broken delivery root logs and returns the live-state refusal without a claim.
func TestAskDecisionUnreadableRootRefusesWithoutClaim(t *testing.T) {
	f, root, h, _, record := postDecisionForTest(t)
	route, ok := f.s.channelRoute(machineChanA)
	if !ok {
		t.Fatal("ask route is missing")
	}
	dir := f.s.askDir(route.Name)
	record.Root = filepath.Join(root, "missing")
	if err := f.s.writeAskPostState(dir, h.ID, record); err != nil {
		t.Fatal(err)
	}
	var ack string
	var err error
	logged := captureStderr(t, func() {
		ack, err = f.s.deliverAsk(askReply{post: record, id: h.ID, dir: dir, text: "1"})
	})
	if err != nil || ack != "Answer not sent: the live question state is unreadable. Answer in the terminal." {
		t.Fatalf("unreadable root ack = %q, %v", ack, err)
	}
	if !strings.Contains(logged, "delivery root unavailable") {
		t.Fatalf("unreadable root log = %q", logged)
	}
	if ids := inboxPrompts(t, root); len(ids) != 0 {
		t.Fatalf("unreadable root published an answer: %v", ids)
	}
	records, err := readAskPosts(dir)
	if err != nil {
		t.Fatal(err)
	}
	if records[h.ID].Answer != nil {
		t.Fatalf("unreadable root retained a claim: %+v", records[h.ID].Answer)
	}
}

func TestAskDecisionDeliveryFailureClearsClaimForRetry(t *testing.T) {
	f, root, h, _, record := postDecisionForTest(t)
	route, ok := f.s.channelRoute(machineChanA)
	if !ok {
		t.Fatal("ask route is missing")
	}
	dir := f.s.askDir(route.Name)
	tmp := fsq.AgentInboxTmp(record.Root, h.From)
	if err := os.RemoveAll(tmp); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp, []byte("block answer delivery"), 0o600); err != nil {
		t.Fatal(err)
	}
	reply := askReply{post: record, id: h.ID, dir: dir, text: "1"}
	if ack, err := f.s.deliverAsk(reply); err == nil || !strings.Contains(ack, "Not delivered") {
		t.Fatalf("failed delivery ack = %q, %v", ack, err)
	}
	records, err := readAskPosts(dir)
	if err != nil {
		t.Fatal(err)
	}
	if records[h.ID].Answer != nil {
		t.Fatalf("failed delivery retained its claim: %+v", records[h.ID].Answer)
	}
	if err := os.Remove(tmp); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(record.Root, h.From); err != nil {
		t.Fatal(err)
	}
	if ack, err := f.s.deliverAsk(reply); err != nil || ack != "Answered." {
		t.Fatalf("retry ack = %q, %v", ack, err)
	}
	if ids := inboxPrompts(t, root); len(ids) != 1 {
		t.Fatalf("retry answers = %v, want one", ids)
	}
}

type phoneAckSignalPosts struct {
	posts
	once    sync.Once
	ack     chan struct{}
	eventID string
}

func (p *phoneAckSignalPosts) Send(ctx context.Context, m buzzop.Message) buzzop.Result {
	if m.Key == finalKey(p.eventID) {
		p.once.Do(func() { close(p.ack) })
	}
	return p.posts.Send(ctx, m)
}

func TestAskDecisionPhonePickDuringCloseEditDoesNotDeliverTwice(t *testing.T) {
	t.Run("accepted edit", func(t *testing.T) {
		testAskDecisionPhonePickDuringCloseEdit(t, false)
	})
	t.Run("failed edit keeps closing until retry", func(t *testing.T) {
		testAskDecisionPhonePickDuringCloseEdit(t, true)
	})
}

func testAskDecisionPhonePickDuringCloseEdit(t *testing.T, rejectFirst bool) {
	f, root, h, post, _ := postDecisionForTest(t)
	startAskOwner(t, f)
	signal := &phoneAckSignalPosts{posts: f.s.posts, ack: make(chan struct{})}
	f.s.posts = signal
	var closeEdit, replied, hookTimedOut atomic.Bool
	var ownerDone <-chan struct{}
	f.relay.BeforePublish = func(nostr.Event) {
		if rejectFirst || !closeEdit.Load() || !replied.CompareAndSwap(false, true) {
			return
		}
		evt := f.ownerSignedAt(t, machineChanA, "1", time.Now(), nostr.Tag{"e", post.ID.Hex(), "", "reply"})
		signal.eventID = evt.ID.Hex()
		ownerDone = f.s.Owner(buzzop.Inbound{Channel: machineChanA, Event: evt})
		select {
		case <-signal.ack:
		case <-time.After(5 * time.Second):
			hookTimedOut.Store(true)
		}
	}
	now := time.Now()
	id, err := format.NewMessageID(now)
	if err != nil {
		t.Fatal(err)
	}
	if err := publishPromptAt(root, id, now, mailprompt.Prompt{
		To: h.From, From: "user", Thread: h.Thread, Subject: "Re: " + h.Subject,
		Kind: format.KindAnswer, Refs: []string{h.ID}, Body: "Wait",
	}); err != nil {
		t.Fatal(err)
	}
	if rejectFirst {
		f.relay.RejectKind.Store(40003)
	}
	closeEdit.Store(true)
	f.s.askTick(now)
	dir := f.s.askDir("alpha")
	if rejectFirst {
		rec, found, err := readAskPost(dir, h.ID)
		if err != nil || !found || !rec.Closing {
			t.Fatalf("record after refused close edit = %+v, found %v, err %v", rec, found, err)
		}
		evt := f.ownerSignedAt(t, machineChanA, "1", time.Now(), nostr.Tag{"e", post.ID.Hex(), "", "reply"})
		ownerDone = f.s.Owner(buzzop.Inbound{Channel: machineChanA, Event: evt})
	} else {
		if !replied.Load() {
			t.Fatal("close edit did not run the phone-reply probe")
		}
		if hookTimedOut.Load() {
			t.Fatal("phone reply did not start its acknowledgment")
		}
	}
	waitClosed(t, ownerDone)
	if ids := inboxPrompts(t, root); len(ids) != 1 {
		t.Fatalf("answers after phone reply during close edit = %v", ids)
	}
	if !rejectFirst {
		return
	}
	f.relay.RejectKind.Store(0)
	f.s.askTick(now.Add(dialogEditBackoffMin))
	if _, err := os.Stat(filepath.Join(dir, "done", h.ID+".json")); err != nil {
		t.Fatalf("record after close retry: %v", err)
	}
}

func TestAskDecisionOpenQuestionClearsStaleClosing(t *testing.T) {
	f, root, h, post, rec := postDecisionForTest(t)
	rec.Closing = true
	if err := f.s.writeAskPostState(f.s.askDir("alpha"), h.ID, rec); err != nil {
		t.Fatal(err)
	}
	startAskOwner(t, f)
	f.s.askTick(time.Now())
	fresh, found, err := readAskPost(f.s.askDir("alpha"), h.ID)
	if err != nil || !found || fresh.Closing {
		t.Fatalf("reopened record = %+v, found %v, err %v", fresh, found, err)
	}
	evt := f.ownerSignedAt(t, machineChanA, "1", time.Now(), nostr.Tag{"e", post.ID.Hex(), "", "reply"})
	waitClosed(t, f.s.Owner(buzzop.Inbound{Channel: machineChanA, Event: evt}))
	if ids := inboxPrompts(t, root); len(ids) != 1 {
		t.Fatalf("answers after reopening = %v", ids)
	}
}

// Regression: back-to-back signed replies used stale post records and both delivered.
func TestAskDecisionSecondPickAndExactRetryWriteNothingNew(t *testing.T) {
	f, root, _, post, _ := postDecisionForTest(t)
	startAskOwner(t, f)
	first := f.ownerSignedAt(t, machineChanA, "1", time.Now(), nostr.Tag{"e", post.ID.Hex(), "", "reply"})
	second := f.ownerSignedAt(t, machineChanA, "2", time.Now().Add(time.Second), nostr.Tag{"e", post.ID.Hex(), "", "reply"})
	firstDone := f.s.Owner(buzzop.Inbound{Channel: machineChanA, Event: first})
	secondDone := f.s.Owner(buzzop.Inbound{Channel: machineChanA, Event: second})
	waitClosed(t, firstDone)
	waitClosed(t, secondDone)
	if ids := inboxPrompts(t, root); len(ids) != 1 {
		t.Fatalf("answers after back-to-back picks = %v", ids)
	}
	refused := false
	for _, message := range f.agentMessages(machineChanA) {
		refused = refused || strings.Contains(message.Content, "Already answered")
	}
	if !refused {
		t.Fatal("second pick has no refusal")
	}
	before := len(f.agentMessages(machineChanA))
	waitClosed(t, f.s.Owner(buzzop.Inbound{Channel: machineChanA, Event: first}))
	if ids := inboxPrompts(t, root); len(ids) != 1 {
		t.Fatalf("answers after exact retry = %v", ids)
	}
	if after := len(f.agentMessages(machineChanA)); after != before {
		t.Fatalf("exact retry posted again: %d -> %d", before, after)
	}
}

// agent-message-queue-vpkr: a phone pick after a terminal answer writes no
// second decision. internal/cli covers the other order.
func TestAskDecisionPhonePickAfterTerminalAnswer(t *testing.T) {
	f, root, h, _, record := postDecisionForTest(t)
	now := time.Now()
	id, err := format.NewMessageID(now)
	if err != nil {
		t.Fatal(err)
	}
	// amq reply writes the requester's copy and the owner's sent copy.
	answer, err := (format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: id, From: thread.HumanHandle,
		To: []string{h.From}, Thread: h.Thread, Kind: format.KindAnswer, Refs: []string{h.ID},
		Created: now.UTC().Format(time.RFC3339Nano)}, Body: "Wait"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{fsq.AgentInboxNew(root, h.From), fsq.AgentOutboxSent(root, thread.HumanHandle)} {
		if err := os.WriteFile(filepath.Join(dir, id+".md"), answer, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ack, err := f.s.deliverAsk(askReply{post: record, id: h.ID, dir: f.s.askDir("alpha"), text: "1"})
	if err != nil || ack != "Already answered. No new answer was sent." {
		t.Fatalf("phone answer after a terminal answer = %q, %v", ack, err)
	}
	if ids := inboxPrompts(t, root); len(ids) != 1 {
		t.Fatalf("answers = %v, want one", ids)
	}
}

// A connected mailbox posts an owner question once, with its deadline and reply instructions.
func TestAskIsPostedOnce(t *testing.T) {
	f, _, h := sessionQuestion(t)
	sends := 0
	f.postsOffline(&atomic.Bool{}, func() { sends++ })
	f.s.askTick(time.Now())
	f.s.askTick(time.Now())
	posts := f.agentMessages(machineChanA)
	if sends != 1 || len(posts) != 1 {
		t.Fatalf("got %d sends and %d posts, want one of each", sends, len(posts))
	}
	deadline, _ := time.Parse(time.RFC3339, h.ReplyBy)
	want := h.Subject + "\n\nTomorrow?\n\nDefault at " + deadline.Local().Format("Mon 2 Jan 15:04 MST") + ".\nReply in this thread to answer."
	if !strings.Contains(posts[0].Content, want) || writeTag(posts[0], "p") != f.s.id.Owner {
		t.Fatalf("question = %q, tags %v", posts[0].Content, posts[0].Tags)
	}
}

func settleSessionQuestionInChat(t *testing.T, root string, h format.Header) {
	t.Helper()
	now := time.Now()
	chatID, err := format.NewMessageID(now)
	if err != nil {
		t.Fatal(err)
	}
	if err := publishPromptAt(root, chatID, now, mailprompt.Prompt{To: h.From, From: thread.HumanHandle,
		Thread: "terminal-chat", Subject: "Path", Kind: format.KindStatus, Body: "Use the existing path."}); err != nil {
		t.Fatal(err)
	}
	settlementID, err := format.NewMessageID(now)
	if err != nil {
		t.Fatal(err)
	}
	if err := publishPromptAt(root, settlementID, now, mailprompt.Prompt{To: thread.HumanHandle, From: thread.HumanHandle,
		Thread: h.Thread, Subject: "Settled in chat", Kind: format.KindDecision, Labels: []string{thread.SettledThrough},
		Refs: []string{h.ID}, Context: map[string]any{thread.SettledForContextKey: h.From, "settlement_reason": "answered in the terminal", "settled_in_chat": chatID},
		Body: "Owner settled in chat."}); err != nil {
		t.Fatal(err)
	}
}

// Reconciling an unchanged mailbox must not reopen every retained header;
// replacing a file with identical size and mtime must invalidate its cache.
func TestAskHeaderCacheSkipsUnchangedAndReadsReplacement(t *testing.T) {
	root := t.TempDir()
	now := time.Now().Add(-time.Minute)
	id, err := format.NewMessageID(now)
	if err != nil {
		t.Fatal(err)
	}
	header := format.Header{Schema: format.CurrentSchema, ID: id, From: "claude", To: []string{"user"},
		Thread: "p2p/claude__user", Kind: format.KindQuestion, Subject: "When do we ship?",
		Created: now.UTC().Format(time.RFC3339Nano)}
	raw, err := (format.Message{Header: header, Body: "Tomorrow?"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root, "claude"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(fsq.AgentInboxNew(root, "claude"), id+".md")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * fsq.FileVersionSettle)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	time.Sleep(fsq.FileVersionSettle + 100*time.Millisecond)
	var cache askHeaders
	first, err := collectAskHeaders(root, []string{"claude"}, now, cache)
	if err != nil || first.HeaderReads != 1 {
		t.Fatalf("first scan reads = %d, err = %v; want one header", first.HeaderReads, err)
	}
	cache.remember(first, root)
	time.Sleep(fsq.FileVersionSettle + 100*time.Millisecond)
	second, err := collectAskHeaders(root, []string{"claude"}, now, cache)
	if err != nil || second.HeaderReads != 0 {
		t.Fatalf("unchanged scan reads = %d, err = %v; want zero headers", second.HeaderReads, err)
	}
	cache.remember(second, root)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	replaced := header
	replaced.Subject = "When do we stop?"
	raw, err = (format.Message{Header: replaced, Body: "Tomorrow?"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	third, err := collectAskHeaders(root, []string{"claude"}, now, cache)
	if err != nil || third.HeaderReads != 1 {
		t.Fatalf("replacement scan reads = %d, err = %v; want one header", third.HeaderReads, err)
	}
	if len(third.Entries) != 1 || third.Entries[0].Subject != replaced.Subject {
		t.Fatalf("replacement scan = %+v, want subject %q", third.Entries, replaced.Subject)
	}
}

// writeAskMsg plants one message in agent's inbox/new and returns its id.
func writeAskMsg(t *testing.T, root, agent, id string, h format.Header) {
	t.Helper()
	if err := fsq.EnsureAgentDirs(root, agent); err != nil {
		t.Fatal(err)
	}
	raw, err := (format.Message{Header: h, Body: "x"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(fsq.AgentInboxNew(root, agent), id+".md")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * fsq.FileVersionSettle)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
}

// The ask scan reads only the mailboxes that can change a served obligation:
// the user's and the bound handles'. A third agent's mailbox must be left
// unread, and a bound handle's ask to the user is still found.
func TestCollectAskHeadersScansOnlyBoundHandles(t *testing.T) {
	root := t.TempDir()
	now := time.Now().Add(-time.Minute)
	mkID := func() string {
		id, err := format.NewMessageID(now)
		if err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Second)
		return id
	}
	// A bound handle's ask to the user, in the handle's mailbox.
	askID := mkID()
	writeAskMsg(t, root, "claude", askID, format.Header{Schema: format.CurrentSchema, ID: askID,
		From: "claude", To: []string{"user"}, Thread: "p2p/claude__user", Kind: format.KindQuestion,
		Subject: "ask", Created: now.UTC().Format(time.RFC3339Nano)})
	// A message in the user's mailbox.
	userID := mkID()
	writeAskMsg(t, root, thread.HumanHandle, userID, format.Header{Schema: format.CurrentSchema, ID: userID,
		From: thread.HumanHandle, To: []string{"claude"}, Thread: "p2p/claude__user", Kind: format.KindAnswer,
		Subject: "answer", Created: now.UTC().Format(time.RFC3339Nano)})
	// A third agent's message, which the scan must not read.
	otherID := mkID()
	writeAskMsg(t, root, "other", otherID, format.Header{Schema: format.CurrentSchema, ID: otherID,
		From: "other", To: []string{"user"}, Thread: "p2p/other__user", Kind: format.KindQuestion,
		Subject: "unrelated", Created: now.UTC().Format(time.RFC3339Nano)})

	scan, err := collectAskHeaders(root, []string{"claude"}, now, askHeaders{})
	if err != nil {
		t.Fatal(err)
	}
	byFrom := map[string]bool{}
	for _, e := range scan.Entries {
		byFrom[e.From] = true
		if e.From == "other" {
			t.Fatalf("scan read third agent's message: %+v", e)
		}
	}
	if !byFrom["claude"] {
		t.Fatalf("bound handle's ask missing from scan: %+v", scan.Entries)
	}
	// Only the user's and the bound handle's files may be opened: two reads,
	// not three.
	if scan.HeaderReads != 2 {
		t.Fatalf("HeaderReads = %d, want 2 (user + bound handle, not the third agent)", scan.HeaderReads)
	}
}

func TestAskShowsSettledInChat(t *testing.T) {
	f, root, h := sessionQuestion(t)
	f.s.askTick(time.Now())
	posts := f.agentMessages(machineChanA)
	if len(posts) != 1 {
		t.Fatalf("got %d posts, want one question", len(posts))
	}
	settleSessionQuestionInChat(t, root, h)
	f.s.askTick(time.Now())
	edits := f.agentEdits(machineChanA, posts[0].ID)
	if len(edits) != 1 || !strings.HasSuffix(edits[0].Content, "\n\n→ settled in chat") {
		t.Fatalf("edited question = %+v", edits)
	}
}

func askInboxIDs(t *testing.T, root, requester string) []string {
	t.Helper()
	var ids []string
	for _, dir := range []string{fsq.AgentInboxNew(root, requester), fsq.AgentInboxCur(root, requester)} {
		entries, _ := os.ReadDir(dir)
		for _, entry := range entries {
			ids = append(ids, strings.TrimSuffix(entry.Name(), ".md"))
		}
	}
	slices.Sort(ids)
	return ids
}

func assertClosingOwnerReply(t *testing.T, root, requester string, before []string, body, eventID, openerID string) {
	t.Helper()
	after := askInboxIDs(t, root, requester)
	var added []string
	for _, id := range after {
		if !slices.Contains(before, id) {
			added = append(added, id)
		}
	}
	if len(added) != 1 {
		t.Fatalf("new owner mail = %v, before %v, after %v", added, before, after)
	}
	for _, dir := range []string{fsq.AgentInboxNew(root, requester), fsq.AgentInboxCur(root, requester)} {
		path := filepath.Join(dir, added[0]+".md")
		m, err := format.ReadMessageFile(path)
		if err != nil {
			continue
		}
		if m.Header.From != thread.HumanHandle || m.Header.Kind != format.KindAnswer || !slices.Equal(m.Header.Refs, []string{openerID}) ||
			m.Body != body+"\n" || !slices.Contains(m.Header.Labels, "nostr:"+eventID) {
			t.Fatalf("closing owner reply = %+v body=%q", m.Header, m.Body)
		}
		return
	}
	t.Fatalf("new owner mail %s is unreadable", added[0])
}

// #2448 review: a closed plain ask keeps main's answer-linked closing reply.
func TestLateReplyToSettledAskUsesClosingReply(t *testing.T) {
	f, root, h := sessionQuestion(t)
	f.s.askTick(time.Now())
	posts := f.agentMessages(machineChanA)
	if len(posts) != 1 {
		t.Fatalf("got %d posts, want one question", len(posts))
	}
	settleSessionQuestionInChat(t, root, h)
	f.s.askTick(time.Now())
	before := inboxPrompts(t, root)
	quit := make(chan struct{})
	f.s.owners.start(quit)
	t.Cleanup(func() { close(quit); f.s.owners.stop() })
	evt := f.ownerSignedAt(t, machineChanA, "/merge", time.Now(), nostr.Tag{"e", posts[0].ID.Hex(), "", "reply"})
	waitClosed(t, f.s.Owner(buzzop.Inbound{Channel: machineChanA, Event: evt}))
	assertClosingOwnerReply(t, root, h.From, before, "/merge", evt.ID.Hex(), h.ID)
	if got := f.lastAgentPost(machineChanA); got != "Delivered. This request was already closed." {
		t.Fatalf("acknowledgement = %q", got)
	}
	beforeReplay := inboxPrompts(t, root)
	waitClosed(t, f.s.Owner(buzzop.Inbound{Channel: machineChanA, Event: evt}))
	if after := inboxPrompts(t, root); !slices.Equal(after, beforeReplay) {
		t.Fatalf("event replay delivered twice: before %v, after %v", beforeReplay, after)
	}
}

// #2448 review: the live-state check runs after the reply lock is held.
func TestAskDeliveryChecksStateInsideReplyLock(t *testing.T) {
	f, rootPath, h := sessionQuestion(t)
	identity, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	file, err := root.OpenLockFile("meta", "reply.lock", 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	previous := askDeliveryLockedHook
	askDeliveryLockedHook = func() {
		ok, err := lock.TryLock(file)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			_ = lock.Unlock(file)
			t.Fatal("reply delivery did not hold the obligation lock")
		}
		settleSessionQuestionInChat(t, rootPath, h)
	}
	defer func() { askDeliveryLockedHook = previous }()
	a := askReply{post: askPost{Root: rootPath, From: h.From, Thread: h.Thread, Kind: h.Kind, Subject: h.Subject, Created: h.Created},
		id: h.ID, text: "inside lock"}
	text, err := f.s.deliverAsk(a)
	if err != nil || text != "Answered." {
		t.Fatalf("delivery = %q, %v", text, err)
	}
	var delivered int
	for _, id := range inboxPrompts(t, rootPath) {
		m, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(rootPath, h.From), id+".md"))
		if err == nil && m.Body == "inside lock\n" {
			delivered++
			if m.Header.Kind != format.KindAnswer || !slices.Equal(m.Header.Refs, []string{h.ID}) {
				t.Fatalf("late reply lost its closing link: %+v", m.Header)
			}
		}
	}
	if delivered != 1 {
		t.Fatalf("owner reply deliveries = %d", delivered)
	}
	_, reduced, err := thread.ScanObligations([]thread.ScanRoot{{Root: rootPath}}, time.Now().Add(-thread.DefaultObligationMaxAge), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, ob := range reduced.Obligations {
		if ob.Opener.ID == h.ID && (ob.ClosedBy == nil || ob.ClosedBy.Kind != format.KindDecision) {
			t.Fatalf("history closer = %+v", ob.ClosedBy)
		}
	}
}

// #2448 review: an absent target is closed and uses the closing reply, not an unreadable refusal.
func TestAskDeliveryMissingQuestionUsesClosingReply(t *testing.T) {
	root := t.TempDir()
	for _, agent := range []string{"alpha", thread.HumanHandle} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatal(err)
		}
	}
	// An unrelated unreadable header is not evidence about the absent target.
	if err := os.WriteFile(filepath.Join(fsq.AgentInboxCur(root, thread.HumanHandle), "unrelated.md"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := askReply{post: askPost{Root: root, From: "alpha", Thread: "p2p/alpha__user", Kind: format.KindQuestion}, id: "missing", text: "/merge"}
	text, err := new(Agent).deliverAsk(a)
	if err != nil || text != "Answered." {
		t.Fatalf("delivery with missing question = %q, %v", text, err)
	}
	assertClosingOwnerReply(t, root, "alpha", nil, "/merge", a.event.ID.Hex(), a.id)
}

// #2448 review: an unreadable target with no valid copy refuses without publishing,
// including after settlement moved the Buzz post to done (agent-message-queue-nx14).
func TestAskDeliveryUnreadableTargetRefuses(t *testing.T) {
	f, root, h := sessionQuestion(t)
	f.s.askTick(time.Now())
	posts := f.agentMessages(machineChanA)
	if len(posts) != 1 {
		t.Fatalf("got %d posts, want one question", len(posts))
	}
	settleSessionQuestionInChat(t, root, h)
	f.s.askTick(time.Now())
	if _, err := os.Stat(filepath.Join(f.s.askDir("alpha"), "done", h.ID+".json")); err != nil {
		t.Fatalf("settled post did not move to done: %v", err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(root, thread.HumanHandle), h.ID+".md"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := askInboxIDs(t, root, h.From)
	quit := make(chan struct{})
	f.s.owners.start(quit)
	t.Cleanup(func() { close(quit); f.s.owners.stop() })
	evt := f.ownerSignedAt(t, machineChanA, "/merge", time.Now(), nostr.Tag{"e", posts[0].ID.Hex(), "", "reply"})
	waitClosed(t, f.s.Owner(buzzop.Inbound{Channel: machineChanA, Event: evt}))
	if ack := f.lastAgentPost(machineChanA); ack != "Answer not sent: the live question state is unreadable. Answer in the terminal." {
		t.Fatalf("delivery with unreadable target = %q", ack)
	}
	if after := askInboxIDs(t, root, h.From); len(after) != len(before) {
		t.Fatalf("unreadable target published a reply: before %v, after %v", before, after)
	}
}

// #2448 review: a real mailbox read error refuses instead of becoming ordinary mail.
func TestAskDeliveryUnreadableStateRefuses(t *testing.T) {
	root := t.TempDir()
	for _, agent := range []string{"alpha", thread.HumanHandle} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatal(err)
		}
	}
	cur := fsq.AgentInboxCur(root, thread.HumanHandle)
	if err := os.RemoveAll(cur); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cur, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := askReply{post: askPost{Root: root, From: "alpha", Thread: "p2p/alpha__user", Kind: format.KindQuestion}, id: "missing", text: "/merge"}
	text, err := new(Agent).deliverAsk(a)
	if err == nil || text != "Answer not sent: the live question state is unreadable. Answer in the terminal." {
		t.Fatalf("delivery with unreadable mailbox = %q, %v", text, err)
	}
	if ids := askInboxIDs(t, root, "alpha"); len(ids) != 0 {
		t.Fatalf("unreadable state delivered mail: %v", ids)
	}
}

// #2448 review: an unrelated unreadable mailbox is outside the answer's scan scope.
func TestPlainAnswerIgnoresUnrelatedUnreadableMailbox(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("directory permissions are not effective here")
	}
	f, root, h := sessionQuestion(t)
	if err := fsq.EnsureAgentDirs(root, "zeta"); err != nil {
		t.Fatal(err)
	}
	cur := fsq.AgentInboxCur(root, "zeta")
	if err := os.Chmod(cur, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(cur, 0o700) })
	a := askReply{post: askPost{Root: root, From: h.From, Thread: h.Thread, Kind: h.Kind, Subject: h.Subject, Created: h.Created}, id: h.ID, text: "answer"}
	ack, err := f.s.deliverAsk(a)
	if err != nil || ack != "Answered." {
		t.Fatalf("answer with unrelated unreadable mailbox = %q, %v", ack, err)
	}
	ids := inboxPrompts(t, root)
	if len(ids) != 1 {
		t.Fatalf("answers = %v, want one", ids)
	}
	message, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, h.From), ids[0]+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if message.Header.Kind != format.KindAnswer || !slices.Equal(message.Header.Refs, []string{h.ID}) {
		t.Fatalf("answer lost its kind or ref: %+v", message.Header)
	}
}

// Regression: mirror command text in a live ask thread answers the ask in AMQ and Buzz.
func TestOwnerThreadReplyAnswersAsk(t *testing.T) {
	f, root, h := sessionQuestion(t)
	b, err := binding.ReadNamed("alpha")
	if err != nil {
		t.Fatal(err)
	}
	b.Harness = harness.Claude
	if err := binding.WriteNamed(b); err != nil {
		t.Fatal(err)
	}
	f.s.askTick(time.Now())
	posts := f.agentMessages(machineChanA)
	if len(posts) != 1 {
		t.Fatalf("got %d posts, want one question", len(posts))
	}
	// #2448 review: unrelated corruption must not change an answer into ordinary mail.
	if err := fsq.EnsureAgentDirs(root, "zeta"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentInboxCur(root, "zeta"), "corrupt.md"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	quit := make(chan struct{})
	f.s.owners.start(quit)
	t.Cleanup(func() { close(quit); f.s.owners.stop() })
	evt := f.ownerSignedAt(t, machineChanA, "mirror off", time.Now(), nostr.Tag{"e", posts[0].ID.Hex(), "", "reply"})
	waitClosed(t, f.s.Owner(buzzop.Inbound{Channel: machineChanA, Event: evt}))
	ids := inboxPrompts(t, root)
	if len(ids) != 1 {
		t.Fatalf("inbox = %v, want one answer", ids)
	}
	m, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, h.From), ids[0]+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if m.Header.From != "user" || m.Header.Kind != format.KindAnswer || m.Header.Thread != h.Thread ||
		!slices.Equal(m.Header.Refs, []string{h.ID}) || !slices.Contains(m.Header.Labels, "buzz") ||
		!slices.Contains(m.Header.Labels, "nostr:"+evt.ID.Hex()) || m.Body != evt.Content+"\n" {
		t.Fatalf("answer = %+v", m)
	}
	if got := f.lastAgentPost(machineChanA); got != "Answered." {
		t.Fatalf("acknowledgement = %q", got)
	}
	f.s.askTick(time.Now())
	if edits := f.agentEdits(machineChanA, posts[0].ID); len(edits) != 1 || !strings.HasSuffix(edits[0].Content, "\n\n→ Answered (Buzz)") {
		t.Fatalf("edited question = %+v", edits)
	}
}

func TestAskDecisionLabelWithNostrPrefixStaysLiteral(t *testing.T) {
	f, root, h := sessionDecisionQuestion(t)
	const label = "nostr:network 2"
	decision := h.Context["decision"].(map[string]any)
	decision["options"].([]any)[0].(map[string]any)["label"] = label
	decision["recommended"] = label
	data, err := (format.Message{Header: h, Body: "Tomorrow?"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(root, "user"), h.ID+".md"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	f.s.askTick(time.Now())
	posts := f.agentMessages(machineChanA)
	if len(posts) != 1 {
		t.Fatalf("posts = %d, want one", len(posts))
	}
	startAskOwner(t, f)
	replyToDecisionPost(t, f, posts[0], label, time.Now())
	ids := inboxPrompts(t, root)
	if len(ids) != 1 {
		t.Fatalf("answers = %v, want one literal-label answer", ids)
	}
	answer, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, h.From), ids[0]+".md"))
	if err != nil || answer.Body != label+"\n" {
		t.Fatalf("literal-label answer = %q, %v", answer.Body, err)
	}
}

func TestAskDecisionRejectsRecordThatDiffersFromOpener(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*askPost)
	}{
		{name: "reordered options", mutate: func(record *askPost) {
			slices.Reverse(record.Decision.Options)
		}},
		{name: "missing decision", mutate: func(record *askPost) {
			record.Decision = nil
		}},
		{name: "changed destination", mutate: func(record *askPost) {
			record.Thread = "p2p/changed"
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f, root, h, post, record := postDecisionForTest(t)
			test.mutate(&record)
			if err := f.s.writeAskPostState(f.s.askDir("alpha"), h.ID, record); err != nil {
				t.Fatal(err)
			}
			startAskOwner(t, f)
			replyToDecisionPost(t, f, post, "1", time.Now())
			if ids := inboxPrompts(t, root); len(ids) != 0 {
				t.Fatalf("inconsistent record delivered an answer: %v", ids)
			}
			if ack := f.lastAgentPost(machineChanA); !strings.Contains(ack, "question record changed") {
				t.Fatalf("inconsistent-record refusal = %q", ack)
			}
		})
	}
}

func TestAskDecisionRechecksOpenQuestionBeforeClaim(t *testing.T) {
	f, root, h, post, _ := postDecisionForTest(t)
	now := time.Now()
	id, err := format.NewMessageID(now)
	if err != nil {
		t.Fatal(err)
	}
	if err := publishPromptAt(root, id, now, mailprompt.Prompt{
		To: h.From, From: "user", Thread: h.Thread, Subject: "Re: " + h.Subject,
		Kind: format.KindAnswer, Refs: []string{h.ID}, Body: "Wait",
	}); err != nil {
		t.Fatal(err)
	}
	startAskOwner(t, f)
	replyToDecisionPost(t, f, post, "1", time.Now())
	if ids := inboxPrompts(t, root); len(ids) != 1 {
		t.Fatalf("answers after terminal answer before scan = %v, want only the terminal answer", ids)
	}
}

func TestAskDecisionRefusesUncertainMatch(t *testing.T) {
	for _, kind := range []string{"unreadable", "ambiguous"} {
		t.Run(kind, func(t *testing.T) {
			f, root, h, post, record := postDecisionForTest(t)
			dir := f.s.askDir("alpha")
			if kind == "unreadable" {
				if err := os.WriteFile(filepath.Join(dir, h.ID+".json"), []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				raw, err := json.Marshal(record)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Join(dir, "done"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "done", h.ID+".json"), raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			evt := f.ownerSignedAt(t, machineChanA, "1", time.Now(), nostr.Tag{"e", post.ID.Hex(), "", "reply"})
			d, ok := f.s.decideOwner(f.ownerMsg(machineChanA, evt))
			if !ok || d.kind != decidedOrphan {
				t.Fatalf("uncertain ask decision = %+v, %t; must not fall through to session input", d, ok)
			}
			ack, err := f.s.act(machineChanA, d)
			if err != nil || !strings.Contains(ack, "The question or dialog is no longer available") {
				t.Fatalf("uncertain ask refusal = %q, %v", ack, err)
			}
			if ids := inboxPrompts(t, root); len(ids) != 0 {
				t.Fatalf("uncertain ask delivered an answer: %v", ids)
			}
		})
	}
}

func TestAskDecisionAcceptsEmptyProsList(t *testing.T) {
	f, root, h := sessionDecisionQuestion(t)
	decision := h.Context["decision"].(map[string]any)
	decision["options"].([]any)[0].(map[string]any)["pros"] = []any{}
	rewriteDecisionOpener(t, root, h)
	f.s.askTick(time.Now())
	posts := f.agentMessages(machineChanA)
	if len(posts) != 1 {
		t.Fatalf("posts = %d, want one", len(posts))
	}
	startAskOwner(t, f)
	replyToDecisionPost(t, f, posts[0], "1", time.Now())
	if ids := inboxPrompts(t, root); len(ids) != 1 {
		t.Fatalf("valid empty-pros pick refused: answers = %v", ids)
	}
}

func TestUnreadableAskRecordDoesNotBlockDialogReply(t *testing.T) {
	f, dialogDir := ownerDialogServer(t)
	openPostedDialog(t, f.s, dialogDir, "1")
	posts := f.agentMessages(machineChanA)
	dir := f.s.askDir("alpha")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "unrelated.json")
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	evt := f.ownerSignedAt(t, machineChanA, "yes", time.Now(), nostr.Tag{"e", posts[len(posts)-1].ID.Hex(), "", "reply"})
	d, ok := f.s.decideOwner(f.ownerMsg(machineChanA, evt))
	old := time.Now().Add(-90 * 24 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	validPath := filepath.Join(dir, "valid.json")
	valid, err := json.Marshal(askPost{Created: time.Now().UTC().Format(time.RFC3339Nano)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(validPath, valid, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(validPath, old, old); err != nil {
		t.Fatal(err)
	}
	f.s.pruneAsks(time.Now())
	_, pruneErr := os.Stat(path)
	if !ok || d.kind != decidedDialog {
		t.Fatalf("dialog reply with unrelated corrupt ask = %+v, %t", d, ok)
	}
	if !errors.Is(pruneErr, os.ErrNotExist) {
		t.Fatalf("expired corrupt ask was not pruned: %v", pruneErr)
	}
	if _, err := os.Stat(validPath); err != nil {
		t.Fatalf("valid record was pruned by file time instead of creation time: %v", err)
	}
}

func TestAskDecisionScanIgnoresOnlyUnrelatedMailboxDamage(t *testing.T) {
	for _, test := range []struct {
		name        string
		agent       string
		badCreated  bool
		wantAnswers int
	}{
		{name: "unrelated mailbox", agent: "zed", wantAnswers: 1},
		{name: "owner mailbox", agent: thread.HumanHandle, wantAnswers: 0},
		{name: "owner mailbox bad created", agent: thread.HumanHandle, badCreated: true, wantAnswers: 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			f, root, h, post, _ := postDecisionForTest(t)
			if err := fsq.EnsureAgentDirs(root, test.agent); err != nil {
				t.Fatal(err)
			}
			id, err := format.NewMessageID(time.Now())
			if err != nil {
				t.Fatal(err)
			}
			data := []byte("not a message")
			if test.badCreated {
				header := format.Header{Schema: format.CurrentSchema, ID: id, From: thread.HumanHandle, To: []string{h.From},
					Thread: h.Thread, Kind: format.KindStatus, Subject: "bad created", Created: "bogus"}
				data, err = (format.Message{Header: header, Body: "bad"}).Marshal()
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(root, test.agent), id+".md"), data, 0o600); err != nil {
				t.Fatal(err)
			}
			startAskOwner(t, f)
			replyToDecisionPost(t, f, post, "1", time.Now())
			if ids := inboxPrompts(t, root); len(ids) != test.wantAnswers {
				t.Fatalf("answers with corrupt %s = %v, want %d", test.name, ids, test.wantAnswers)
			}
		})
	}
}

func TestAskDecisionRejectsOptionsThatDifferFromShownPost(t *testing.T) {
	f, root, h, post, record := postDecisionForTest(t)
	slices.Reverse(record.Decision.Options)
	if err := f.s.writeAskPostState(f.s.askDir("alpha"), h.ID, record); err != nil {
		t.Fatal(err)
	}
	decision := h.Context["decision"].(map[string]any)
	slices.Reverse(decision["options"].([]any))
	rewriteDecisionOpener(t, root, h)
	startAskOwner(t, f)
	replyToDecisionPost(t, f, post, "1", time.Now())
	if ids := inboxPrompts(t, root); len(ids) != 0 {
		t.Fatalf("options that differ from the shown post delivered an answer: %v", ids)
	}
}

func TestAskDecisionRejectsLongerShownLabel(t *testing.T) {
	for _, shown := range []string{"Ship everything", "Shipping"} {
		t.Run(shown, func(t *testing.T) {
			f, root, h, post, record := postDecisionForTest(t)
			record.Text = strings.Replace(record.Text, "1. Ship:", "1. "+shown+":", 1)
			record.QuestionDigest = askQuestionDigest(record.Text)
			if err := f.s.writeAskPostState(f.s.askDir("alpha"), h.ID, record); err != nil {
				t.Fatal(err)
			}
			startAskOwner(t, f)
			replyToDecisionPost(t, f, post, "1", time.Now())
			if ids := inboxPrompts(t, root); len(ids) != 0 {
				t.Fatalf("longer shown label %q delivered an answer: %v", shown, ids)
			}
			if ack := f.lastAgentPost(machineChanA); !strings.Contains(ack, "question record changed") {
				t.Fatalf("longer-label refusal = %q", ack)
			}
		})
	}
}

func TestAskDecisionAcceptsOlderRenderedLayout(t *testing.T) {
	f, root, h, post, record := postDecisionForTest(t)
	record.Text = strings.Replace(record.Text, "Options:\n", "Options:\n\n", 1)
	record.Text = strings.Replace(record.Text, "Recommended: Ship\n", "", 1)
	record.QuestionDigest = askQuestionDigest(record.Text)
	if err := f.s.writeAskPostState(f.s.askDir("alpha"), h.ID, record); err != nil {
		t.Fatal(err)
	}
	startAskOwner(t, f)
	replyToDecisionPost(t, f, post, "1", time.Now())
	if ids := inboxPrompts(t, root); len(ids) != 1 {
		t.Fatalf("valid option lines in an older layout were refused: %v", ids)
	}
}
