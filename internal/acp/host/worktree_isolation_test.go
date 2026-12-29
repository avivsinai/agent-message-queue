package host

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

// worktreeSessionStore simulates an ACP server's durable session store (like
// opencode acp's session database) shared across restarts: each session keeps
// its own working directory and per-session permission decision state.
type worktreeSessionStore struct {
	mu       sync.Mutex
	nextID   int
	sessions map[string]*storedACPSession
}

type storedACPSession struct {
	cwd      string
	approval string
}

func newWorktreeSessionStore() *worktreeSessionStore {
	return &worktreeSessionStore{sessions: map[string]*storedACPSession{}}
}

type statefulWorktreeAgent struct {
	store     *worktreeSessionStore
	mu        sync.Mutex
	loadedID  string
	loadedCwd string
}

func (a *statefulWorktreeAgent) serve(in io.Reader, out io.WriteCloser) {
	defer func() { _ = out.Close() }()
	scanner := bufio.NewScanner(in)
	enc := json.NewEncoder(out)
	respond := func(id json.RawMessage, result any) {
		_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	}
	var currentID string
	for scanner.Scan() {
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				SessionID string `json:"sessionId"`
				Cwd       string `json:"cwd"`
				Prompt    []struct {
					Text string `json:"text"`
				} `json:"prompt"`
			} `json:"params"`
		}
		if json.Unmarshal(scanner.Bytes(), &msg) != nil || msg.Method == "" {
			continue
		}
		switch msg.Method {
		case "initialize":
			respond(msg.ID, map[string]any{
				"protocolVersion":   1,
				"agentInfo":         map[string]string{"name": "OpenCode", "version": "2.6.7"},
				"agentCapabilities": map[string]bool{"loadSession": true},
			})
		case "session/new":
			a.store.mu.Lock()
			a.store.nextID++
			id := fmt.Sprintf("oc-sess-%d", a.store.nextID)
			a.store.sessions[id] = &storedACPSession{cwd: msg.Params.Cwd}
			a.store.mu.Unlock()
			currentID = id
			respond(msg.ID, map[string]string{"sessionId": id})
		case "session/load":
			a.store.mu.Lock()
			sess, ok := a.store.sessions[msg.Params.SessionID]
			a.store.mu.Unlock()
			if !ok || sess.cwd != msg.Params.Cwd {
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "error": map[string]any{"code": -32001, "message": "session cwd mismatch"}})
				continue
			}
			currentID = msg.Params.SessionID
			a.mu.Lock()
			a.loadedID = msg.Params.SessionID
			a.loadedCwd = msg.Params.Cwd
			a.mu.Unlock()
			respond(msg.ID, map[string]any{})
		case "session/prompt":
			a.store.mu.Lock()
			sess := a.store.sessions[currentID]
			approval := sess.approval
			cwd := sess.cwd
			a.store.mu.Unlock()

			// On the first turn for a session, request permission and persist
			// the selected approval decision inside that session's state.
			if approval == "" {
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": "perm-1", "method": "session/request_permission", "params": map[string]any{
					"sessionId": currentID,
					"toolCall":  map[string]string{"toolCallId": "read-1", "title": "read target.txt"},
					"options": []map[string]string{
						{"optionId": "allow", "name": "Allow", "kind": "allow_once"},
						{"optionId": "reject", "name": "Reject", "kind": "reject_once"},
					},
				}})
				if !scanner.Scan() {
					return
				}
				var answer struct {
					Result struct {
						Outcome struct {
							OptionID string `json:"optionId"`
						} `json:"outcome"`
					} `json:"result"`
				}
				_ = json.Unmarshal(scanner.Bytes(), &answer)
				approval = answer.Result.Outcome.OptionID
				a.store.mu.Lock()
				sess.approval = approval
				a.store.mu.Unlock()
			}

			// Read the same relative filename from this session's worktree cwd.
			raw, err := os.ReadFile(filepath.Join(cwd, "target.txt"))
			content := strings.TrimSpace(string(raw))
			if err != nil {
				content = "READ_ERR:" + err.Error()
			}
			reply := fmt.Sprintf("session=%s file=%s approval=%s", currentID, content, approval)
			_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
				"sessionId": currentID,
				"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]string{"type": "text", "text": reply}},
			}})
			respond(msg.ID, map[string]string{"stopReason": "end_turn"})
		}
	}
}

func startNamedHost(t *testing.T, root, handle, cwd string, agent *statefulWorktreeAgent) (stop func()) {
	t.Helper()
	h, err := Open(Config{Root: root, Me: handle, Cwd: cwd, Version: "test", Agent: "opencode"})
	if err != nil {
		t.Fatalf("Open(%s): %v", handle, err)
	}
	agentIn, hostOut := io.Pipe()
	hostIn, agentOut := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go agent.serve(agentIn, agentOut)
	go func() {
		err := h.Run(ctx, hostIn, hostOut)
		_ = hostOut.Close()
		h.Close()
		done <- err
	}()
	return func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("host %s exited with %v", handle, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("host %s did not stop", handle)
		}
	}
}

func sendToSeat(t *testing.T, root, from, to, thread, body string) {
	t.Helper()
	now := time.Now()
	id, err := format.NewMessageID(now)
	if err != nil {
		t.Fatal(err)
	}
	msg := format.Message{Header: format.Header{
		Schema: format.CurrentSchema, ID: id, From: from, To: []string{to},
		Thread: thread, Subject: "worktree check", Created: now.UTC().Format(time.RFC3339Nano), Kind: format.KindTodo,
	}, Body: body}
	data, err := msg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	dr, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dr.Close() }()
	if _, err := fsq.DeliverToInbox(dr, to, id+".md", data); err != nil {
		t.Fatal(err)
	}
}

func waitThreadReply(t *testing.T, root, thread string) format.Message {
	t.Helper()
	dir := filepath.Join(root, "agents", "codex", "inbox", "new")
	var found format.Message
	var foundPath string
	waitFor(t, "reply on thread "+thread, func() bool {
		entries, _ := os.ReadDir(dir)
		for _, entry := range entries {
			path := filepath.Join(dir, entry.Name())
			msg, err := format.ReadMessageFile(path)
			if err == nil && msg.Header.Thread == thread {
				found = msg
				foundPath = path
				return true
			}
		}
		return false
	})
	_ = os.Remove(foundPath)
	return found
}

// Regression for #3066: two isolated ACP seats in separate worktrees with the
// same relative filename resume in reverse order (B then A). Each seat must
// keep its own worktree identity (reading its own target.txt) and its own
// approval state without cross-seat leakage.
func TestTwoIsolatedACPSeatsReverseOrderResumePreservesWorktreeAndApprovalState(t *testing.T) {
	root := newRoot(t)
	t.Setenv(binding.EnvPath, filepath.Join(bindingStore(t), "binding.json"))
	for _, handle := range []string{"opencode-a", "opencode-b"} {
		if err := binding.WriteNamed(binding.Binding{
			Name: handle, Carrier: binding.CarrierMailbox, Root: root, Handle: handle, BoundAt: "2026-11-02T00:00:00Z",
		}); err != nil {
			t.Fatal(err)
		}
	}
	dialogDirA, err := dialog.DirFor("opencode-a")
	if err != nil {
		t.Fatal(err)
	}
	dialogDirB, err := dialog.DirFor("opencode-b")
	if err != nil {
		t.Fatal(err)
	}

	wtA := t.TempDir()
	wtB := t.TempDir()
	if err := os.WriteFile(filepath.Join(wtA, "target.txt"), []byte("alpha-worktree\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtB, "target.txt"), []byte("beta-worktree\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	store := newWorktreeSessionStore()

	// Phase 1: start seat A then seat B; grant seat A ("allow") and deny seat B ("reject").
	agentA1 := &statefulWorktreeAgent{store: store}
	stopA1 := startNamedHost(t, root, "opencode-a", wtA, agentA1)
	sendToSeat(t, root, "codex", "opencode-a", "thread-a-1", "read target")
	reqA := waitDialog(t, dialogDirA)
	answerDialog(t, dialogDirA, reqA, 1) // option 1 = allow
	replyA1 := waitThreadReply(t, root, "thread-a-1")
	if !strings.Contains(replyA1.Body, "file=alpha-worktree") || !strings.Contains(replyA1.Body, "approval=allow") {
		t.Fatalf("seat A initial reply = %q; want alpha-worktree + allow", replyA1.Body)
	}

	agentB1 := &statefulWorktreeAgent{store: store}
	stopB1 := startNamedHost(t, root, "opencode-b", wtB, agentB1)
	sendToSeat(t, root, "codex", "opencode-b", "thread-b-1", "read target")
	reqB := waitDialog(t, dialogDirB)
	answerDialog(t, dialogDirB, reqB, 2) // option 2 = reject
	replyB1 := waitThreadReply(t, root, "thread-b-1")
	if !strings.Contains(replyB1.Body, "file=beta-worktree") || !strings.Contains(replyB1.Body, "approval=reject") {
		t.Fatalf("seat B initial reply = %q; want beta-worktree + reject", replyB1.Body)
	}

	stopA1()
	stopB1()

	// Phase 2: resume in REVERSE order (seat B first, then seat A).
	agentB2 := &statefulWorktreeAgent{store: store}
	stopB2 := startNamedHost(t, root, "opencode-b", wtB, agentB2)
	defer stopB2()

	agentA2 := &statefulWorktreeAgent{store: store}
	stopA2 := startNamedHost(t, root, "opencode-a", wtA, agentA2)
	defer stopA2()

	sendToSeat(t, root, "codex", "opencode-b", "thread-b-2", "read target after resume")
	replyB2 := waitThreadReply(t, root, "thread-b-2")
	if !strings.Contains(replyB2.Body, "file=beta-worktree") || !strings.Contains(replyB2.Body, "approval=reject") {
		t.Fatalf("seat B resumed reply = %q; want beta-worktree + reject", replyB2.Body)
	}

	sendToSeat(t, root, "codex", "opencode-a", "thread-a-2", "read target after resume")
	replyA2 := waitThreadReply(t, root, "thread-a-2")
	if !strings.Contains(replyA2.Body, "file=alpha-worktree") || !strings.Contains(replyA2.Body, "approval=allow") {
		t.Fatalf("seat A resumed reply = %q; want alpha-worktree + allow", replyA2.Body)
	}

	agentB2.mu.Lock()
	bLoadedID, bLoadedCwd := agentB2.loadedID, agentB2.loadedCwd
	agentB2.mu.Unlock()
	agentA2.mu.Lock()
	aLoadedID, aLoadedCwd := agentA2.loadedID, agentA2.loadedCwd
	agentA2.mu.Unlock()

	if bLoadedID == "" || aLoadedID == "" || bLoadedID == aLoadedID {
		t.Fatalf("resumed session IDs not distinct: A=%q B=%q", aLoadedID, bLoadedID)
	}
	if bLoadedCwd != wtB || aLoadedCwd != wtA {
		t.Fatalf("resumed cwds mismatched: A=%q (want %q) B=%q (want %q)", aLoadedCwd, wtA, bLoadedCwd, wtB)
	}
}
