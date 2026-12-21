package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// The fleet showed resolved requests remaining owned for days while the live
// request on the same thread had to stay open. The command must settle only
// the exact resolved obligation through real delivery, not its whole thread.
func TestThreadSettleStaleResolvedUsesBoardAuthority(t *testing.T) {
	t.Setenv("AM_ME", "worker")
	root := initializedSendMailboxRoot(t, "requester", "worker", "other-requester", "other-seat")
	requests := []struct{ from, to, thread, bead, subject string }{
		{"requester", "worker", "p2p/requester__worker", "demo-done", "completed work"},
		{"requester", "worker", "p2p/requester__worker", "demo-live", "still active work"},
		{"other-requester", "other-seat", "p2p/other-requester__other-seat", "demo-other", "another seat's completed work"},
		{"other-requester", "worker", "work/other-session", "demo-remote", "same handle in another session"},
	}
	for _, request := range requests {
		runSendJSONForTest(t, "--root", root, "--me", request.from, "--to", request.to,
			"--thread", request.thread, "--kind", "todo", "--subject", request.subject,
			"--context", `{"task_ref":"`+request.bead+`"}`, "--body", request.subject, "--json")
	}
	beforeOther := staleInboxIDs(t, root, "other-requester")

	publishStaleSettleBoard(t, root, requests, "", "s2")
	text, _ := captureOutput(t, func() error {
		return runThread([]string{"settle", "--stale-resolved", "--root", root, "--me", "worker", "--dry-run", "--owed-by", "worker,other-seat"})
	})
	if !strings.Contains(text, "p2p/requester__worker") || !strings.Contains(text, "resolved: Completed work done") || !strings.Contains(text, "not yours: ") {
		t.Fatalf("text output omitted candidate authority: %s", text)
	}
	stdout, stderr := captureOutput(t, func() error {
		return runThread([]string{"settle", "--stale-resolved", "--root", root, "--me", "worker", "--dry-run", "--json"})
	})
	if stderr != "" {
		t.Fatalf("dry-run stderr: %s", stderr)
	}
	var preview staleSettleResult
	if err := json.Unmarshal([]byte(stdout), &preview); err != nil {
		t.Fatalf("dry-run JSON: %v\n%s", err, stdout)
	}
	if len(preview.Settled) != 3 || !preview.DryRun || preview.Settled[0].Status != "would settle" || preview.Settled[1].Status != "not yours" || preview.Settled[2].Status != "not yours" {
		t.Fatalf("dry-run candidates = %+v", preview.Settled)
	}
	if !strings.Contains(preview.Settled[1].SettleCommand, "--me other-seat") || preview.Settled[0].Reason != "Completed work done" {
		t.Fatalf("dry-run omitted board resolution authority: %+v", preview.Settled)
	}
	if got := staleInboxIDs(t, root, "requester"); len(got) != 0 {
		t.Fatalf("dry-run delivered into the new inbox: %v", got)
	}
	if got, _ := filepath.Glob(filepath.Join(fsq.AgentInboxCur(root, "requester"), "*.md")); len(got) != 0 {
		t.Fatalf("dry-run delivered into the drained inbox: %v", got)
	}
	if got := staleInboxIDs(t, root, "other-requester"); strings.Join(got, ",") != strings.Join(beforeOther, ",") {
		t.Fatalf("dry-run changed another seat: %v", got)
	}

	// Reacquire the same published snapshot after the dry-run; it is not live
	// evidence that the original obligations closed.
	publishStaleSettleBoard(t, root, nil, "", "s2")
	var settled staleSettleResult
	stdout, stderr = captureOutput(t, func() error {
		return runThread([]string{"settle", "--stale-resolved", "--root", root, "--me", "worker", "--owed-by", "worker,other-seat", "--json"})
	})
	if stderr != "" {
		t.Fatalf("settle stderr: %s", stderr)
	}
	if err := json.Unmarshal([]byte(stdout), &settled); err != nil {
		t.Fatalf("settle JSON: %v\n%s", err, stdout)
	}
	if len(settled.Settled) != 3 || settled.Settled[0].Status != "settled" || settled.Settled[1].Status != "not yours" || settled.Settled[2].Status != "not yours" || settled.Settled[0].MessageID == "" {
		t.Fatalf("settle candidates = %+v", settled.Settled)
	}

	replyPaths, err := filepath.Glob(filepath.Join(root, "agents", "requester", "*", "*", settled.Settled[0].MessageID+".md"))
	if err != nil || len(replyPaths) != 1 {
		t.Fatalf("reply copies = %v, err = %v", replyPaths, err)
	}
	replyRaw, err := os.ReadFile(replyPaths[0])
	if err != nil {
		t.Fatal(err)
	}
	reply, err := format.ParseMessage(replyRaw)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Body != board.SettledReplyBody()+"\n" || reply.Header.Notify != format.NotifyPassive || len(reply.Header.Refs) != 1 || reply.Header.Refs[0] != preview.Settled[0].OpenerID {
		t.Fatalf("reply did not close only the resolved request: %+v body=%q", reply.Header, reply.Body)
	}
	publishStaleSettleBoard(t, root, nil, "", "s2")
	view, err := staleBoardStore(t, root).ReadView(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	open := staleOpenRequests(view.RequestView(time.Now().UTC()))
	var live *board.Request
	for id, request := range open {
		switch id {
		case preview.Settled[0].OpenerID:
			t.Fatalf("resolved request remains open after its exact reply: %+v", open)
		case preview.Settled[1].OpenerID:
		case settled.Settled[2].OpenerID:
		default:
			live = &request
		}
	}
	if live == nil || live.Message.Subject != "still active work" || live.ObligationState != "open" {
		t.Fatalf("live request changed: %+v; all open: %+v", live, open)
	}
	if len(staleInboxIDs(t, root, "other-requester")) != len(beforeOther) {
		t.Fatal("another session received a settlement reply")
	}
}

func TestThreadSettleStaleResolvedOwnerProofRejectsAgentSession(t *testing.T) {
	for _, marker := range ownerProofAgentMarkers() {
		t.Run(marker, func(t *testing.T) {
			clearSendMailboxTestEnv(t)
			root := initializedSendMailboxRoot(t, "requester", reservedHumanHandle)
			setOptionalEnv(t, envMe, "", false)
			t.Setenv(marker, "plain-agent-session")
			before := threadSettleOwnerWriteSnapshot(t, root)
			err := runThread([]string{"settle", "--stale-resolved", "--root", root, "--me", reservedHumanHandle, "--dry-run"})
			if err == nil || GetExitCode(err) != ExitContextMismatch || !strings.Contains(err.Error(), "outside an agent session") {
				t.Fatalf("agent stale settlement error = %v (exit %d)", err, GetExitCode(err))
			}
			if after := threadSettleOwnerWriteSnapshot(t, root); after != before {
				t.Fatalf("agent stale settlement changed owner files:\nbefore: %s\nafter:  %s", before, after)
			}
		})
	}
}

// Review PR #2088: an explicit plan for s2 must not override the caller's
// source pin, even when it otherwise passes normal requester/owner lookup.
func TestThreadSettleStaleSettlementHonorsSourcePin(t *testing.T) {
	t.Setenv("AM_ME", "worker")
	base := t.TempDir()
	localRoot := initializedSendMailboxRoot(t, "requester", "worker")
	foreignRoot := filepath.Join(base, "s2")
	for _, agent := range []string{"requester", "worker"} {
		if err := fsq.EnsureAgentDirs(foreignRoot, agent); err != nil {
			t.Fatal(err)
		}
	}
	configureSendTestRoot(t, foreignRoot, "requester", "worker")
	sent := runSendJSONForTest(t, "--root", foreignRoot, "--me", "requester", "--to", "worker",
		"--thread", "work/foreign", "--kind", "todo", "--subject", "foreign work", "--body", "foreign work", "--json")
	pinSendSessionForTest(t, base, localRoot, "s1")
	foreignID, err := fsq.StableTreeIdentity(foreignRoot)
	if err != nil {
		t.Fatal(err)
	}
	plan := &board.Settlement{RootIdentity: foreignID, Session: "s2", OwedBy: "worker", RequestID: sent["id"].(string)}
	before, err := thread.CollectAll([]thread.ScanRoot{{Root: foreignRoot}}, time.Now().UTC().Add(-time.Hour), nil, nil)
	beforeOpen := thread.ReduceObligations([]thread.ScanRoot{{Root: foreignRoot}}, before.Entries, time.Now().UTC().Add(-time.Hour), nil).Obligations
	if err != nil || len(before.Entries) != 1 || len(beforeOpen) != 1 || !beforeOpen[0].Open() {
		t.Fatalf("foreign opener = %+v, obligations = %+v, err = %v", before.Entries, beforeOpen, err)
	}
	_, _ = captureOutput(t, func() error {
		if _, err := deliverStaleSettlement(&commonFlags{Root: foreignRoot}, plan); err == nil {
			t.Fatal("a foreign session overrode the source pin")
		}
		return nil
	})
	after, err := thread.CollectAll([]thread.ScanRoot{{Root: foreignRoot}}, time.Now().UTC().Add(-time.Hour), nil, nil)
	afterOpen := thread.ReduceObligations([]thread.ScanRoot{{Root: foreignRoot}}, after.Entries, time.Now().UTC().Add(-time.Hour), nil).Obligations
	if err != nil || len(afterOpen) != 1 || !afterOpen[0].Open() {
		t.Fatalf("foreign request changed = %+v, err = %v", afterOpen, err)
	}

	if replies, _ := filepath.Glob(filepath.Join(fsq.AgentInboxNew(foreignRoot, "requester"), "*.md")); len(replies) != 0 {
		t.Fatalf("foreign settlement delivered a reply: %v", replies)
	}
	for _, root := range []string{localRoot, foreignRoot} {
		if replies, _ := filepath.Glob(filepath.Join(fsq.AgentOutboxSent(root, "worker"), "*.md")); len(replies) != 0 {
			t.Fatalf("foreign settlement wrote a reply: %v", replies)
		}
	}
}

// The delivery guard compares physical roots, never path spelling or a
// prefix. A later reply error is separate from this guard's root decision.
func TestDeliverStaleSettlementRootIdentity(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "root")
	prefix := root + "-suffix"
	for _, dir := range []string{root, prefix} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	rootID, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name      string
		caller    string
		planRoot  string
		planID    string
		wantMatch bool
		wantSub   string
	}{
		{name: "prefix-only sibling", caller: prefix, planID: rootID, wantSub: "differs from caller root"},
		{name: "unresolvable root", caller: filepath.Join(base, "missing"), planID: rootID, wantSub: "differs from caller root"},
		{name: "legacy root without identity", caller: root, planRoot: root, planID: "", wantSub: "root identity is missing"},
	}
	alias := filepath.Join(base, "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Logf("symlink row unavailable: %v", err)
	} else {
		tests = append(tests, struct {
			name      string
			caller    string
			planRoot  string
			planID    string
			wantMatch bool
			wantSub   string
		}{name: "raw symlinked root", caller: alias, planID: rootID, wantMatch: true})
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := deliverStaleSettlement(&commonFlags{Root: test.caller}, &board.Settlement{Root: test.planRoot, RootIdentity: test.planID, OwedBy: "worker", RequestID: "not-present"})
			mismatch := err != nil && strings.Contains(err.Error(), "differs from caller root")
			if test.wantMatch {
				if mismatch {
					t.Fatalf("same physical root refused: %v", err)
				}
				return
			}
			if GetExitCode(err) != ExitContextMismatch || err == nil || !strings.Contains(err.Error(), test.wantSub) {
				t.Fatalf("caller root guard error = %v (exit %d), want %q (exit %d)", err, GetExitCode(err), test.wantSub, ExitContextMismatch)
			}
		})
	}
}

// Review PR #2088: a base/session pin matching an explicit child root is a
// valid source. It selects only the child's exact participants for writes.
func TestThreadSettleStaleResolvedAcceptsPinnedChild(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "s1")
	for _, agent := range []string{"requester", "worker"} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatal(err)
		}
	}
	configureSendTestRoot(t, root, "requester", "worker")
	otherRoot := filepath.Join(base, "s2")
	for _, agent := range []string{"other-requester", "worker"} {
		if err := fsq.EnsureAgentDirs(otherRoot, agent); err != nil {
			t.Fatal(err)
		}
	}
	configureSendTestRoot(t, otherRoot, "other-requester", "worker")
	requests := []struct{ from, to, thread, bead, subject string }{
		{"requester", "worker", "work/own", "demo-done", "own completed work"},
		{"other-requester", "worker", "work/other-session", "demo-remote", "same handle in another session"},
	}
	for _, request := range requests {
		atRoot := root
		if request.from == "other-requester" {
			atRoot = otherRoot
		}
		runSendJSONForTest(t, "--root", atRoot, "--me", request.from, "--to", request.to,
			"--thread", request.thread, "--kind", "todo", "--subject", request.subject,
			"--context", `{"task_ref":"`+request.bead+`"}`, "--body", request.subject, "--json")
	}
	baseID, err := resolveTreeIdentityToken(base)
	if err != nil {
		t.Fatal(err)
	}
	rootID, err := resolveTreeIdentityToken(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(envBaseRoot, base)
	t.Setenv(envBaseRootID, baseID)
	t.Setenv(envRoot, root)
	t.Setenv(envRootID, rootID)
	t.Setenv(envSession, "s1")
	t.Setenv("AM_ME", "worker")
	store := publishStaleSettleBoard(t, root, requests, "s1", "s2")
	view, err := store.ReadView(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	candidates := board.SettledRequests(view.RequestView(time.Now().UTC()), "worker", "s1", root, nil)
	if len(candidates) != 2 || candidates[0].NotYours || !candidates[1].NotYours {
		t.Fatalf("pinned child authority = %+v", candidates)
	}
	preview, _ := captureOutput(t, func() error {
		if err := runThread([]string{"settle", "--stale-resolved", "--root", root, "--me", "worker", "--dry-run"}); err != nil {
			t.Fatalf("valid pinned child preview refused: %v", err)
		}
		return nil
	})

	if !strings.Contains(preview, "not yours:") || len(staleInboxIDs(t, root, "requester")) != 0 {
		t.Fatalf("pinned preview = %s", preview)
	}
	publishStaleSettleBoard(t, root, nil, "s1", "s2")
	_, _ = captureOutput(t, func() error {
		if err := runThread([]string{"settle", "--stale-resolved", "--root", root, "--me", "worker"}); err != nil {
			t.Fatalf("valid pinned child refused: %v", err)
		}
		return nil
	})
	if len(staleInboxIDs(t, root, "requester")) != 1 || len(staleInboxIDs(t, otherRoot, "other-requester")) != 0 {
		t.Fatal("pinned child settled outside its exact root")
	}
}

func staleOpenRequests(view board.RequestView) map[string]board.Request {
	result := map[string]board.Request{}
	for _, request := range append(append(view.Recent, view.Older...), view.Undated...) {
		if request.Open {
			result[request.Message.ID] = request
		}
	}
	return result
}

func staleInboxIDs(t *testing.T, root, agent string) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(fsq.AgentInboxNew(root, agent), "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(matches))
	for _, match := range matches {
		ids = append(ids, strings.TrimSuffix(filepath.Base(match), ".md"))
	}
	return ids
}

func staleBoardStore(t *testing.T, root string) board.Store {
	t.Helper()
	useTestBoardCompanion(t)
	identity, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(root, identity, "00000000000000000000000000000001")
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func publishStaleSettleBoard(t *testing.T, root string, requests []struct{ from, to, thread, bead, subject string }, localSession, otherSession string) board.Store {
	return publishStaleSettleBoardAt(t, root, requests, localSession, otherSession, time.Now().UTC())
}

func publishStaleSettleBoardAt(t *testing.T, root string, requests []struct{ from, to, thread, bead, subject string }, localSession, otherSession string, now time.Time) board.Store {
	t.Helper()
	scanRoot := root
	boardRoot := root
	if localSession != "" {
		boardRoot = baseRootOf(root)
	}
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	root = resolvedRoot
	store := staleBoardStore(t, boardRoot)
	boardRoot = store.BaseRoot
	if requests != nil {
		if err := store.Init(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	initial, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	facts := []board.Item{
		{Source: "beads", Ref: board.Ref{Kind: board.RefBead, ID: "demo-done"}, Title: "Completed work", State: board.StateDone, Owner: board.Owner{Kind: board.OwnerAgent, Handle: "worker"}, UpdatedAt: now},
		{Source: "github", Ref: board.Ref{Kind: board.RefForge, ID: "github.com/octo/demo#42"}, State: board.StateDone, Reason: board.Reason{Field: "mergedAt", Text: "merged", Since: now}, Relations: []board.Relation{{Kind: board.RelationSameWork, To: board.Ref{Kind: board.RefBead, ID: "demo-done"}}}},
		{Source: "beads", Ref: board.Ref{Kind: board.RefBead, ID: "demo-live"}, Title: "Live work", State: board.StateActive, UpdatedAt: now},
		{Source: "beads", Ref: board.Ref{Kind: board.RefBead, ID: "demo-other"}, Title: "Other work", State: board.StateDone, UpdatedAt: now},
		{Source: "beads", Ref: board.Ref{Kind: board.RefBead, ID: "demo-remote"}, Title: "Other-session work", State: board.StateDone, UpdatedAt: now},
	}
	acquisition := board.Acquisition{ProjectID: initial.ProjectID, Input: board.Input{Now: now, Known: map[string]string{"demo-done": "closed", "demo-live": "in_progress", "demo-other": "closed", "demo-remote": "closed"}, Results: []board.NamedResult{
		{Name: "amq", Result: board.Result{Status: board.StatusOK, ObservedAt: now, AMQ: &board.AMQContext{BaseRoot: root, Sessions: []board.SessionInfo{{Name: otherSession, Path: filepath.Join(boardRoot, otherSession)}}}}},
		{Name: "beads", Result: board.Result{Status: board.StatusOK, Namespace: filepath.Join(root, ".beads"), ObservedAt: now, Items: facts}},
	}}}
	scan := threadOpenScanRoot(scanRoot)
	roots := []thread.ScanRoot{scan}
	if otherSession != "" {
		roots = append(roots, thread.ScanRoot{Root: filepath.Join(boardRoot, otherSession), Session: otherSession})
	}
	result, err := thread.CollectAll(roots, now.Add(-336*time.Hour), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range result.Entries {
		session := localSession
		atRoot := root
		if entry.Thread == "work/other-session" {
			session = otherSession
			atRoot = filepath.Join(boardRoot, otherSession)
		}
		for _, occurrence := range entry.Occurrences {
			if occurrence.Session == otherSession {
				session = otherSession
				atRoot = filepath.Join(boardRoot, otherSession)
			}
		}
		copies := []board.MessageCopy{}
		for _, agent := range entry.To {
			copies = append(copies, board.MessageCopy{Root: atRoot, Session: session, Agents: []string{entry.From, agent}})
		}
		message := board.MessageFromEntry(boardRoot, atRoot, session, entry, "")
		message.Copies = copies
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(raw)
		message.EvidenceHash = hex.EncodeToString(sum[:])
		acquisition.Evidence = append(acquisition.Evidence, raw)
		acquisition.Messages = append(acquisition.Messages, message)
	}
	if _, err := store.CommitState(context.Background(), acquisition); err != nil {
		t.Fatal(err)
	}
	if requests != nil && !now.Before(time.Now().UTC().Add(-time.Minute)) {
		published, err := store.Read()
		if err != nil {
			t.Fatal(err)
		}
		for id, task := range published.Tasks {
			for _, message := range acquisition.Messages {
				ref, _ := message.Context["task_ref"].(string)
				if strings.HasSuffix(task.Authority, ":"+ref) {
					if _, err := store.Apply(context.Background(), board.OwnerAction{Kind: "attach", TaskID: id, MessageKey: message.Key}); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
	}
	final, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.WriteFreshness(final, now); err != nil {
		t.Fatal(err)
	}
	home, err := amqhome.Dir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "board-host-id"), []byte("00000000000000000000000000000001"), 0o600); err != nil {
		t.Fatal(err)
	}
	return store
}

// Review PR #2088: a multi-recipient row has no exact command; stale or
// unreadable selected evidence must stop a real invocation before any mail.
func TestThreadSettleStaleResolvedRefusesUnprovenInput(t *testing.T) {
	t.Setenv("AM_ME", "worker")
	root := initializedSendMailboxRoot(t, "requester", "worker", "other-seat")
	requests := []struct{ from, to, thread, bead, subject string }{
		{"requester", "worker", "work/own", "demo-done", "own completed work"},
		{"requester", "worker,other-seat", "work/shared", "demo-other", "another seat's completed work"},
	}
	for _, request := range requests {
		runSendJSONForTest(t, "--root", root, "--me", request.from, "--to", request.to,
			"--thread", request.thread, "--kind", "todo", "--subject", request.subject,
			"--context", `{"task_ref":"`+request.bead+`"}`, "--body", request.subject, "--json")
	}
	before, err := filepath.Glob(filepath.Join(fsq.AgentInboxCur(root, "requester"), "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	store := publishStaleSettleBoard(t, root, requests, "", "s2")
	view, err := store.ReadView(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	candidates := board.SettledRequests(view.RequestView(time.Now().UTC()), "worker", "", root, nil)
	if len(candidates) != 2 || candidates[0].Settlement == nil || candidates[1].Settlement != nil {
		t.Fatalf("unresolved multi-recipient row has an executable plan: %+v", candidates)
	}
	var evidence string
	for _, request := range view.RequestView(time.Now().UTC()).Recent {
		if request.Message.Subject == "another seat's completed work" {
			if len(request.SettleBy) != 2 || request.SettleReason != "Other work done" || request.Settlement != nil {
				t.Fatalf("multi-recipient authority/reason lost: %+v", request)
			}
		}
		if request.Message.Subject == "own completed work" {
			evidence = request.Message.EvidenceHash
		}
	}
	text, _ := captureOutput(t, func() error {
		if err := runThread([]string{"settle", "--stale-resolved", "--root", root, "--me", "worker", "--dry-run"}); err != nil {
			t.Fatalf("nil-plan dry-run: %v", err)
		}
		return nil
	})
	if !strings.Contains(text, "unreadable: work/shared") || !strings.Contains(text, "Other work done") {
		t.Fatalf("nil-plan preview omitted resolution/owner: %s", text)
	}
	if _, err := deliverStaleSettlement(&commonFlags{Root: root}, nil); err == nil {
		t.Fatal("nil plan was dereferenced")
	}

	// Review PR #2088: keep evidence intact but older than the bound, with no
	// independent stamp to prove a fresh acquisition. Republished as an older
	// read-only fixture without changing request bodies or board authority.
	if err := ageStaleSettlePublication(store); err != nil {
		t.Fatal(err)
	}

	_, _ = captureOutput(t, func() error {
		err := runThread([]string{"settle", "--stale-resolved", "--root", root, "--me", "worker"})
		if err == nil || !strings.Contains(err.Error(), "old") {
			t.Fatalf("stale projection write error = %v", err)
		}
		return nil
	})
	if after, _ := filepath.Glob(filepath.Join(fsq.AgentInboxCur(root, "requester"), "*.md")); len(after) != len(before) {
		t.Fatalf("stale projection delivered mail: %v", after)
	}

	store = publishStaleSettleBoard(t, root, nil, "", "s2")
	if evidence == "" {
		t.Fatal("own completed work has no canonical evidence")
	}
	if err := os.Remove(filepath.Join(store.Dir, "evidence", evidence+".json")); err != nil {
		t.Fatal(err)
	}
	_, _ = captureOutput(t, func() error {
		err := runThread([]string{"settle", "--stale-resolved", "--root", root, "--me", "worker"})
		if err == nil || !strings.Contains(err.Error(), "evidence recovery required") {
			t.Fatalf("corrupt evidence write error = %v", err)
		}
		return nil
	})
	if after, _ := filepath.Glob(filepath.Join(fsq.AgentInboxCur(root, "requester"), "*.md")); len(after) != len(before) {
		t.Fatalf("unreadable evidence delivered mail: %v", after)
	}
}

// ageStaleSettlePublication builds the old, unproven-generation fixture from
// a publication's own validated facts. It rewrites no message or request.
func ageStaleSettlePublication(store board.Store) error {
	raw, err := os.ReadFile(filepath.Join(store.Dir, "snapshot.json"))
	if err != nil {
		return err
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		return err
	}
	document["published_at"] = time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339Nano)
	raw, err = json.MarshalIndent(document, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if err := os.WriteFile(filepath.Join(store.Dir, "snapshot.json"), raw, 0o600); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(store.Dir, "journal.jsonl")); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Remove(filepath.Join(store.Dir, board.FreshnessFile)); err != nil && !os.IsNotExist(err) {
		return err
	}
	verified, err := store.ReadPublication(context.Background(), board.Snapshot{})
	if err != nil {
		return err
	}
	return store.WriteFreshness(verified, verified.PublishedAt.Add(time.Nanosecond))
}

// Happy path + scope guard for agent-message-queue-7p97: a builder running
// `amq thread settle --stale-resolved` settles its own exact merged-head
// review_request, leaves an older-head review_request open, and does not gain
// requester execution authority over an unrelated done todo.
func TestThreadSettleStaleResolvedAllowsRequesterForMergedReviewOnly(t *testing.T) {
	t.Setenv("AM_ME", "builder")
	root := initializedSendMailboxRoot(t, "builder", "reviewer", "other-reviewer")
	const mergedHead = "0393436255f87bf516415071514abb95aebbebbc"
	const olderHead = "22803325564ee6118b76abe9a9ecd9b4150d7848"
	const mergeSHA = "53b1bdf9a42d0b4c181a1bdf1055e744d7342a6d"

	olderReq := runSendJSONForTest(t, "--root", root, "--me", "builder", "--to", "other-reviewer",
		"--thread", "topic/older", "--kind", "review_request", "--subject", "Review older head",
		"--context", `{"handoff":{"commit":"`+olderHead+`","reviewer":"other-reviewer"},"task_ref":"demo-zfuj"}`,
		"--body", "older head", "--json")["id"].(string)
	currentReq := runSendJSONForTest(t, "--root", root, "--me", "builder", "--to", "reviewer",
		"--thread", "p2p/builder__reviewer", "--kind", "review_request", "--subject", "Review merged head",
		"--context", `{"handoff":{"commit":"`+mergedHead+`","reviewer":"reviewer"},"task_ref":"demo-zfuj"}`,
		"--body", "merged head", "--json")["id"].(string)
	doneTodo := runSendJSONForTest(t, "--root", root, "--me", "builder", "--to", "reviewer",
		"--thread", "work/unrelated", "--kind", "todo", "--subject", "Unrelated done todo",
		"--context", `{"task_ref":"demo-done"}`, "--body", "done todo", "--json")["id"].(string)

	now := time.Now().UTC()
	store := staleBoardStore(t, root)
	root = store.BaseRoot
	if err := store.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	initial, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	acquisition := board.Acquisition{
		ProjectID: initial.ProjectID,
		Input: board.Input{
			Now:   now,
			Known: map[string]string{"demo-zfuj": "closed", "demo-done": "closed"},
			Results: []board.NamedResult{
				{Name: "amq", Result: board.Result{Status: board.StatusOK, ObservedAt: now, AMQ: &board.AMQContext{BaseRoot: root}}},
				{Name: "beads", Result: board.Result{
					Status:     board.StatusOK,
					Namespace:  filepath.Join(root, ".beads"),
					ObservedAt: now,
					BeadIDs:    map[string]string{"demo-zfuj": "closed", "demo-done": "closed"},
					Items: []board.Item{
						{Source: "beads", Ref: board.Ref{Kind: board.RefBead, ID: "demo-done"}, Title: "Done todo", State: board.StateDone, UpdatedAt: now},
						{Source: "beads", Ref: board.Ref{Kind: board.RefBead, ID: "demo-zfuj"}, Title: "Merged bead", State: board.StateDone, UpdatedAt: now},
					},
				}},
				{Name: "github", Result: board.Result{Status: board.StatusOK, ObservedAt: now, Items: []board.Item{{
					Ref:    board.Ref{Kind: board.RefForge, ID: "github.com/example/project#2268"},
					Source: "github",
					State:  board.StateDone,
					Evidence: []board.Evidence{
						{Field: "type", Value: board.ForgePullRequest, URL: "https://github.com/example/project/pull/2268"},
						{Field: "headRefOid", Value: mergedHead},
						{Field: "merge_sha", Value: mergeSHA},
						{Field: "baseRefName", Value: "main"},
						{Field: "defaultBranch", Value: "main"},
						{Field: "default_base_merge", Value: "true"},
						{Field: "mergedAt", Value: now.Add(-10 * time.Minute).Format(time.RFC3339)},
					},
				}}}},
			},
		},
	}
	scan, err := thread.CollectAll([]thread.ScanRoot{{Root: root}}, time.Time{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range scan.Entries {
		msg := board.MessageFromEntry(root, root, "", entry, "")
		msg.Copies = []board.MessageCopy{{Root: root, Agents: append([]string{entry.From}, entry.To...)}}
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(raw)
		msg.EvidenceHash = hex.EncodeToString(sum[:])
		acquisition.Evidence = append(acquisition.Evidence, raw)
		acquisition.Messages = append(acquisition.Messages, msg)
	}
	if _, err := store.CommitState(context.Background(), acquisition); err != nil {
		t.Fatal(err)
	}
	final, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.WriteFreshness(final, now); err != nil {
		t.Fatal(err)
	}
	home, err := amqhome.Dir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "board-host-id"), []byte("00000000000000000000000000000001"), 0o600); err != nil {
		t.Fatal(err)
	}

	stdout, stderr := captureOutput(t, func() error {
		return runThread([]string{"settle", "--stale-resolved", "--root", root, "--me", "builder", "--json"})
	})
	if stderr != "" {
		t.Fatalf("stderr: %s", stderr)
	}
	var res staleSettleResult
	if err := json.Unmarshal([]byte(stdout), &res); err != nil {
		t.Fatalf("decode JSON: %v\n%s", err, stdout)
	}
	byOpener := map[string]staleSettleEntry{}
	for _, entry := range res.Settled {
		byOpener[entry.OpenerID] = entry
	}
	if got := byOpener[currentReq]; got.Status != "settled" || got.MessageID == "" {
		t.Fatalf("merged review request not settled by requester: %+v (all=%+v)", got, res.Settled)
	}
	if got := byOpener[doneTodo]; got.Status != "not yours" || got.MessageID != "" {
		t.Fatalf("unrelated done todo settled by requester: %+v", got)
	}
	if _, found := byOpener[olderReq]; found {
		t.Fatalf("older-head review request appeared in stale-resolved candidates: %+v", res.Settled)
	}

	_, red, err := thread.ScanObligations([]thread.ScanRoot{{Root: root}}, time.Time{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	openByID := map[string]bool{}
	for _, ob := range red.Obligations {
		openByID[ob.Opener.ID] = ob.Open()
	}
	if openByID[currentReq] {
		t.Fatalf("merged review request %s still open after requester stale-resolved", currentReq)
	}
	if !openByID[olderReq] {
		t.Fatalf("older-head review request %s was closed", olderReq)
	}
	if !openByID[doneTodo] {
		t.Fatalf("unrelated done todo %s was closed by requester", doneTodo)
	}
}
