package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestHandoffSelectsFreeAllowedReviewerAndReusesIt(t *testing.T) {
	root := filepath.Join(t.TempDir(), "queue")
	publishReviewerBoard(t, root, reviewerBoardFixture{root: root})
	args := []string{"--root", root, "--me", "builder", "--id", "assignment", "--commit", strings.Repeat("a", 40), "--body", "ready"}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStderr := os.Stderr
	os.Stderr = w
	err = runHandoff(args)
	_ = w.Close()
	os.Stderr = oldStderr
	var stderr bytes.Buffer
	_, _ = stderr.ReadFrom(r)
	if err != nil {
		t.Fatalf("automatic handoff: %v; %s", err, stderr.String())
	}
	for _, want := range []string{"Selected reviewer codex-lead: 0 open review obligations", "agy: 1 open review obligations", "builder: builder", "claude: work requester", "codex: blocking dialog"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr lacks %q: %s", want, stderr.String())
		}
	}
	msgs := sentMessages(t, root, "builder")
	if len(msgs) != 1 || len(msgs[0].To) != 1 || msgs[0].To[0] != "codex-lead" || msgs[0].Kind != format.KindReviewRequest {
		t.Fatalf("selected outgoing review = %+v", msgs)
	}

	// A retry keeps the delivered reviewer even when its later capacity is bad.
	if err := os.RemoveAll(filepath.Join(root, "extensions", "board")); err != nil {
		t.Fatal(err)
	}
	if err := runHandoff(args); err != nil {
		t.Fatalf("retry with no current board: %v", err)
	}
	if got := sentMessages(t, root, "builder"); len(got) != 1 {
		t.Fatalf("retry sent another review: %+v", got)
	}
}

func TestHandoffRefusesWhenEveryAllowedReviewerIsExcluded(t *testing.T) {
	root := filepath.Join(t.TempDir(), "queue")
	publishReviewerBoard(t, root, reviewerBoardFixture{root: root})
	args := []string{"--root", root, "--me", "builder", "--id", "assignment", "--commit", strings.Repeat("a", 40), "--body", "ready"}
	writeTestContext(t, root, `{"dispatch":{"reviewers":["builder","claude","codex"]}}`)
	stderr, err := captureHandoffStderr(t, args)
	if code := GetExitCode(err); code != ExitActionRequired {
		t.Fatalf("all-excluded error = %v (exit %d)", err, code)
	}
	for _, want := range []string{"builder: builder", "claude: work requester", "codex: blocking dialog"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q: %s", want, stderr)
		}
	}
	if got := len(sentMessages(t, root, "builder")); got != 0 {
		t.Fatalf("refusal wrote %d reviews", got)
	}
}

func TestHandoffReviewerPoolRefusalsAndCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name    string
		config  string
		prepare func(*testing.T, string)
		want    string
	}{
		{name: "empty pool", config: `{"dispatch":{"reviewers":[]}}`, want: "dispatch.reviewers is empty"},
		{name: "malformed pool", config: `{"dispatch":{"reviewers":"agy"}}`, want: "dispatch.reviewers"},
		{name: "missing board", prepare: func(t *testing.T, root string) {
			if err := os.RemoveAll(filepath.Join(root, "extensions", "board")); err != nil {
				t.Fatal(err)
			}
		}, want: "board"},
		{name: "stale board", want: "board snapshot"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "queue")
			publishReviewerBoard(t, root, reviewerBoardFixture{root: root, stale: tc.name == "stale board"})
			if tc.config != "" {
				writeTestContext(t, root, tc.config)
			}
			if tc.prepare != nil {
				tc.prepare(t, root)
			}
			_, err := captureHandoffStderr(t, []string{"--root", root, "--me", "builder", "--id", "assignment", "--commit", strings.Repeat("a", 40), "--body", "ready"})
			if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v (exit %d), want %q", err, GetExitCode(err), tc.want)
			}
			if got := len(sentMessages(t, root, "builder")); got != 0 {
				t.Fatalf("refusal wrote %d reviews", got)
			}
		})
	}

	t.Run("explicit blocked reviewer only warns", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "queue")
		publishReviewerBoard(t, root, reviewerBoardFixture{root: root})
		stderr, err := captureHandoffStderr(t, []string{"--root", root, "--me", "builder", "--id", "assignment", "--to", "codex", "--commit", strings.Repeat("a", 40), "--body", "ready"})
		if err != nil || !strings.Contains(stderr, "reviewer capacity warning: codex: blocking dialog") {
			t.Fatalf("explicit handoff = %v; stderr = %s", err, stderr)
		}
		if got := sentMessages(t, root, "builder"); len(got) != 1 || got[0].To[0] != "codex" {
			t.Fatalf("explicit target review = %+v", got)
		}
	})

	t.Run("explicit target outside pool", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "queue")
		publishReviewerBoard(t, root, reviewerBoardFixture{root: root})
		_, err := captureHandoffStderr(t, []string{"--root", root, "--me", "builder", "--id", "assignment", "--to", "outsider", "--commit", strings.Repeat("a", 40), "--body", "ready"})
		if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "outside dispatch.reviewers") {
			t.Fatalf("outside-pool error = %v", err)
		}
	})
}

func TestHandoffUsesBaseReviewerAuthorityForNamedSession(t *testing.T) {
	base := filepath.Join(t.TempDir(), ".agent-mail")
	root := filepath.Join(base, "session1")
	publishReviewerBoard(t, root, reviewerBoardFixture{root: root, base: base, session: "session1"})
	writeTestContext(t, root, `{"agents":["builder","claude","codex-lead","codex","agy"]}`)
	args := []string{"--root", root, "--me", "builder", "--id", "assignment", "--commit", strings.Repeat("a", 40), "--body", "ready"}
	stderr, err := captureHandoffStderr(t, args)
	if err != nil {
		t.Fatalf("named-session automatic handoff: %v; %s", err, stderr)
	}
	if got := sentMessages(t, root, "builder"); len(got) != 1 || got[0].To[0] != "codex-lead" {
		t.Fatalf("base pool selected review = %+v", got)
	}
	if !strings.Contains(stderr, "Selected reviewer codex-lead@session1") {
		t.Fatalf("selection = %q", stderr)
	}
	_, err = captureHandoffStderr(t, append(args[:len(args)-2], "--to", "codex", "--session", "other", "--body", "ready"))
	if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "configured reviewer pool is local") {
		t.Fatalf("explicit --session error = %v", err)
	}
}

func TestHandoffBeadRetryPrecedesCapacityReads(t *testing.T) {
	root := filepath.Join(t.TempDir(), "queue")
	publishReviewerBoard(t, root, reviewerBoardFixture{root: root})
	args := []string{"--root", root, "--me", "builder", "--bead", "example", "--commit", strings.Repeat("a", 40), "--body", "ready"}
	if stderr, err := captureHandoffStderr(t, args); err != nil {
		t.Fatalf("automatic bead handoff: %v; %s", err, stderr)
	}
	if err := os.RemoveAll(filepath.Join(root, "extensions", "board")); err != nil {
		t.Fatal(err)
	}
	stderr, err := captureHandoffStderr(t, args)
	if err != nil {
		t.Fatalf("automatic bead retry: %v; %s", err, stderr)
	}
	if got := sentMessages(t, root, "builder"); len(got) != 1 || got[0].To[0] != "claude" {
		t.Fatalf("bead retry reviews = %+v", got)
	}
}

func TestHandoffAcceptsWatchConfirmedQuietBoard(t *testing.T) {
	root := filepath.Join(t.TempDir(), "queue")
	publishReviewerBoard(t, root, reviewerBoardFixture{root: root, oldAMQ: true})
	identity, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(root, identity, "0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	state, err := store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.WriteFreshness(state, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	stderr, err := captureHandoffStderr(t, []string{"--root", root, "--me", "builder", "--id", "assignment", "--commit", strings.Repeat("a", 40), "--body", "ready"})
	if err != nil {
		t.Fatalf("watch-confirmed handoff: %v; %s", err, stderr)
	}
	if !strings.Contains(stderr, "Selected reviewer codex-lead") {
		t.Fatalf("selection = %q", stderr)
	}
}

func TestHandoffExcludesUnusableStationEvidence(t *testing.T) {
	for _, tc := range []struct{ name, handle, want string }{
		{name: "model error", handle: "codex-lead", want: "model error"},
		{name: "plan limit", handle: "codex-lead", want: "plan limit"},
		{name: "stalled", handle: "codex-lead", want: "stalled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AM_ME", "")
			t.Setenv("AM_ROOT", filepath.Join(secureTempDirForTest(t), "environment-root"))
			t.Setenv("AMQ_GLOBAL_ROOT", filepath.Join(secureTempDirForTest(t), "global-root"))
			root := filepath.Join(secureTempDirForTest(t), "queue")
			publishReviewerBoard(t, root, reviewerBoardFixture{root: root, unusable: tc.handle, unusableKind: tc.name})
			stderr, err := captureHandoffStderr(t, []string{"--root", root, "--me", "builder", "--id", "assignment", "--commit", strings.Repeat("a", 40), "--body", "ready"})
			if err != nil {
				t.Fatalf("handoff: %v; %s", err, stderr)
			}
			if !strings.Contains(stderr, tc.handle+": "+tc.want) || !strings.Contains(stderr, "Selected reviewer agy") {
				t.Fatalf("exclusion/selection = %q", stderr)
			}
		})
	}
}

func TestHandoffRetryRequiresSameRequester(t *testing.T) {
	root := filepath.Join(t.TempDir(), "queue")
	publishReviewerBoard(t, root, reviewerBoardFixture{root: root})
	now := time.Now().UTC().Format(time.RFC3339Nano)
	writeQueuedTestMessage(t, root, thread.Entry{ID: "other-request", From: "agy", To: []string{"builder"}, Thread: "work/other", Kind: "todo", Created: now, Context: map[string]any{"bead": "example"}})
	// Publish the same bead/head from a different requester into the sent box.
	raw, err := (format.Message{Header: format.Header{ID: "other-handoff", From: "builder", To: []string{"codex-lead"}, Kind: "review_request", Created: now, Context: map[string]any{"handoff": map[string]any{"bead": "example", "request": "other-request", "requester": "agy", "commit": strings.Repeat("a", 40), "reviewer": "codex-lead"}}}, Body: "other\n"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "agents", "builder", "outbox", "sent", "other-handoff.md"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(root, "extensions", "board")); err != nil {
		t.Fatal(err)
	}
	_, err = captureHandoffStderr(t, []string{"--root", root, "--me", "builder", "--id", "assignment", "--commit", strings.Repeat("a", 40), "--body", "ready"})
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "board") {
		t.Fatalf("different-requester retry must read capacity: %v", err)
	}
}

func TestHandoffSelectionStaysInsideDeliveryLock(t *testing.T) {
	root := filepath.Join(t.TempDir(), "queue")
	publishReviewerBoard(t, root, reviewerBoardFixture{root: root})
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	authority, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	release, err := lockHandoffs(authority, "builder")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := captureHandoffStderr(t, []string{"--root", root, "--me", "builder", "--id", "assignment", "--commit", strings.Repeat("a", 40), "--body", "ready"})
		done <- err
	}()
	select {
	case err := <-done:
		release()
		_ = authority.Close()
		t.Fatalf("handoff completed outside the delivery lock: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	release()
	if err := authority.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("handoff did not resume after the delivery lock was released")
	}
}

func captureHandoffStderr(t *testing.T, args []string) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	runErr := runHandoff(args)
	_ = w.Close()
	os.Stderr = old
	var out bytes.Buffer
	_, _ = out.ReadFrom(r)
	return out.String(), runErr
}

func writeTestContext(t *testing.T, root, raw string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
}

type reviewerBoardFixture struct {
	root, base, session string
	stale               bool
	oldAMQ              bool
	unusable            string
	unusableKind        string
}

func publishReviewerBoard(t *testing.T, root string, fixture reviewerBoardFixture) {
	t.Helper()
	useTestBoardCompanion(t)
	if fixture.root != "" {
		root = fixture.root
	}
	base := fixture.base
	if base == "" {
		base = root
	}
	session := fixture.session
	stale := fixture.stale
	now := time.Now().UTC().Truncate(time.Second)
	for _, dir := range []string{filepath.Join(root, "meta"), filepath.Join(base, "meta"), filepath.Join(base, "agents")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, "agents", "builder", "outbox", "sent"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"builder", "claude", "codex-lead", "codex", "agy"} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatal(err)
		}
	}
	writeTestContext(t, base, `{"dispatch":{"reviewers":["builder","claude","codex-lead","codex","agy"]}}`)
	writeQueuedTestMessage(t, root, thread.Entry{ID: "assignment", From: "claude", To: []string{"builder"}, Thread: "work/example", Kind: "todo", Created: now.Add(-time.Minute).Format(time.RFC3339Nano), Context: map[string]any{"bead": "example"}})
	writeQueuedTestMessage(t, root, thread.Entry{ID: "existing-review", From: "builder", To: []string{"agy"}, Thread: "work/other", Kind: "review_request", Created: now.Add(-time.Minute).Format(time.RFC3339Nano), Context: map[string]any{"commit": strings.Repeat("b", 40), "bead": "other"}})
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(t.TempDir(), "home")
	t.Setenv("HOME", home)
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".amq", "board-host-id"), []byte("0123456789abcdef0123456789abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, identity, "0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	base = store.BaseRoot
	if err := store.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	initial, err := store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	roster := make([]board.RosterEntry, 0, 5)
	for _, handle := range []string{"builder", "claude", "codex-lead", "codex", "agy"} {
		entry := board.RosterEntry{Session: session, Handle: handle, ValidHandle: true, Counted: true, PresenceSource: "notifier_live", LastReadAt: now}
		if handle == "codex" {
			entry.Dialog = &board.RosterDialog{State: "open", What: "permission"}
		}
		roster = append(roster, entry)
	}
	observedAt := now
	if stale || fixture.oldAMQ {
		observedAt = now.Add(-board.FreshnessWindow(board.DefaultConfig()) - time.Hour)
	}
	acquisition := board.Acquisition{ProjectID: initial.ProjectID, UsageState: "ready", Input: board.Input{Dir: root, Now: now, Config: board.DefaultConfig(), Results: []board.NamedResult{{Name: "amq", Result: board.Result{Status: board.StatusOK, ObservedAt: observedAt, AMQ: &board.AMQContext{Sessions: []board.SessionInfo{{Name: session, Path: root}}}, Roster: roster}}}}}
	acquisition.Usage = &board.UsageView{Fleet: []board.Usage{{Window: usage.Window5h, AsOf: now}}}
	for _, handle := range []string{"builder", "claude", "codex-lead", "codex", "agy"} {
		if handle == fixture.unusable {
			continue
		}
		acquisition.Usage.Accounts = append(acquisition.Usage.Accounts, board.AccountUsage{Key: handle, Workers: []board.WorkerUsage{{Session: session, Handle: handle, Usage: []board.Usage{{Window: usage.Window5h, AsOf: now}}}}})
	}
	for _, id := range []string{"assignment", "existing-review"} {
		raw, err := os.ReadFile(filepath.Join(root, "agents", map[string]string{"assignment": "builder", "existing-review": "agy"}[id], "inbox", "new", id+".md"))
		if err != nil {
			t.Fatal(err)
		}
		message, err := format.ParseMessage(raw)
		if err != nil {
			t.Fatal(err)
		}
		entry := headerTestEntry(message.Header, message.Body)
		evidence, err := json.Marshal(entry)
		digest := sha256.Sum256(evidence)
		acquisition.Messages = append(acquisition.Messages, board.MessageFromEntry(base, root, session, entry, hex.EncodeToString(digest[:])))
		if err != nil {
			t.Fatal(err)
		}
		acquisition.Evidence = append(acquisition.Evidence, evidence)
	}
	for i := range roster {
		if roster[i].Handle != fixture.unusable {
			continue
		}
		switch fixture.unusableKind {
		case "plan limit":
			roster[i].PresenceAgeSeconds = (3 * time.Hour).Seconds()
			roster[i].LastReadAt = now.Add(-3 * time.Hour)
		case "stalled":
			roster[i].UnreadCount, roster[i].EligibleCount = 1, 1
			roster[i].OldestEligibleUnreadAt = now.Add(-3 * time.Hour)
			roster[i].LastReadAt = now.Add(-4 * time.Hour)
		}
	}
	if fixture.unusable != "" {
		switch fixture.unusableKind {
		case "plan limit":
			resets := now.Add(time.Hour)
			acquisition.Usage.Accounts = append(acquisition.Usage.Accounts, board.AccountUsage{
				Key: "limited", Limits: []usage.Limit{{Kind: "reached", Name: "five_hour", AsOf: now.Add(-2 * time.Hour), ResetsAt: &resets}},
				Workers: []board.WorkerUsage{{Session: session, Handle: fixture.unusable, Usage: []board.Usage{{Window: usage.Window5h, AsOf: now.Add(-2 * time.Hour)}}}},
			})
		case "model error":
			acquisition.Input.Results[0].Result.AMQ.Conversations = []board.Conversation{{Session: session, Handle: fixture.unusable, Provider: usage.Pi, ID: "native", State: "ready", SessionFile: "transcript"}}
			acquisition.Usage = &board.UsageView{ModelStops: map[string]usage.PiModelStop{"transcript": {SessionID: "native", Detail: "provider timeout", At: now}}}
		}
	}
	acquisition.Input.Results[0].Result.Roster = roster
	_, err = store.PublishPass(t.Context(), acquisition, board.Snapshot{}, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if stale {
		if err := os.WriteFile(filepath.Join(home, ".amq", board.ConfigFile), []byte(`{"liveness_window":"1ns"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func headerTestEntry(hdr format.Header, body string) thread.Entry {
	return thread.Entry{ID: hdr.ID, Thread: hdr.Thread, From: hdr.From, To: hdr.To, Subject: hdr.Subject, Kind: hdr.Kind, Body: body, Created: hdr.Created, Context: hdr.Context}
}

func writeQueuedTestMessage(t *testing.T, root string, entry thread.Entry) {
	t.Helper()
	raw, err := (format.Message{Header: format.Header{ID: entry.ID, From: entry.From, To: entry.To, Thread: entry.Thread, Kind: entry.Kind, Created: entry.Created, Context: entry.Context}, Body: entry.Body}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "agents", entry.To[0], "inbox", "new", entry.ID+".md")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func sentMessages(t *testing.T, root, agent string) []format.Header {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(root, "agents", agent, "outbox", "sent", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	var out []format.Header
	for _, path := range matches {
		hdr, err := format.ReadHeaderFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Kind == format.KindReviewRequest {
			out = append(out, hdr)
		}
	}
	return out
}
