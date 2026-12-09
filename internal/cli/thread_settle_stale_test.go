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
	}
	for _, request := range requests {
		runSendJSONForTest(t, "--root", root, "--me", request.from, "--to", request.to,
			"--thread", request.thread, "--kind", "todo", "--subject", request.subject,
			"--context", `{"task_ref":"`+request.bead+`"}`, "--body", request.subject, "--json")
	}
	beforeOther := staleInboxIDs(t, root, "other-requester")

	publishStaleSettleBoard(t, root, requests)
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
	if len(preview.Settled) != 2 || !preview.DryRun || preview.Settled[0].Status != "would settle" || preview.Settled[1].Status != "not yours" {
		t.Fatalf("dry-run candidates = %+v", preview.Settled)
	}
	if !strings.Contains(preview.Settled[1].SettleCommand, "--me 'other-seat'") || preview.Settled[0].Reason != "Completed work done" {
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
	publishStaleSettleBoard(t, root, nil)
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
	if len(settled.Settled) != 2 || settled.Settled[0].Status != "settled" || settled.Settled[1].Status != "not yours" || settled.Settled[0].MessageID == "" {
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
	publishStaleSettleBoard(t, root, nil)
	view, err := staleBoardStore(t, root).ReadView(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	open := staleOpenRequests(view.RequestView(time.Now().UTC()))
	if _, ok := open[preview.Settled[0].OpenerID]; ok {
		t.Fatalf("resolved request remains open after its exact reply: %+v", open)
	}
	if _, ok := open[preview.Settled[1].OpenerID]; !ok {
		t.Fatal("another seat's request was settled")
	}
	var live *board.Request
	for id, request := range open {
		if id != preview.Settled[0].OpenerID && id != preview.Settled[1].OpenerID {
			live = &request
		}
	}
	if live == nil || live.Message.Subject != "still active work" || live.ObligationState != "open" {
		t.Fatalf("live request changed: %+v; all open: %+v", live, open)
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

func publishStaleSettleBoard(t *testing.T, root string, requests []struct{ from, to, thread, bead, subject string }) {
	t.Helper()
	store := staleBoardStore(t, root)
	if requests != nil {
		if err := store.Init(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	initial, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	facts := []board.Item{
		{Source: "beads", Ref: board.Ref{Kind: board.RefBead, ID: "demo-done"}, Title: "Completed work", State: board.StateDone, Owner: board.Owner{Kind: board.OwnerAgent, Handle: "worker"}, UpdatedAt: now},
		{Source: "github", Ref: board.Ref{Kind: board.RefForge, ID: "github.com/octo/demo#42"}, State: board.StateDone, Reason: board.Reason{Field: "mergedAt", Text: "merged", Since: now}, Relations: []board.Relation{{Kind: board.RelationSameWork, To: board.Ref{Kind: board.RefBead, ID: "demo-done"}}}},
		{Source: "beads", Ref: board.Ref{Kind: board.RefBead, ID: "demo-live"}, Title: "Live work", State: board.StateActive, UpdatedAt: now},
		{Source: "beads", Ref: board.Ref{Kind: board.RefBead, ID: "demo-other"}, Title: "Other work", State: board.StateDone, UpdatedAt: now},
	}
	acquisition := board.Acquisition{ProjectID: initial.ProjectID, Input: board.Input{Now: now, Known: map[string]string{"demo-done": "closed", "demo-live": "in_progress", "demo-other": "closed"}, Results: []board.NamedResult{
		{Name: "amq", Result: board.Result{Status: board.StatusOK, ObservedAt: now, AMQ: &board.AMQContext{Sessions: []board.SessionInfo{{Path: root}}}}},
		{Name: "beads", Result: board.Result{Status: board.StatusOK, Namespace: filepath.Join(root, ".beads"), ObservedAt: now, Items: facts}},
	}}}
	scan := threadOpenScanRoot(root)
	result, err := thread.CollectAll([]thread.ScanRoot{scan}, now.Add(-336*time.Hour), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range result.Entries {
		copies := []board.MessageCopy{}
		for _, agent := range entry.To {
			copies = append(copies, board.MessageCopy{Root: root, Session: scan.Session, Agents: []string{entry.From, agent}})
		}
		message := board.MessageFromEntry(root, root, scan.Session, entry, "")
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
	if err := store.Commit(context.Background(), acquisition); err != nil {
		t.Fatal(err)
	}
	if requests != nil {
		published, err := staleBoardStore(t, root).Read()
		if err != nil {
			t.Fatal(err)
		}
		for id, task := range published.Tasks {
			for _, message := range acquisition.Messages {
				ref, _ := message.Context["task_ref"].(string)
				if strings.HasSuffix(task.Authority, ":"+ref) {
					if _, err := staleBoardStore(t, root).Apply(context.Background(), board.OwnerAction{Kind: "attach", TaskID: id, MessageKey: message.Key}); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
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
}
