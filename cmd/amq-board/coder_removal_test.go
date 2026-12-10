package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/team"
)

func TestCoderRemovalMessagePlan(t *testing.T) {
	plan := coderRemovalMessagePlan("/base", "alpha", "worker-1", "captain", "A-12345678-abcdefabcdef")
	if plan.root != "/base/alpha" || plan.session != "alpha" || plan.thread != "p2p/captain__user" || plan.recipient != "captain" {
		t.Fatalf("routing = %+v", plan)
	}
	wantBody := "Remove worker-1 from team alpha.\n\n" +
		"Requested by the owner through AMQ.\n" +
		"The board has not removed the coder or changed the team record.\n" +
		"Stop this coder's seat and confirm here; the team record updates on the next real team event.\n" +
		"Reply with what you did or why you did not do it.\n\n" +
		"AMQ-Coder-Remove-ID: A-12345678-abcdefabcdef\n"
	if plan.body != wantBody {
		t.Fatalf("body:\n%s\nwant:\n%s", plan.body, wantBody)
	}
	wantContext := `{"coder_removal":{"action_id":"A-12345678-abcdefabcdef","session":"alpha","handle":"worker-1","lead":"captain"}}`
	var context map[string]map[string]string
	if err := json.Unmarshal([]byte(plan.argv[len(plan.argv)-1]), &context); err != nil {
		t.Fatal(err)
	}
	if len(context) != 1 || len(context["coder_removal"]) != 4 || plan.argv[len(plan.argv)-1] != wantContext {
		t.Fatalf("context = %s", plan.argv[len(plan.argv)-1])
	}
	wantArgv := []string{"amq", "send", "--me", "user", "--to", "captain", "--kind", "question",
		"--subject", "Remove worker-1 from alpha", "--body", "-", "--json", "--thread", "p2p/captain__user", "--context", wantContext}
	if !slices.Equal(plan.argv, wantArgv) || !allowlistedOwnerArgv(plan.argv) {
		t.Fatalf("argv = %q", plan.argv)
	}
}

func TestCoderRemovalMessageUsesBaseSessionLabel(t *testing.T) {
	plan := coderRemovalMessagePlan("/base", "", "worker-1", "captain", "A-12345678-abcdefabcdef")
	if plan.root != "/base" || plan.session != "" || plan.argv[9] != "Remove worker-1 from base root" {
		t.Fatalf("base plan = %+v", plan)
	}
}

func coderRemovalBody(id string) string {
	return fmt.Sprintf(`{"action":"team.coder.remove.request","action_id":%q,"session":"source","handle":"source-1","kind":"question"}`, id)
}

func coderRemovalRequest(id string) board.AnswerRequest {
	return board.AnswerRequest{Action: board.ActionRemoveCoder, ActionID: id, Session: "source", Handle: "source-1", Kind: "question"}
}

func requireNoCoderRemovalSideEffects(t *testing.T, f *answerFixture, id string) {
	t.Helper()
	if got := len(ownerModelInbox(t, f)); got != 0 {
		t.Fatalf("refusal sent %d questions", got)
	}
	if _, err := os.Lstat(filepath.Join(f.store.Dir, "owner-actions", id+".json")); !os.IsNotExist(err) {
		t.Fatalf("refusal wrote an action journal: %v", err)
	}
}

func TestOwnerCoderRemovalSendsReplaysAndPreservesTeam(t *testing.T) {
	f := newModelChangeFixture(t)
	before, err := team.ReadAll(f.store.BaseRoot)
	if err != nil {
		t.Fatal(err)
	}
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	id := modelChangeTestID("abc123abc123")
	response := f.serve(f.request(coderRemovalBody(id)))
	if response.Code != http.StatusOK {
		t.Fatalf("send: HTTP %d: %s", response.Code, response.Body.String())
	}
	var result board.AnswerResult
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Recipient != "source-lead" || result.Thread != "p2p/source-lead__user" || result.Replayed || result.Indeterminate {
		t.Fatalf("send result = %+v", result)
	}
	raw, err := os.ReadFile(filepath.Join(f.rootDir, "agents", "source-lead", "inbox", "new", result.ID+".md"))
	if err != nil {
		t.Fatal(err)
	}
	message, err := format.ParseMessage(raw)
	if err != nil {
		t.Fatal(err)
	}
	if message.Header.Kind != format.KindQuestion || message.Header.Subject != "Remove source-1 from source" || message.Header.Thread != result.Thread || !slices.Equal(message.Header.To, []string{"source-lead"}) {
		t.Fatalf("question header = %+v", message.Header)
	}
	wantContext := map[string]any{"coder_removal": map[string]any{"action_id": id, "session": "source", "handle": "source-1", "lead": "source-lead"}}
	if !reflect.DeepEqual(message.Header.Context, wantContext) {
		t.Fatalf("question context = %#v", message.Header.Context)
	}
	if message.Body != coderRemovalMessagePlan(f.store.BaseRoot, "source", "source-1", "source-lead", id).body {
		t.Fatal("sent body differs from the approved fixed question")
	}
	after, err := team.ReadAll(f.store.BaseRoot)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("team history changed: before %+v, after %+v, err %v", before, after, err)
	}
	saved, found, err := f.store.LookupOwnerAction(coderRemovalRequest(id))
	if err != nil || !found || saved.State != board.OwnerSendSent {
		t.Fatalf("saved action = %+v, found %v, err %v", saved, found, err)
	}
	if scope, valid := board.CoderRemovalScope(saved.Payload); !valid || scope.Lead != "source-lead" {
		t.Fatalf("saved lead = %+v", scope)
	}
	state.PublishedAt = time.Now().Add(-board.DefaultConfig().StaleAfter - time.Hour)
	replayed := submitAnswer(t.Context(), f.store, f.env, state, coderRemovalRequest(id), func(context.Context) bool { return true })
	if !replayed.Replayed || len(ownerModelInbox(t, f)) != 1 {
		t.Fatalf("replay = %+v", replayed)
	}
	changed := strings.Replace(coderRemovalBody(id), "source-1", "other", 1)
	if got := f.serve(f.request(changed)); got.Code != http.StatusConflict || len(ownerModelInbox(t, f)) != 1 {
		t.Fatalf("same id with another coder: HTTP %d: %s", got.Code, got.Body.String())
	}
}

func TestOwnerCoderRemovalRefusalsHaveNoSideEffects(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prepare func(*testing.T, *answerFixture)
		body    func(string) string
		status  int
	}{
		{name: "missing coder", body: func(id string) string { return strings.Replace(coderRemovalBody(id), "source-1", "missing", 1) }, status: http.StatusConflict},
		{name: "lead target", body: func(id string) string { return strings.Replace(coderRemovalBody(id), "source-1", "source-lead", 1) }, status: http.StatusConflict},
		{name: "reserved user", body: func(id string) string { return strings.Replace(coderRemovalBody(id), "source-1", "user", 1) }, status: http.StatusBadRequest},
		{name: "client lead", body: func(id string) string { return strings.TrimSuffix(coderRemovalBody(id), "}") + `,"lead":"other"}` }, status: http.StatusBadRequest},
		{name: "closed team", prepare: func(t *testing.T, f *answerFixture) { closeOwnerTestTeam(t, f) }, body: coderRemovalBody, status: http.StatusConflict},
		{name: "unreadable team", prepare: func(t *testing.T, f *answerFixture) {
			if err := os.WriteFile(filepath.Join(f.store.BaseRoot, "extensions", "amq-team", "teams", "source.json"), []byte("not json"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, body: coderRemovalBody, status: http.StatusConflict},
		{name: "consultant", prepare: func(t *testing.T, f *answerFixture) { declareOwnerTestRole(t, f.rootDir, "source-1", "consultant") }, body: coderRemovalBody, status: http.StatusConflict},
		{name: "changed lead", prepare: func(t *testing.T, f *answerFixture) { declareOwnerTestRole(t, f.rootDir, "source-lead", "coder") }, body: coderRemovalBody, status: http.StatusConflict},
		{name: "missing live roster", prepare: func(t *testing.T, f *answerFixture) {
			f.run("init", "--root", f.rootDir, "--agents", "source-lead", "--force")
		}, body: coderRemovalBody, status: http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newModelChangeFixture(t)
			if tc.prepare != nil {
				tc.prepare(t, f)
			}
			id := modelChangeTestID("def456def456")
			if got := f.serve(f.request(tc.body(id))); got.Code != tc.status {
				t.Fatalf("HTTP %d, want %d: %s", got.Code, tc.status, got.Body.String())
			}
			requireNoCoderRemovalSideEffects(t, f, id)
		})
	}
}

func TestOwnerCoderRemovalRefusesAgentShellAndSeatPin(t *testing.T) {
	for _, marker := range []string{"CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_HOST_SESSION_ID", "CODEX_THREAD_ID"} {
		t.Run(marker, func(t *testing.T) {
			f := newModelChangeFixture(t)
			t.Setenv(marker, "agent-shell")
			id := modelChangeTestID("aaaabbbbcccc")
			if got := f.serve(f.request(coderRemovalBody(id))); got.Code != http.StatusConflict {
				t.Fatalf("agent shell: HTTP %d: %s", got.Code, got.Body.String())
			}
			requireNoCoderRemovalSideEffects(t, f, id)
		})
	}
	f := newModelChangeFixture(t, func(f *answerFixture) { f.actor = "source-1" })
	id := modelChangeTestID("dddddddddddd")
	if got := f.serve(f.request(coderRemovalBody(id))); got.Code != http.StatusConflict {
		t.Fatalf("seat-pinned owner: HTTP %d: %s", got.Code, got.Body.String())
	}
	requireNoCoderRemovalSideEffects(t, f, id)
}

func TestOwnerCoderRemovalTimeoutNeverResends(t *testing.T) {
	f := newModelChangeFixture(t)
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	q := coderRemovalRequest(modelChangeTestID("eeeeeeeeeeee"))
	stop := func(context.Context, board.Env, string, []string, io.Reader) ([]byte, error) {
		return nil, context.DeadlineExceeded
	}
	first := runOwnerActionWithExec(t.Context(), f.store, f.env, state, q, ownerCoderRemovalSpec(), stop, func(context.Context) bool { return true })
	if !first.Indeterminate || len(ownerModelInbox(t, f)) != 0 {
		t.Fatalf("timeout result = %+v", first)
	}
	response := f.serve(f.request(coderRemovalBody(q.ActionID)))
	if response.Code != http.StatusBadGateway || len(ownerModelInbox(t, f)) != 0 {
		t.Fatalf("pending retry: HTTP %d: %s", response.Code, response.Body.String())
	}
	var result board.AnswerResult
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || !result.Indeterminate || result.Thread != "p2p/source-lead__user" {
		t.Fatalf("pending result = %+v, err %v", result, err)
	}
}

func TestOwnerCoderRemovalRecoversCommittedQuestion(t *testing.T) {
	f := newModelChangeFixture(t)
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	q := coderRemovalRequest(modelChangeTestID("ffffffffffff"))
	crash := func(ctx context.Context, pinned board.Env, dir string, argv []string, stdin io.Reader) ([]byte, error) {
		raw, err := execPinnedOwnerAMQ(ctx, pinned, dir, argv, stdin)
		if err != nil {
			return raw, err
		}
		return raw, errors.New("crash after delivery before journal commit")
	}
	first := runOwnerActionWithExec(t.Context(), f.store, f.env, state, q, ownerCoderRemovalSpec(), crash, func(context.Context) bool { return true })
	if !first.Indeterminate || len(ownerModelInbox(t, f)) != 1 {
		t.Fatalf("crash result = %+v, sends %d", first, len(ownerModelInbox(t, f)))
	}
	response := f.serve(f.request(coderRemovalBody(q.ActionID)))
	if response.Code != http.StatusOK || len(ownerModelInbox(t, f)) != 1 {
		t.Fatalf("recovery: HTTP %d: %s", response.Code, response.Body.String())
	}
	var result board.AnswerResult
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || !result.Replayed {
		t.Fatalf("recovery result = %+v, err %v", result, err)
	}
}

func TestOwnerCoderRemovalConcurrentSameID(t *testing.T) {
	f := newModelChangeFixture(t)
	id := modelChangeTestID("012301230123")
	responses := make(chan int, 2)
	for range 2 {
		go func() { responses <- f.serve(f.request(coderRemovalBody(id))).Code }()
	}
	codes := []int{<-responses, <-responses}
	slices.Sort(codes)
	if !slices.Equal(codes, []int{200, 200}) || len(ownerModelInbox(t, f)) != 1 {
		t.Fatalf("concurrent results %v, sends %d", codes, len(ownerModelInbox(t, f)))
	}
}

func TestOwnerCoderRemovalCorruptJournalFailsClosed(t *testing.T) {
	f := newModelChangeFixture(t)
	q := coderRemovalRequest(modelChangeTestID("456745674567"))
	if _, replay, err := f.store.ReserveOwnerCoderRemoval(q, "source-lead"); err != nil || replay {
		t.Fatalf("reserve: replay %v, err %v", replay, err)
	}
	path := filepath.Join(f.store.Dir, "owner-actions", q.ActionID+".json")
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := f.serve(f.request(coderRemovalBody(q.ActionID))); got.Code != http.StatusBadGateway || len(ownerModelInbox(t, f)) != 0 {
		t.Fatalf("corrupt journal: HTTP %d: %s", got.Code, got.Body.String())
	}
}
