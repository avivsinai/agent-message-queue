package codex

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

// dialogHarness is an attachment on a fake app-server whose binding store is
// a temp dir; bound names the binding that serves thread t1.
type dialogHarness struct {
	t   *testing.T
	att *Attachment
	srv *fakeAppServer
	dir string
}

func newDialogHarness(t *testing.T, bound string) *dialogHarness {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(binding.EnvPath, filepath.Join(base, "remote", "binding.json"))
	if err := binding.WriteNamed(binding.Binding{Name: bound, Root: base, Target: "codex:t1", NativeSession: "t1", Harness: "codex"}); err != nil {
		t.Fatal(err)
	}
	dir, err := dialog.DirFor(bound)
	if err != nil {
		t.Fatal(err)
	}
	sock, srv := startFakeAppServer(t)
	att, err := Attach(sock, "t1")
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	t.Cleanup(func() { _ = att.Close() })
	<-srv.calls // initialize
	<-srv.calls // thread/resume
	return &dialogHarness{t: t, att: att, srv: srv, dir: dir}
}

// opened waits for an open dialog other than after.
func (h *dialogHarness) opened(after string) dialog.Request {
	h.t.Helper()
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		open, _ := dialog.Requests(h.dir)
		for _, r := range open {
			if r.ID != after {
				return r
			}
		}
	}
	h.t.Fatal("no dialog opened")
	return dialog.Request{}
}

// answer writes the owner's answer, waiting while an earlier one is there.
func (h *dialogHarness) answer(a dialog.Answer) {
	h.t.Helper()
	a.By = dialog.ByBuzz
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if ok, err := dialog.WriteAnswer(h.dir, a); err != nil {
			h.t.Fatal(err)
		} else if ok {
			return
		}
	}
	h.t.Fatalf("answer to %s never written", a.ID)
}

// reply waits for the attachment's response to server request id.
func (h *dialogHarness) reply(id string) string {
	h.t.Helper()
	for {
		select {
		case msg := <-h.srv.calls:
			if msg.Method == "" && msg.ID != nil && string(*msg.ID) == `"`+id+`"` {
				return string(msg.Result)
			}
		case <-time.After(4 * time.Second):
			h.t.Fatalf("no response to request %s", id)
		}
	}
}

// b80x: this native fixture follows CommandExecutionRequestApprovalParams
// in the Codex 0.171.0 experimental app-server schema.
const plainCommandApprovalParams = `{"threadId":"t1","turnId":"tui-1","itemId":"i1","startedAtMs":1795464000000,
	"kind":"command","command":"ls","cwd":"/w","environmentId":null,
	"commandActions":[{"type":"listFiles","command":"ls","path":null}],
	"availableDecisions":["acceptForSession","decline","cancel","accept"]}`

// A request of a turn started in the Codex TUI opens a dialog for the
// binding that serves the thread, with Codex's own decisions; the owner's
// answer reaches the app-server as Codex's response shape.
func TestTUIRequestsOpenDialogsAndReplyWithTheAnswer(t *testing.T) {
	h := newDialogHarness(t, "cx")
	h.srv.sendServerRequest(t, "7", methodCommandApproval, plainCommandApprovalParams)
	req := h.opened("")
	if dialog.ClassifyBoardRequest(req) != dialog.BoardAnswerDeny {
		t.Fatalf("real Codex permission is not one-shot deniable: %+v", req)
	}
	if !req.Complete || req.Tool != "exec" || req.Turn != "tui-1" || req.Text != "$ ls\nin /w" {
		t.Fatalf("published command dialog = %+v", req)
	}
	want := []dialog.Option{
		{N: 1, Value: "acceptForSession", Label: "Allow for session", Scope: dialog.ScopeSession},
		{N: 2, Value: "decline", Label: "Deny", Scope: dialog.ScopeOnce, Deny: true},
		{N: 3, Value: "cancel", Label: "Cancel turn"},
		{N: 4, Value: "accept", Label: "Allow once", Scope: dialog.ScopeOnce},
	}
	if !slices.Equal(req.Options, want) {
		t.Fatalf("native choices = %+v, want %+v", req.Options, want)
	}
	h.answer(dialog.Answer{ID: req.ID, Option: 1})
	if got := h.reply("7"); got != `{"decision":"acceptForSession"}` {
		t.Fatalf("response = %s, want acceptForSession", got)
	}

	h.srv.sendServerRequest(t, "8", methodToolUserInput, `{"threadId":"t1","turnId":"tui-1","itemId":"u1","isBlocking":true,
		"questions":[{"id":"branch","header":"Branch","question":"Which branch?","isOther":true}]}`)
	req = h.opened(req.ID)
	if dialog.ClassifyBoardRequest(req) != dialog.BoardAnswerQuestion {
		t.Fatalf("real Codex question is not board-answerable: %+v", req)
	}
	if !req.FreeText || req.Kind != dialog.HistoryKindQuestion || req.Text != "Branch: Which branch?" {
		t.Fatalf("dialog = %+v, want the free-text question", req)
	}
	h.answer(dialog.Answer{ID: req.ID, Text: "main"})
	if got := h.reply("8"); got != `{"answers":{"branch":{"answers":["main"]}}}` {
		t.Fatalf("response = %s, want the typed answer", got)
	}
	r, ok, _ := dialog.ReadResolved(h.dir, req.ID)
	for deadline := time.Now().Add(4 * time.Second); !ok && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		r, ok, _ = dialog.ReadResolved(h.dir, req.ID)
	}
	if r.Outcome != dialog.OutcomeAnswered || r.By != dialog.ByBuzz {
		t.Fatalf("resolved = %+v, want answered from Buzz", r)
	}
}

func TestRequestUserInputBoardAuthority(t *testing.T) {
	tests := []struct {
		name      string
		questions string
		wantClass dialog.BoardAnswerClass
		text      string
		wantReply string
	}{
		{name: "install MCP approval", questions: `{"id":"install","header":"Install MCP servers?","question":"Install MCP servers?","isOther":false,"options":[{"label":"Install"},{"label":"Cancel"}]}`, wantClass: dialog.BoardAnswerTerminal, wantReply: `{"answers":{"install":{"answers":["Install"]}}}`},
		{name: "app tool approval", questions: `{"id":"approval","question":"Approve app tool call?","isOther":false,"options":[{"label":"Allow"},{"label":"Deny"}]}`, wantClass: dialog.BoardAnswerTerminal, wantReply: `{"answers":{"approval":{"answers":["Allow"]}}}`},
		{name: "missing isOther", questions: `{"id":"branch","question":"Which branch?","options":[{"label":"main"}]}`, wantClass: dialog.BoardAnswerTerminal, wantReply: `{"answers":{"branch":{"answers":["main"]}}}`},
		{name: "model question", questions: `{"id":"branch","question":"Which branch?","isOther":true,"options":[{"label":"main"}]}`, wantClass: dialog.BoardAnswerQuestion, wantReply: `{"answers":{"branch":{"answers":["main"]}}}`},
		{name: "mixed true and false", questions: `{"id":"branch","question":"Which branch?","isOther":true},{"id":"approval","question":"Approve app tool call?","isOther":false,"options":[{"label":"Allow"},{"label":"Deny"}]}`, wantClass: dialog.BoardAnswerTerminal, text: "main\nAllow", wantReply: `{"answers":{"approval":{"answers":["Allow"]},"branch":{"answers":["main"]}}}`},
		{name: "empty questions", questions: ``, wantClass: dialog.BoardAnswerTerminal},
	}
	for i, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			h := newDialogHarness(t, "cx")
			id := strconv.Itoa(30 + i)
			h.srv.sendServerRequest(t, id, methodToolUserInput, `{"threadId":"t1","turnId":"tui-1","itemId":"u`+id+`","questions":[`+test.questions+`]}`)
			req := h.opened("")
			wantKind := dialog.HistoryKindPermission
			if test.wantClass == dialog.BoardAnswerQuestion {
				wantKind = dialog.HistoryKindQuestion
			}
			if req.Kind != wantKind {
				t.Fatalf("history kind = %q, want %q: %+v", req.Kind, wantKind, req)
			}
			if got := dialog.ClassifyBoardRequest(req); got != test.wantClass {
				t.Fatalf("classification = %v, want %v: %+v", got, test.wantClass, req)
			}
			actionDigest := "sha256:unused"
			if test.wantClass != dialog.BoardAnswerTerminal {
				raw, err := os.ReadFile(filepath.Join(h.dir, "requests", req.ID+".json"))
				if err != nil {
					t.Fatal(err)
				}
				route, _, err := dialog.ReadBoardBinding("cx")
				if err != nil {
					t.Fatal(err)
				}
				actionDigest = dialog.BoardActionDigest(dialog.RequestDigest(raw), route)
			}
			err := dialog.WriteBoardAnswer(h.dir, actionDigest, dialog.Answer{ID: req.ID, Option: 1}, time.Now())
			if test.wantClass == dialog.BoardAnswerTerminal {
				if !errors.Is(err, dialog.ErrBoardApprovalRequired) {
					t.Fatalf("board write error = %v, want ErrBoardApprovalRequired", err)
				}
			} else if err != nil {
				t.Fatalf("board write: %v", err)
			}
			if test.wantReply == "" {
				return
			}
			answer := dialog.Answer{ID: req.ID, Option: 1}
			if test.text != "" {
				answer = dialog.Answer{ID: req.ID, Text: test.text}
			}
			if test.wantClass == dialog.BoardAnswerTerminal {
				h.answer(answer)
			}
			if got := h.reply(id); got != test.wantReply {
				t.Fatalf("response = %s, want %s", got, test.wantReply)
			}
		})
	}
}

// Regression (review of the dialog attachment, finding 1): an answer that
// fits no choice stayed in answers/<id>.json forever, so the owner's
// corrected reply could never be written and the dialog hung.
func TestRejectedAnswerLetsTheOwnerAnswerAgain(t *testing.T) {
	h := newDialogHarness(t, "cx")
	h.srv.sendServerRequest(t, "9", methodMcpElicitation, `{"threadId":"t1","turnId":"tui-1","serverName":"db","mode":"form","message":"Log in",
		"requestedSchema":{"type":"object","properties":{"user":{"type":"string"},"pass":{"type":"string"}}}}`)
	req := h.opened("")
	if dialog.ClassifyBoardRequest(req) != dialog.BoardAnswerTerminal {
		t.Fatalf("real MCP form is board-answerable: %+v", req)
	}
	h.answer(dialog.Answer{ID: req.ID, Text: "alice"}) // two fields: plain text fits neither
	h.answer(dialog.Answer{ID: req.ID, Text: `{"user":"alice","pass":"x"}`})
	if got := h.reply("9"); got != `{"action":"accept","content":{"pass":"x","user":"alice"}}` {
		t.Fatalf("response = %s, want the corrected answer", got)
	}
}

// Regression (review of the dialog attachment, finding 2): after our own
// Buzz answer closed a dialog, its serverRequest/resolved was recorded as an
// early resolution, so a later request that reused the JSON-RPC id was never
// shown in Buzz.
func TestReusedRequestIDAfterOwnAnswerIsShown(t *testing.T) {
	h := newDialogHarness(t, "cx")
	h.srv.sendServerRequest(t, "7", methodCommandApproval, `{"threadId":"t1","turnId":"tui-1","itemId":"c1","command":"ls"}`)
	first := h.opened("")
	h.answer(dialog.Answer{ID: first.ID, Option: 1})
	if got := h.reply("7"); got != `{"decision":"accept"}` {
		t.Fatalf("response = %s, want accept", got)
	}
	for deadline := time.Now().Add(4 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		h.att.mu.Lock()
		open := len(h.att.dialogs)
		h.att.mu.Unlock()
		if open == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the answered dialog never closed")
		}
	}
	h.srv.notify(t, "serverRequest/resolved", `{"threadId":"t1","requestId":"7"}`)
	h.srv.sendServerRequest(t, "7", methodCommandApproval, `{"threadId":"t1","turnId":"tui-2","itemId":"c2","command":"pwd"}`)
	if req := h.opened(first.ID); req.Text != "$ pwd" {
		t.Fatalf("dialog = %+v, want the request that reused id 7", req)
	}
}

func TestBoardClassificationRejectsNativeMultiQuestionAndCancel(t *testing.T) {
	h := newDialogHarness(t, "cx")
	params, err := json.Marshal(map[string]any{"threadId": "t1", "turnId": "tui-1", "itemId": "u2", "questions": []any{
		map[string]any{"id": "first", "question": strings.Repeat("q", 65<<10), "isOther": true}, map[string]any{"id": "second", "question": "Second?", "isOther": true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	h.srv.sendServerRequest(t, "20", methodToolUserInput, string(params))
	multi := h.opened("")
	if strings.Contains(multi.Text, "Reply with one line per question") {
		t.Fatal("test shape did not exercise the truncated marker")
	}
	if dialog.ClassifyBoardRequest(multi) != dialog.BoardAnswerTerminal {
		t.Fatalf("native multi-question form is board-answerable: %+v", multi)
	}
	h.srv.sendServerRequest(t, "21", methodCommandApproval, `{"threadId":"t1","turnId":"tui-1","itemId":"c3","command":"ls","availableDecisions":["accept","cancel"]}`)
	cancel := h.opened(multi.ID)
	if dialog.ClassifyBoardRequest(cancel) != dialog.BoardAnswerTerminal {
		t.Fatalf("cancel-without-decline is board-answerable: %+v", cancel)
	}
	h.srv.sendServerRequest(t, "22", methodToolUserInput, `{"threadId":"t1","turnId":"tui-1","itemId":"u3","questions":[{"id":"only","question":"`+strings.Repeat("q", 65<<10)+`","isOther":true}]}`)
	var single dialog.Request
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		open, _ := dialog.Requests(h.dir)
		for _, req := range open {
			if req.ID != multi.ID && req.ID != cancel.ID {
				single = req
			}
		}
		if single.ID != "" {
			break
		}
	}
	if single.ID == "" {
		t.Fatal("the new single-question dialog did not open")
	}
	if !single.Truncated || dialog.ClassifyBoardRequest(single) != dialog.BoardAnswerTerminal {
		t.Fatalf("cut single question is board-answerable: truncated=%t class=%v", single.Truncated, dialog.ClassifyBoardRequest(single))
	}
}
