package chatwatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

func testBase(t *testing.T) Registry {
	t.Helper()
	root := filepath.Join(t.TempDir(), "queue")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	return Registry{BaseRoot: root, BaseRootID: identity}
}

func testSpec(r Registry) WatchSpec {
	return WatchSpec{Conversation: "C123456", Notify: "worker", Since: "100.000000",
		Route: Route{Root: r.BaseRoot, RootID: r.BaseRootID, BaseRoot: r.BaseRoot, BaseRootID: r.BaseRootID}}
}

func TestRegistryRejectsReplacedBaseRoot(t *testing.T) {
	t.Parallel()
	r := testBase(t)
	original := r.BaseRoot
	replacement := original + ".replacement"
	if err := fsq.EnsureRootDirs(replacement); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(original, original+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, original); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Snapshot(); err == nil {
		t.Fatal("registry accepted a replacement base root with a saved identity")
	}
	if _, err := os.Stat(filepath.Join(r.BaseRoot, DirName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("storage was created in a replacement base root: %v", err)
	}
}

func TestRegistryDeliveryAcknowledgementAndFailure(t *testing.T) {
	t.Parallel()
	r := testBase(t)
	now := time.Date(2026, 7, 11, 12, 0, 0, 0, time.UTC)
	w, err := r.Add(testSpec(r), now)
	if err != nil {
		t.Fatal(err)
	}
	if w.From != "" || w.LastTS != "100.000000" {
		t.Fatalf("unexpected initial watch: %+v", w)
	}
	calls := 0
	failure := errors.New("delivery was not acknowledged")
	err = r.Delivery(w.ID, w.LastTS, func() (string, error) {
		calls++
		return "", failure
	}, "100.000001", now, 1)
	if !errors.Is(err, failure) {
		t.Fatalf("delivery error: %v", err)
	}
	state, err := r.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || state.Watches[0].LastTS != "100.000000" || state.Watches[0].LastError != "delivery_failed" || state.Watches[0].Delivered != 0 || !state.Watches[0].LastReadAt.Equal(now) {
		t.Fatalf("unacknowledged delivery advanced state: %+v", state.Watches[0])
	}
	if err := r.Delivery(w.ID, w.LastTS, func() (string, error) {
		calls++
		return "receipt-id", nil
	}, "100.000002", now, 1); err != nil {
		t.Fatal(err)
	}
	state, err = r.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	got := state.Watches[0]
	if calls != 2 || got.LastTS != "100.000002" || got.LastError != "" || got.LastReadAt.IsZero() || got.Delivered != 1 {
		t.Fatalf("acknowledged delivery not committed: %+v", got)
	}
	removed, err := r.Remove(w.ID)
	if err != nil || !removed {
		t.Fatalf("remove: %v, %v", removed, err)
	}
	if err := r.Delivery(w.ID, w.LastTS, func() (string, error) {
		calls++
		return "should-not-send", nil
	}, "100.000003", now, 1); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("removed watch received a message")
	}
}

func TestAddNormalizesSameFilterIdentity(t *testing.T) {
	t.Parallel()
	r := testBase(t)
	spec := testSpec(r)
	spec.From = " Alice\t Example "
	spec.ExcludeSelf = " System Bot "
	createdAt := time.Date(2026, 7, 11, 12, 0, 0, 0, time.UTC)
	first, err := r.Add(spec, createdAt)
	if err != nil {
		t.Fatal(err)
	}
	spec.From = "ALICE EXAMPLE"
	spec.Since = "0.000000"
	second, err := r.Add(spec, createdAt.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	state, err := r.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != second.ID || !first.CreatedAt.Equal(second.CreatedAt) || len(state.Watches) != 1 || state.Watches[0].LastTS != first.LastTS {
		t.Fatalf("same case-insensitive filter became more than one watch: %+v", state.Watches)
	}
}

func TestRegistryPreservesCorruptStateAndRejectsForeignBase(t *testing.T) {
	t.Parallel()
	r := testBase(t)
	if _, err := r.Add(testSpec(r), time.Now()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(r.BaseRoot, DirName, "watches.json")
	corrupt := []byte(`{"schema":"amq/chat-watch/v1","watches":[],"reads":{}} trailing`)
	if err := os.WriteFile(path, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Add(testSpec(r), time.Now()); err == nil {
		t.Fatal("corrupt state was overwritten")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(corrupt) {
		t.Fatal("failed operation changed the saved state")
	}
	other := testBase(t)
	spec := testSpec(other)
	spec.Route.BaseRootID = "replaced-id"
	spec.Route.RootID = "replaced-id"
	if _, err := other.Add(spec, time.Now()); err == nil {
		t.Fatal("watch crossed the authenticated base identity")
	}
}

func TestRegistryRefusesLinkedExtensionDirectory(t *testing.T) {
	t.Parallel()
	r := testBase(t)
	outside := t.TempDir()
	extension := filepath.Join(r.BaseRoot, "extensions")
	if err := os.Remove(extension); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, extension); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Snapshot(); err == nil {
		t.Fatal("snapshot accepted an extensions directory outside the authorized base")
	}
	release, ok, err := r.LockRun()
	if err == nil {
		if ok {
			release()
		}
		t.Fatal("run lock accepted a symlinked extensions directory")
	}
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("chat-watch created files outside its authorized base: %v", entries)
	}
}

func TestRegistryRefusesLinkedMetadataAndLockFiles(t *testing.T) {
	t.Parallel()
	t.Run("metadata", func(t *testing.T) {
		r := testBase(t)
		if _, err := r.Snapshot(); err != nil {
			t.Fatal(err)
		}
		outside := t.TempDir()
		target := filepath.Join(outside, "watches.json")
		contents := []byte(`{"schema":"amq/chat-watch/v1","watches":[],"reads":{}}`)
		if err := os.WriteFile(target, contents, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(r.BaseRoot, DirName, "watches.json")); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Snapshot(); err == nil {
			t.Fatal("snapshot followed a linked metadata file")
		}
	})
	t.Run("lock", func(t *testing.T) {
		r := testBase(t)
		release, ok, err := r.LockRun()
		if err != nil || !ok {
			t.Fatalf("initial run lock: %t, %v", ok, err)
		}
		release()
		outside := t.TempDir()
		target := filepath.Join(outside, "run.lock")
		if err := os.WriteFile(target, []byte("unchanged"), 0o600); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(r.BaseRoot, DirName, "run.lock")
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		release, ok, err = r.LockRun()
		if err == nil {
			if ok {
				release()
			}
			t.Fatal("companion followed a linked lock file")
		}
	})
}

func TestSelectRepliesFiltersExactTimestampsAndBounds(t *testing.T) {
	t.Parallel()
	r := testBase(t)
	spec := testSpec(r)
	spec.From = " Alice   Example "
	spec.ExcludeSelf = "my own bot"
	w, err := newWatch(spec, "0123456789abcdef", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	messages := []Message{
		{Timestamp: "99.999999", Sender: "Alice Example", Text: "too old"},
		{Timestamp: "100.000001", Sender: "Alice Example", Text: "first"},
		{Timestamp: "100.000002", Sender: "Other", Text: "other sender"},
		{Timestamp: "101.999999", Sender: "MY   OWN BOT", Text: "own reply"},
		{Timestamp: "100.000001", Sender: "Alice Example", Text: "first", ThreadTS: "100.000001"},
		{Timestamp: "100.000001", Sender: "Alice Example", Text: "first", ThreadTS: "90.000000"},
	}
	plan, err := selectReplies([]Watch{w}, messages)
	if err != nil {
		t.Fatal(err)
	}
	// One channel timestamp identifies one source reply even if a reader also
	// exposes its thread and broadcast copies.
	if len(plan.ByWatch[w.ID]) != 1 || plan.Next[w.ID] != "101.999999" {
		t.Fatalf("unexpected selection: %+v", plan)
	}
	if got := preview("text\x1b[2J", previewRunes); got != "text [2J" {
		t.Fatalf("terminal control reached a preview: %q", got)
	}
	body := noticeBody(w, plan.ByWatch[w.ID], "")
	if !strings.Contains(body, "first") || strings.Contains(body, "too old") || strings.Contains(body, "own reply") {
		t.Fatalf("wrong notice content: %s", body)
	}
	w.LastTS = "99.000000"
	var many []Message
	for i := 100; i < 114; i++ {
		many = append(many, Message{Timestamp: fmt.Sprintf("%d.000000", i), Sender: "Alice Example", Text: "new"})
	}
	plan, err = selectReplies([]Watch{w}, many)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.ByWatch[w.ID]) != MaxRepliesPerNotice || plan.Next[w.ID] != "109.000000" {
		t.Fatalf("notification was not bounded without losing later replies: %+v", plan)
	}
	w.LastTS = plan.Next[w.ID]
	plan, err = selectReplies([]Watch{w}, many)
	if err != nil || len(plan.ByWatch[w.ID]) != 4 || plan.Next[w.ID] != "113.000000" {
		t.Fatalf("next pass did not retain replies after ten: %+v (%v)", plan, err)
	}
	if compareTS("9223372036854775807.000001", "9223372036854775807.000000") != 1 {
		t.Fatal("exact decimal timestamp comparison lost precision")
	}
	threadSpec := testSpec(r)
	threadSpec.ThreadTS = "90.000000"
	threadSpec.Since = "90.000000"
	threadWatch, err := newWatch(threadSpec, "fedcba0987654321", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	threadPlan, err := selectReplies([]Watch{threadWatch}, []Message{
		{Timestamp: "100.000001", Sender: "Alice", ThreadTS: "90.000000", Text: "thread reply"},
		{Timestamp: "100.000002", Sender: "Alice", ThreadTS: "91.000000", Text: "other thread"},
	})
	if err != nil || len(threadPlan.ByWatch[threadWatch.ID]) != 1 || threadPlan.ByWatch[threadWatch.ID][0].Text != "thread reply" || threadPlan.Next[threadWatch.ID] != "100.000002" {
		t.Fatalf("thread filter selected the wrong messages: %+v (%v)", threadPlan, err)
	}
	emptyPlan, err := selectReplies([]Watch{w}, []Message{{Timestamp: "114.000000", Sender: "Alice Example"}})
	if err != nil || len(emptyPlan.ByWatch[w.ID]) != 1 || !strings.Contains(noticeBody(w, emptyPlan.ByWatch[w.ID], ""), "[no text; attachment or empty message]") {
		t.Fatalf("an attachment or empty message has no explanatory preview: %+v (%v)", emptyPlan, err)
	}
	if _, err := selectReplies([]Watch{w}, []Message{{Timestamp: "not-a-time", Sender: "Alice"}}); errorKind(err) != "invalid_response" {
		t.Fatalf("invalid reader timestamp accepted: %v", err)
	}

	nonReplies := []Message{
		{Timestamp: "200.000000", Sender: "Alice Example", Subtype: "channel_join"},
		{Timestamp: "200.000001", Sender: "Alice Example", Subtype: "message_changed"},
		{Timestamp: "200.000002", Sender: "Alice Example", Subtype: "message_deleted"},
		{Timestamp: "200.000003", Sender: " \x00 ", Text: "no visible sender"},
		{Timestamp: "200.000004", Sender: strings.Repeat("a", 300), Text: "bounded sender label"},
	}
	plain := w
	plain.From = ""
	nonReplyPlan, err := selectReplies([]Watch{plain}, nonReplies)
	if err != nil || nonReplyPlan.Next[plain.ID] != "200.000004" || len(nonReplyPlan.ByWatch[plain.ID]) != 1 || len([]rune(nonReplyPlan.ByWatch[plain.ID][0].Sender)) != 64 {
		t.Fatalf("provider event metadata stalled or overran selection: %+v (%v)", nonReplyPlan, err)
	}
	if got := preview("first\u202esecond\u2066third\u2069", 64); got != "firstsecondthird" {
		t.Fatalf("bidi controls reached a preview: %q", got)
	}
	broadcast := Message{Timestamp: "201.000000", Sender: "Alice Example", Text: "visible reply", Subtype: "thread_broadcast"}
	ordinary := Message{Timestamp: "201.000000", Sender: "Alice Example", Text: "visible reply", Subtype: "message"}
	for _, test := range []struct {
		name     string
		messages []Message
	}{
		{name: "broadcast_first", messages: []Message{broadcast, ordinary}},
		{name: "ordinary_first", messages: []Message{ordinary, broadcast}},
	} {
		t.Run(test.name, func(t *testing.T) {
			plan, err := selectReplies([]Watch{plain}, test.messages)
			if err != nil || len(plan.ByWatch[plain.ID]) != 1 || plan.ByWatch[plain.ID][0].Text != "visible reply" || plan.Next[plain.ID] != "201.000000" {
				t.Fatalf("duplicate ordering lost a real reply: %+v (%v)", plan, err)
			}
		})
	}

	thread := plain
	thread.ThreadTS = "90.000000"
	channelCopy := Message{Timestamp: "201.000000", Sender: "Alice Example", Text: "thread reply"}
	threadCopy := channelCopy
	threadCopy.ThreadTS = thread.ThreadTS
	threadCopy.Subtype = "thread_broadcast"
	for _, test := range []struct {
		name     string
		messages []Message
	}{
		{name: "channel_copy_first", messages: []Message{channelCopy, threadCopy}},
		{name: "thread_copy_first", messages: []Message{threadCopy, channelCopy}},
	} {
		t.Run(test.name, func(t *testing.T) {
			plan, err := selectReplies([]Watch{thread}, test.messages)
			if err != nil || len(plan.ByWatch[thread.ID]) != 1 || plan.ByWatch[thread.ID][0].ThreadTS != thread.ThreadTS || plan.Next[thread.ID] != "201.000000" {
				t.Fatalf("duplicate ordering lost thread metadata: %+v (%v)", plan, err)
			}
		})
	}

	selfOnly := testSpec(r)
	selfOnly.ExcludeSelf = "my-bot"
	selfWatch, err := newWatch(selfOnly, "0123456789abc000", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	selfPlan, err := selectReplies([]Watch{selfWatch}, []Message{
		{Timestamp: "200.000001", Sender: "my-bot", Text: "own notice"},
		{Timestamp: "200.000002", Sender: "other", Text: "wanted notice"},
	})
	if err != nil || len(selfPlan.ByWatch[selfWatch.ID]) != 1 || selfPlan.ByWatch[selfWatch.ID][0].Text != "wanted notice" || selfPlan.Next[selfWatch.ID] != "200.000002" {
		t.Fatalf("self-exclusion without a sender filter failed: %+v (%v)", selfPlan, err)
	}
}

func TestReaderFixedArgumentsAndTypedExits(t *testing.T) {
	t.Parallel()
	var got edge.Command
	jsonBody := []byte(`{"msgs":[{"ts":"100.000001","sender":"a","text":"A message not for argv"}]}`)
	r := Reader{Command: []string{"reader", "--profile", "work"}, Run: func(ctx context.Context, c edge.Command) edge.CommandReply {
		got = c
		if _, ok := ctx.Deadline(); !ok {
			t.Error("reader call has no deadline")
		}
		return edge.CommandReply{Stdout: jsonBody, ExitCode: usage.Some(0)}
	}}
	if _, err := r.Read(context.Background(), "C123456", "90.000000", "10.000000"); err != nil {
		t.Fatal(err)
	}
	wantArgs := []string{"--profile", "work", "read", "C123456", "--since", "10.000000", "--thread", "90.000000", "--json"}
	if strings.Join(got.Args, " ") != strings.Join(wantArgs, " ") || got.MaxOut != maxReaderBytes || len(got.Stdin) != 0 {
		t.Fatalf("unsafe reader invocation: %+v", got)
	}
	for _, arg := range got.Args {
		if strings.Contains(arg, "message not") {
			t.Fatal("reply text entered argv")
		}
	}
	for _, tc := range []struct {
		code int
		kind string
		body string
		wait time.Duration
	}{
		{code: 6, kind: "sign_in_required", body: `{"msgs":[{"ts":"100.000001","sender":"provider","text":"never persist a failed auth response"}]}`},
		{code: 7, kind: "busy", body: `{"retry_after":7}`, wait: 7 * time.Second},
		{code: 7, kind: "busy", body: `{"retry_after":1e3}`, wait: 1000 * time.Second},
		{code: 7, kind: "busy", body: `{"retry_after":3600}`, wait: time.Hour},
	} {
		r.Run = func(context.Context, edge.Command) edge.CommandReply {
			return edge.CommandReply{Stdout: []byte(tc.body), ExitCode: usage.Some(tc.code), Err: fmt.Errorf("exit status %d", tc.code)}
		}
		messages, err := r.Read(context.Background(), "C123456", "", "10.000000")
		var readErr *ReadError
		if len(messages) != 0 || !errors.As(err, &readErr) || readErr.Kind != tc.kind || readErr.RetryAfter != tc.wait {
			t.Fatalf("exit %d: %#v, %v", tc.code, readErr, err)
		}
		if strings.Contains(fmt.Sprint(err), "never persist") {
			t.Fatal("failed reader output entered an error")
		}
	}
}

func TestPollAdvancesOnlyAfterReceiptAndBacksOffAuth(t *testing.T) {
	t.Parallel()
	r := testBase(t)
	spec := testSpec(r)
	w, err := r.Add(spec, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	spec.From = "No One"
	if _, err := r.Add(spec, time.Now()); err != nil {
		t.Fatal(err)
	}
	id, err := format.NewMessageID(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var sent []string
	client := AMQClient{Path: "amq", Run: func(_ context.Context, c edge.Command) edge.CommandReply {
		switch c.Args[0] {
		case "presence":
			return edge.CommandReply{ExitCode: usage.Some(0)}
		case "env":
			data, _ := json.Marshal(environment{Root: w.Route.Root, RootID: w.Route.RootID,
				BaseRoot: w.Route.BaseRoot, BaseRootID: w.Route.BaseRootID})
			return edge.CommandReply{Stdout: data, ExitCode: usage.Some(0)}
		case "send":
			sent = append(sent, string(c.Stdin))
			data, _ := json.Marshal(map[string]any{"id": id, "root": w.Route.Root, "to": []string{"worker"}})
			return edge.CommandReply{Stdout: data, ExitCode: usage.Some(0)}
		default:
			return edge.CommandReply{Err: errors.New("unexpected AMQ command"), ExitCode: usage.Some(1)}
		}
	}}
	readerCalls := 0
	failing := false
	reader := Reader{Command: []string{"test-reader"}, Run: func(_ context.Context, _ edge.Command) edge.CommandReply {
		readerCalls++
		if failing {
			return edge.CommandReply{ExitCode: usage.Some(6), Err: errors.New("exit status 6")}
		}
		body := `{"msgs":[{"ts":"100.000001","sender":"alice","text":"first notice"}]}`
		if readerCalls > 1 {
			body = `{"msgs":[{"ts":"100.000001","sender":"alice","text":"first notice"},{"ts":"100.000002","sender":"alice","text":"second notice"}]}`
		}
		return edge.CommandReply{Stdout: []byte(body), ExitCode: usage.Some(0)}
	}}
	now := time.Date(2026, 7, 11, 12, 0, 0, 0, time.UTC)
	p := Poller{Registry: r, AMQ: client, Reader: reader, Alert: Recipient{Handle: "worker", Route: w.Route}, Now: func() time.Time { return now }}
	summary, err := p.Tick(context.Background())
	if err != nil || summary.Notices != 1 || summary.Watches != 2 || summary.Groups != 1 || len(sent) != 1 || readerCalls != 1 {
		t.Fatalf("first poll: %+v, %v", summary, err)
	}
	if !strings.Contains(sent[0], "first notice") || strings.Contains(sent[0], "second notice") {
		t.Fatalf("cursor included another reply: %s", sent[0])
	}
	summary, err = p.Tick(context.Background())
	if err != nil || summary.Notices != 1 || len(sent) != 2 || readerCalls != 2 {
		t.Fatalf("repeat poll duplicated a reply: %+v, %v", summary, err)
	}
	state, err := r.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if state.Watches[0].Delivered != 2 || state.Watches[0].LastTS != "100.000002" || state.Watches[0].LastMessageID != id {
		t.Fatalf("committed state: %+v", state.Watches[0])
	}
	data, err := os.ReadFile(filepath.Join(r.BaseRoot, DirName, "watches.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "first notice") || strings.Contains(string(data), "second notice") {
		t.Fatal("reply text entered durable AMQ state")
	}
	failing = true
	if _, err := p.Tick(context.Background()); !errors.Is(err, ErrSignInRequired) {
		t.Fatalf("authentication result: %v", err)
	}
	before := readerCalls
	summary, err = p.Tick(context.Background())
	if err != nil || summary.Skipped != 1 || readerCalls != before {
		t.Fatalf("backoff was not enforced: %+v, %v", summary, err)
	}
	state, err = r.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if state.Watches[0].LastTS != "100.000002" || len(sent) != 2 || len(state.Reads) != 1 || state.Reads[groupKey(w)].Reason != "sign_in_required" {
		t.Fatalf("authentication failure lost delivery or retry state: %+v", state)
	}
}

func TestArchiveHostBuildsExactLinksWithoutCredentials(t *testing.T) {
	t.Parallel()
	message := Message{Timestamp: "100.2", Sender: "Alice", ThreadTS: "99.000001"}
	link, ok := archiveLink("archive.example.invalid", "C123456", message)
	want := "https://archive.example.invalid/archives/C123456/p100200000?cid=C123456&thread_ts=99.000001"
	if !ok || link != want {
		t.Fatalf("exact archive link: %q, %v; want %q", link, ok, want)
	}
	host, err := NormalizeArchiveHost("HTTPS://archive.example.invalid/")
	if err != nil || host != "https://archive.example.invalid" {
		t.Fatalf("canonical archive host: %q (%v)", host, err)
	}
	body := noticeBody(Watch{Conversation: "C123456", ThreadTS: "99.000001"}, []Message{message}, host)
	if !strings.Contains(body, "<"+want+">") {
		t.Fatalf("notice omitted the archive link: %s", body)
	}
	message.Timestamp = "100.0000001"
	if _, ok := archiveLink(host, "C123456", message); ok {
		t.Fatal("timestamp was rounded into a different archive reply")
	}
	for _, host := range []string{
		"https://token@example.invalid",
		"http://example.invalid",
		"https://example.invalid/private?secret=yes",
	} {
		_, err := NormalizeArchiveHost(host)
		if err == nil || strings.Contains(err.Error(), "token") || strings.Contains(err.Error(), "secret=yes") {
			t.Fatalf("untrusted archive configuration or leaked detail: %v", err)
		}
	}
}

func TestHealthBackoffAndOneRecoveryAlert(t *testing.T) {
	t.Parallel()
	r := testBase(t)
	if _, err := r.Add(testSpec(r), time.Now()); err != nil {
		t.Fatal(err)
	}
	other := testSpec(r)
	other.Conversation = "G654321"
	if _, err := r.Add(other, time.Now()); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 7, 11, 12, 0, 0, 0, time.UTC)
	var notices []string
	notify := func(n healthNotice) (string, error) {
		notices = append(notices, n.Body)
		return "health-id", nil
	}
	first := "C123456/"
	second := "G654321/"
	err := r.ApplyHealth(map[string]groupResult{
		first:  {Failed: true, Reason: "sign_in_required"},
		second: {},
	}, 3*time.Minute, start, notify)
	if err != nil {
		t.Fatal(err)
	}
	// The second group starts failing only now. It must not inherit the
	// first group's age or prevent recovery when the first group succeeds.
	err = r.ApplyHealth(map[string]groupResult{
		first:  {Failed: true, Reason: "sign_in_required"},
		second: {Failed: true, Reason: "reader_failed"},
	}, 3*time.Minute, start.Add(3*time.Hour), notify)
	if err != nil {
		t.Fatal(err)
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "sign_in_required") {
		t.Fatalf("one conversation inherited another conversation's outage: %v", notices)
	}
	err = r.ApplyHealth(map[string]groupResult{
		first:  {},
		second: {Failed: true, Reason: "reader_failed"},
	}, 3*time.Minute, start.Add(4*time.Hour), notify)
	if err != nil {
		t.Fatal(err)
	}
	if len(notices) != 2 || !strings.Contains(notices[1], "recovered") {
		t.Fatalf("recovery was hidden by another failing conversation: %v", notices)
	}
	state, err := r.Snapshot()
	firstHealth := state.Reads[first].Outage
	secondHealth := state.Reads[second].Outage
	if err != nil || firstHealth == nil || secondHealth == nil ||
		!firstHealth.RecoveredAt.Equal(start.Add(4*time.Hour)) || !secondHealth.NotifiedAt.IsZero() {
		t.Fatalf("incorrect independent health state: %+v (%v)", state.Reads, err)
	}
	for _, at := range []time.Duration{5 * time.Hour, 6 * time.Hour} {
		if err := r.ApplyHealth(map[string]groupResult{first: {}, second: {}}, 3*time.Minute, start.Add(at), notify); err != nil {
			t.Fatal(err)
		}
	}
	if len(notices) != 2 {
		t.Fatalf("a healthy conversation repeated its alerts: %v", notices)
	}
	if initial := nextReadDelay(first, 1, 3*time.Minute, 0); initial < 3*time.Minute || initial > 3*time.Minute+45*time.Second {
		t.Fatalf("initial backoff: %s", initial)
	}
	if capped := nextReadDelay(first, 1, 30*time.Minute, 0); capped != 30*time.Minute {
		t.Fatalf("local backoff cap: %s", capped)
	}
	if providerDelay := nextReadDelay(first, 64, 3*time.Minute, time.Hour); providerDelay != time.Hour {
		t.Fatalf("provider retry-after was cut to the local cap: %s", providerDelay)
	}
}

func TestOutageAlertsOnceAcrossContinuedFailures(t *testing.T) {
	t.Parallel()
	r := testBase(t)
	w, err := r.Add(testSpec(r), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	group := groupKey(w)
	start := time.Date(2026, 7, 11, 12, 0, 0, 0, time.UTC)
	alerts := 0
	notify := func(healthNotice) (string, error) {
		alerts++
		return "alert-id", nil
	}
	failure := groupResult{Failed: true, Reason: "reader_failed"}
	if err := r.ApplyHealth(map[string]groupResult{group: failure}, time.Minute, start, notify); err != nil {
		t.Fatal(err)
	}
	if err := r.ApplyHealth(map[string]groupResult{group: failure}, time.Minute, start.Add(3*time.Hour+10*time.Minute), notify); err != nil {
		t.Fatal(err)
	}
	if err := r.ApplyHealth(map[string]groupResult{group: failure}, time.Minute, start.Add(6*time.Hour+20*time.Minute), notify); err != nil {
		t.Fatal(err)
	}
	if alerts != 1 {
		t.Fatalf("continued outage produced %d alerts, want one", alerts)
	}
}
