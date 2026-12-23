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

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/team"
)

func TestCoderRemovalMessagePlan(t *testing.T) {
	t.Parallel()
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

func coderRemovalBody(id string) string {
	return fmt.Sprintf(`{"action":"team.coder.remove.request","action_id":%q,"session":"source","handle":"source-1","kind":"question"}`, id)
}

func coderRemovalRequest(id string) board.AnswerRequest {
	return board.AnswerRequest{Action: board.ActionRemoveCoder, ActionID: id, Session: "source", Handle: "source-1", Kind: "question"}
}

func TestTeamCreateJournalDoesNotBlockCoderRemoval(t *testing.T) {
	store := board.Store{Dir: t.TempDir()}
	q := board.AnswerRequest{Action: board.ActionTeamCreate, ActionID: modelChangeTestID("123456789abc"),
		Payload: `{"schema_version":1,"name":"demo","repository":"example","mission":"Refine the handoff.","coders":[]}`}
	if _, replay, err := store.ReserveOwnerAction(q, board.OwnerActionPending); err != nil || replay {
		t.Fatalf("reserve team create: replay=%v err=%v", replay, err)
	}
	request, err := board.DecodeTeamCreatePayload(q.Payload)
	if err != nil {
		t.Fatal(err)
	}
	request.Mission = ""
	plan := teamCreatePlan{Version: 1, Request: request,
		Repository:  board.TeamRepository{Name: request.Repository, ProjectRoot: "/repo"},
		SessionRoot: "/session", FleetPath: "/session/extensions/teams/fleet.json",
		HubConfigSHA256: strings.Repeat("0", 64), FleetData: []byte(`{"schema":1}`),
		Created: time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)}
	if err := teamSaveProgress(store, q, board.OwnerActionPending, teamSessionCreating, board.AnswerResult{ActionID: q.ActionID}, plan); err != nil {
		t.Fatal(err)
	}
	scope := board.OwnerModelChange{Session: "demo", Handle: "worker", Lead: "coordinator",
		IdentityObservedAt: "2026-01-01T00:00:00Z", RecordCreatedUTC: "2026-01-01T00:00:00Z"}
	if _, found, err := store.FindOwnerCoderRemoval(scope); err != nil || found {
		t.Fatalf("team create blocked coder-removal lookup: found=%v err=%v", found, err)
	}
	removal := coderRemovalRequest(modelChangeTestID("abcdef123456"))
	removal.Session, removal.Handle = scope.Session, scope.Handle
	if _, replay, err := store.ReserveOwnerCoderRemoval(removal, scope); err != nil || replay {
		t.Fatalf("team create blocked coder-removal reservation: replay=%v err=%v", replay, err)
	}
}

func TestCompletedTeamCreateAllowsCoderRemovalLookup(t *testing.T) {
	f := newTeamCreateTestEnvWithMode(t, "")
	result := submitTeamCreate(t.Context(), f.store, f.env, f.state, f.answer,
		newTeamTestOperations(t, f.base, false, &f.applyCall), func(context.Context) bool { return true })
	if result.Indeterminate || result.Reason != "" {
		t.Fatalf("team create result = %+v", result)
	}
	scope := board.OwnerModelChange{Session: "alpha", Handle: "alpha-1", Lead: "coordinator",
		IdentityObservedAt: "2026-01-01T00:00:00Z", RecordCreatedUTC: "2026-01-01T00:00:00Z"}
	if _, found, err := f.store.FindOwnerCoderRemoval(scope); err != nil || found {
		t.Fatalf("completed team create blocked coder removal: found=%v err=%v", found, err)
	}
}

func TestCoderRemovalLookupRefusesInvalidPayloads(t *testing.T) {
	scope := board.OwnerModelChange{Session: "demo", Handle: "worker", Lead: "coordinator",
		IdentityObservedAt: "2026-01-01T00:00:00Z", RecordCreatedUTC: "2026-01-01T00:00:00Z"}
	t.Run("unknown removal field", func(t *testing.T) {
		store := board.Store{Dir: t.TempDir()}
		q := coderRemovalRequest(modelChangeTestID("abcdef123456"))
		q.Session, q.Handle = scope.Session, scope.Handle
		record, replay, err := store.ReserveOwnerCoderRemoval(q, scope)
		if err != nil || replay {
			t.Fatalf("reserve removal: replay=%v err=%v", replay, err)
		}
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(record.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		payload["unknown"] = json.RawMessage(`true`)
		record.Payload, err = json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		writeCoderRemovalTestJournal(t, store, record)
		if _, _, err := store.FindOwnerCoderRemoval(scope); err == nil {
			t.Fatal("removal payload with an unknown field was accepted")
		}
	})
	t.Run("invalid team progress shape", func(t *testing.T) {
		store := board.Store{Dir: t.TempDir()}
		q := board.AnswerRequest{Action: board.ActionTeamCreate, ActionID: modelChangeTestID("123456789abc"),
			Payload: `{"schema_version":1,"name":"demo","repository":"example","mission":"Refine the handoff.","coders":[]}`}
		if _, replay, err := store.ReserveOwnerAction(q, board.OwnerActionPending); err != nil || replay {
			t.Fatalf("reserve team create: replay=%v err=%v", replay, err)
		}
		request, err := board.DecodeTeamCreatePayload(q.Payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := teamSaveProgress(store, q, board.OwnerActionPending, teamSessionCreating,
			board.AnswerResult{ActionID: q.ActionID}, teamCreatePlan{Version: 1, Request: request}); err != nil {
			t.Fatal(err)
		}
		record, found, err := store.LookupOwnerAction(q)
		if err != nil || !found {
			t.Fatalf("read team progress: found=%v err=%v", found, err)
		}
		record.Payload = json.RawMessage(`{"request":` + q.Payload + `}`)
		writeCoderRemovalTestJournal(t, store, record)
		if _, _, err := store.FindOwnerCoderRemoval(scope); err == nil {
			t.Fatal("invalid team progress shape was skipped")
		}
	})
}

func writeCoderRemovalTestJournal(t *testing.T, store board.Store, record board.OwnerActionRecord) {
	t.Helper()
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store.Dir, "owner-actions", record.ActionID+".json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func currentCoderRemovalScope(t *testing.T, f *answerFixture) board.OwnerModelChange {
	t.Helper()
	identity, err := agentidentity.Read(f.rootDir, "source-1")
	if err != nil {
		t.Fatal(err)
	}
	records, err := team.List(f.store.BaseRoot)
	if err != nil || len(records) != 1 {
		t.Fatalf("read team generation: %v, %d records", err, len(records))
	}
	return board.OwnerModelChange{Session: "source", Handle: "source-1", Lead: "source-lead",
		IdentityObservedAt: identity.ObservedAt, RecordCreatedUTC: records[0].CreatedUTC}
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
	t.Parallel()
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
	second := f.serve(f.request(coderRemovalBody(modelChangeTestID("1234abcd1234"))))
	var secondResult board.AnswerResult
	if err := json.Unmarshal(second.Body.Bytes(), &secondResult); err != nil || second.Code != http.StatusOK ||
		!secondResult.Replayed || secondResult.ID != result.ID || len(ownerModelInbox(t, f)) != 1 {
		t.Fatalf("second click sent a duplicate: HTTP %d, result %+v, err %v", second.Code, secondResult, err)
	}
}

func TestOwnerCoderRemovalNewIDReplacesUndeliveredPendingRequest(t *testing.T) {
	t.Parallel()
	f := newModelChangeFixture(t)
	first := coderRemovalRequest(modelChangeTestID("abcabcabcabc"))
	if _, replay, err := f.store.ReserveOwnerCoderRemoval(first, currentCoderRemovalScope(t, f)); err != nil || replay {
		t.Fatalf("reserve first request: replay %v, err %v", replay, err)
	}
	secondID := modelChangeTestID("defdefdefdef")
	response := f.serve(f.request(coderRemovalBody(secondID)))
	var result board.AnswerResult
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || result.Replayed || result.ActionID != secondID || result.ID == "" || len(ownerModelInbox(t, f)) != 1 {
		t.Fatalf("replacement request: HTTP %d, result %+v", response.Code, result)
	}
	raw, err := os.ReadFile(filepath.Join(f.store.Dir, "owner-actions", first.ActionID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var earlier board.OwnerActionRecord
	if err := json.Unmarshal(raw, &earlier); err != nil {
		t.Fatal(err)
	}
	if earlier.State != board.OwnerActionRefused || !earlier.Terminal || earlier.Result.Reason != "superseded by "+secondID {
		t.Fatalf("superseded pending record = %+v", earlier)
	}
	if got := f.serve(f.request(coderRemovalBody(first.ActionID))); got.Code != http.StatusBadGateway || len(ownerModelInbox(t, f)) != 1 {
		t.Fatalf("superseded original ID: HTTP %d: %s", got.Code, got.Body.String())
	}
	third := f.serve(f.request(coderRemovalBody(modelChangeTestID("123456789abc"))))
	var thirdResult board.AnswerResult
	if err := json.Unmarshal(third.Body.Bytes(), &thirdResult); err != nil {
		t.Fatal(err)
	}
	if third.Code != http.StatusOK || !thirdResult.Replayed || thirdResult.ID != result.ID || len(ownerModelInbox(t, f)) != 1 {
		t.Fatalf("third ID after refusal: HTTP %d, result %+v", third.Code, thirdResult)
	}
}

func updateCoderRemovalTeamRecord(t *testing.T, f *answerFixture, update func(*team.Record)) {
	t.Helper()
	records, err := team.List(f.store.BaseRoot)
	if err != nil || len(records) != 1 {
		t.Fatalf("read team record: %v, %d records", err, len(records))
	}
	update(&records[0])
	raw, err := json.Marshal(records[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.store.BaseRoot, "extensions", "amq-team", "teams", "source.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestOwnerCoderRemovalRefusalsHaveNoSideEffects(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		prepare func(*testing.T, *answerFixture)
		body    func(string) string
		status  int
		reason  string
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
		{name: "coder missing from team record", prepare: func(t *testing.T, f *answerFixture) {
			updateCoderRemovalTeamRecord(t, f, func(record *team.Record) { record.Coders = nil })
		}, body: coderRemovalBody, status: http.StatusConflict, reason: "coder is no longer declared by the team"},
		{name: "missing live roster", prepare: func(t *testing.T, f *answerFixture) {
			f.run("init", "--root", f.rootDir, "--agents", "source-lead", "--force")
		}, body: coderRemovalBody, status: http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newModelChangeFixture(t)
			if tc.prepare != nil {
				tc.prepare(t, f)
			}
			id := modelChangeTestID("def456def456")
			response := f.serve(f.request(tc.body(id)))
			if response.Code != tc.status {
				t.Fatalf("HTTP %d, want %d: %s", response.Code, tc.status, response.Body.String())
			}
			if tc.reason != "" && !strings.Contains(response.Body.String(), tc.reason) {
				t.Fatalf("guard reason %q missing from %s", tc.reason, response.Body.String())
			}
			requireNoCoderRemovalSideEffects(t, f, id)
		})
	}
}

func TestOwnerCoderRemovalRechecksRecordLeadAgainstLiveLead(t *testing.T) {
	t.Parallel()
	f := newModelChangeFixture(t)
	q := coderRemovalRequest(modelChangeTestID("abcdabcdabcd"))
	plan := coderRemovalActionPlan(f.store.BaseRoot, q.Session, q.Handle, "different-lead", q.ActionID)
	if _, err := inspectCoderRemoval(f.store.BaseRoot, plan, q); err == nil || err.Error() != "the team declaration or team lead changed" {
		t.Fatalf("live-record guard error = %v", err)
	}
	requireNoCoderRemovalSideEffects(t, f, q.ActionID)
}

func TestOwnerCoderRemovalRefusesAgentShellAndSeatPin(t *testing.T) {
	t.Parallel()
	for _, marker := range sessionguard.AgentSessionMarkers() {
		t.Run(marker, func(t *testing.T) {
			t.Parallel()
			f := newModelChangeFixture(t, func(f *answerFixture) { f.environment = []string{marker + "=agent-shell"} })
			id := modelChangeTestID("aaaabbbbcccc")
			if got := f.serve(f.request(coderRemovalBody(id))); got.Code != http.StatusForbidden || !strings.Contains(got.Body.String(), boardOwnerIdentityRefusal) {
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
	t.Parallel()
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

func TestOwnerCoderRemovalRefusesWhenOldQuestionSearchFails(t *testing.T) {
	t.Parallel()
	f := newModelChangeFixture(t)
	first := coderRemovalRequest(modelChangeTestID("135791357913"))
	if _, replay, err := f.store.ReserveOwnerCoderRemoval(first, currentCoderRemovalScope(t, f)); err != nil || replay {
		t.Fatalf("reserve pending request: replay %v, err %v", replay, err)
	}
	cur := filepath.Join(f.rootDir, "agents", "source-lead", "inbox", "cur")
	if err := os.MkdirAll(cur, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cur, "broken.md"), []byte("not a message"), 0o600); err != nil {
		t.Fatal(err)
	}
	secondID := modelChangeTestID("246824682468")
	response := f.serve(f.request(coderRemovalBody(secondID)))
	var result board.AnswerResult
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusBadGateway || !result.Indeterminate || !strings.Contains(result.Reason, "could not verify the earlier question") {
		t.Fatalf("failed old-question search: HTTP %d, result %+v", response.Code, result)
	}
	requireNoCoderRemovalSideEffects(t, f, secondID)
}

func TestOwnerCoderRemovalRecoversCommittedQuestion(t *testing.T) {
	t.Parallel()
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

func TestOwnerCoderRemovalNewIDRecoversPendingQuestion(t *testing.T) {
	t.Parallel()
	f := newModelChangeFixture(t)
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	first := coderRemovalRequest(modelChangeTestID("999999999999"))
	crash := func(ctx context.Context, pinned board.Env, dir string, argv []string, stdin io.Reader) ([]byte, error) {
		raw, err := execPinnedOwnerAMQ(ctx, pinned, dir, argv, stdin)
		if err != nil {
			return raw, err
		}
		return raw, errors.New("crash after delivery before journal commit")
	}
	if result := runOwnerActionWithExec(t.Context(), f.store, f.env, state, first, ownerCoderRemovalSpec(), crash, func(context.Context) bool { return true }); !result.Indeterminate || len(ownerModelInbox(t, f)) != 1 {
		t.Fatalf("crash result = %+v", result)
	}
	secondID := modelChangeTestID("888888888888")
	response := f.serve(f.request(coderRemovalBody(secondID)))
	var result board.AnswerResult
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	wantID := strings.TrimSuffix(ownerModelInbox(t, f)[0], ".md")
	if response.Code != http.StatusOK || !result.Replayed || result.ID != wantID || result.ActionID != first.ActionID || len(ownerModelInbox(t, f)) != 1 {
		t.Fatalf("pending recovery: HTTP %d, result %+v", response.Code, result)
	}
	if _, err := os.Lstat(filepath.Join(f.store.Dir, "owner-actions", secondID+".json")); !os.IsNotExist(err) {
		t.Fatalf("recovery reserved a second action: %v", err)
	}
}

// agent-message-queue-7p57: full-package load delayed a completed thread-open
// command's pipe copy beyond exec.WaitDelay. This fixture spawns no descendants;
// run its real CLI processes outside the parallel set, preserving the runner bound.
func TestOwnerCoderRemovalNewGenerationSendsNewQuestion(t *testing.T) {
	f := newModelChangeFixture(t)
	firstID := modelChangeTestID("777777777777")
	if response := f.serve(f.request(coderRemovalBody(firstID))); response.Code != http.StatusOK {
		t.Fatalf("first generation: HTTP %d: %s", response.Code, response.Body.String())
	}
	declareOwnerTestRole(t, f.rootDir, "source-1", "coder")
	updateCoderRemovalTeamRecord(t, f, func(record *team.Record) {
		record.CreatedUTC = time.Now().UTC().Add(time.Minute).Format(time.RFC3339)
		record.Lead.Models = nil
		for i := range record.Coders {
			record.Coders[i].Models = nil
		}
	})
	secondID := modelChangeTestID("666666666666")
	response := f.serve(f.request(coderRemovalBody(secondID)))
	var result board.AnswerResult
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || result.Replayed || result.ActionID != secondID || len(ownerModelInbox(t, f)) != 2 {
		t.Fatalf("new generation: HTTP %d, result %+v", response.Code, result)
	}
	first, _, err := f.store.LookupOwnerAction(coderRemovalRequest(firstID))
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := f.store.LookupOwnerAction(coderRemovalRequest(secondID))
	if err != nil {
		t.Fatal(err)
	}
	oldScope, _ := board.CoderRemovalScope(first.Payload)
	newScope, _ := board.CoderRemovalScope(second.Payload)
	if oldScope.IdentityObservedAt == newScope.IdentityObservedAt || oldScope.RecordCreatedUTC == newScope.RecordCreatedUTC {
		t.Fatalf("generation did not change: old %+v, new %+v", oldScope, newScope)
	}
}

func TestOwnerCoderRemovalConcurrentRequests(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		different bool
	}{
		{name: "same id"},
		{name: "different ids", different: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newModelChangeFixture(t)
			id := modelChangeTestID("012301230123")
			secondID := id
			if tc.different {
				secondID = modelChangeTestID("abcdefabcdef")
			}
			responses := make(chan int, 2)
			for _, requestID := range []string{id, secondID} {
				go func() { responses <- f.serve(f.request(coderRemovalBody(requestID))).Code }()
			}
			codes := []int{<-responses, <-responses}
			slices.Sort(codes)
			if !slices.Equal(codes, []int{200, 200}) || len(ownerModelInbox(t, f)) != 1 {
				t.Fatalf("concurrent results %v, sends %d", codes, len(ownerModelInbox(t, f)))
			}
		})
	}
}

func TestOwnerCoderRemovalRoutesEachSessionToItsOwnLead(t *testing.T) {
	t.Parallel()
	f := newModelChangeFixture(t)
	betaRoot := filepath.Join(f.store.BaseRoot, "beta")
	provisionAnswerQueue(t, betaRoot, []string{"beta-lead", "beta-1"})
	declareOwnerTestRole(t, betaRoot, "beta-lead", "lead")
	declareOwnerTestRole(t, betaRoot, "beta-1", "coder")
	if err := team.EnsureRecord(f.store.BaseRoot, team.Record{
		Schema: team.SchemaVersion, Name: "beta", Repo: "/work/beta", Session: "beta", State: "open", SubjectDigest: "sha256:" + strings.Repeat("b", 64), CreatedUTC: time.Now().UTC().Add(-time.Hour).Format(time.RFC3339),
		Lead:   team.Seat{Handle: "beta-lead", Program: "claude", Model: "fast", Worktree: "/work/beta-lead"},
		Coders: []team.Seat{{Handle: "beta-1", Program: "claude", Model: "opus", Worktree: "/work/beta-coder"}},
	}); err != nil {
		t.Fatal(err)
	}
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for i := range state.Input.Results {
		nr := &state.Input.Results[i]
		if nr.Name != "amq" {
			continue
		}
		nr.Result.Roster = append(nr.Result.Roster,
			board.RosterEntry{Session: "beta", Handle: "beta-lead", Role: "lead", Harness: "claude", ValidHandle: true, Counted: true},
			board.RosterEntry{Session: "beta", Handle: "beta-1", Role: "coder", Harness: "claude", ValidHandle: true, Counted: true})
		if nr.Result.AMQ == nil {
			nr.Result.AMQ = &board.AMQContext{BaseRoot: f.store.BaseRoot}
		}
		nr.Result.AMQ.Sessions = append(nr.Result.AMQ.Sessions, board.SessionInfo{Name: "beta"})
	}
	if err := f.store.Commit(t.Context(), board.Acquisition{ProjectID: f.store.ProjectID, Input: state.Input}); err != nil {
		t.Fatal(err)
	}
	betaInbox := func() int {
		entries, err := os.ReadDir(filepath.Join(betaRoot, "agents", "beta-lead", "inbox", "new"))
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}
	for _, tc := range []struct {
		body, lead string
	}{
		{body: coderRemovalBody(modelChangeTestID("111122223333")), lead: "source-lead"},
		{body: fmt.Sprintf(`{"action":"team.coder.remove.request","action_id":%q,"session":"beta","handle":"beta-1","kind":"question"}`, modelChangeTestID("444455556666")), lead: "beta-lead"},
	} {
		response := f.serve(f.request(tc.body))
		var result board.AnswerResult
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || response.Code != http.StatusOK || result.Recipient != tc.lead {
			t.Fatalf("session routing: HTTP %d, result %+v, err %v", response.Code, result, err)
		}
		if tc.lead == "source-lead" && betaInbox() != 0 {
			t.Fatal("source request reached the beta lead")
		}
	}
	if len(ownerModelInbox(t, f)) != 1 || betaInbox() != 1 {
		t.Fatalf("cross-session delivery: source %d, beta %d", len(ownerModelInbox(t, f)), betaInbox())
	}
}

func mutateCoderRemovalJournal(t *testing.T, f *answerFixture, id string, mutate func(*board.OwnerActionRecord)) {
	t.Helper()
	q := coderRemovalRequest(id)
	if _, replay, err := f.store.ReserveOwnerCoderRemoval(q, currentCoderRemovalScope(t, f)); err != nil || replay {
		t.Fatalf("reserve journal fixture: replay %v, err %v", replay, err)
	}
	path := filepath.Join(f.store.Dir, "owner-actions", id+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record board.OwnerActionRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	mutate(&record)
	raw, err = json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestOwnerCoderRemovalJournalGuardFailuresRefuse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		prepare func(*testing.T, *answerFixture)
	}{
		{name: "corrupt other action", prepare: func(t *testing.T, f *answerFixture) {
			if err := os.MkdirAll(filepath.Join(f.store.Dir, "owner-actions"), 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(f.store.Dir, "owner-actions", modelChangeTestID("000000000001")+".json")
			if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "unreadable other action", prepare: func(t *testing.T, f *answerFixture) {
			if err := os.MkdirAll(filepath.Join(f.store.Dir, "owner-actions"), 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(f.store.Dir, "owner-actions", modelChangeTestID("000000000002")+".json")
			if err := os.Symlink("missing-journal", path); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "invalid scope", prepare: func(t *testing.T, f *answerFixture) {
			mutateCoderRemovalJournal(t, f, modelChangeTestID("000000000003"), func(record *board.OwnerActionRecord) {
				record.Payload = json.RawMessage(`{"session":"source","handle":"source-1","lead":"source-lead"}`)
			})
		}},
		{name: "fingerprint", prepare: func(t *testing.T, f *answerFixture) {
			mutateCoderRemovalJournal(t, f, modelChangeTestID("000000000004"), func(record *board.OwnerActionRecord) {
				record.Fingerprint = strings.Repeat("0", 64)
			})
		}},
		{name: "state", prepare: func(t *testing.T, f *answerFixture) {
			mutateCoderRemovalJournal(t, f, modelChangeTestID("000000000005"), func(record *board.OwnerActionRecord) {
				record.State = "unexpected"
			})
		}},
		{name: "sent result", prepare: func(t *testing.T, f *answerFixture) {
			mutateCoderRemovalJournal(t, f, modelChangeTestID("000000000006"), func(record *board.OwnerActionRecord) {
				record.State = board.OwnerSendSent
				record.Result = board.AnswerResult{ActionID: record.ActionID, ID: "message-1", Recipient: "source-lead", Thread: "wrong-thread"}
			})
		}},
		{name: "terminal sent result", prepare: func(t *testing.T, f *answerFixture) {
			mutateCoderRemovalJournal(t, f, modelChangeTestID("000000000009"), func(record *board.OwnerActionRecord) {
				record.State = board.OwnerSendSent
				record.Terminal = true
				record.Result = board.AnswerResult{ActionID: record.ActionID, ID: "message-1", Recipient: "source-lead", Thread: "p2p/source-lead__user"}
			})
		}},
		{name: "different generation lead", prepare: func(t *testing.T, f *answerFixture) {
			mutateCoderRemovalJournal(t, f, modelChangeTestID("000000000010"), func(record *board.OwnerActionRecord) {
				scope, valid := board.CoderRemovalScope(record.Payload)
				if !valid {
					t.Fatal("invalid fixture scope")
				}
				scope.Lead = "other-lead"
				record.Payload, _ = json.Marshal(scope)
				record.State = board.OwnerSendSent
				record.Result = board.AnswerResult{ActionID: record.ActionID, ID: "message-1", Recipient: "other-lead", Thread: "p2p/other-lead__user"}
			})
		}},
		{name: "duplicate generation", prepare: func(t *testing.T, f *answerFixture) {
			for _, suffix := range []string{"000000000007", "000000000008"} {
				q := coderRemovalRequest(modelChangeTestID(suffix))
				if _, replay, err := f.store.ReserveOwnerCoderRemoval(q, currentCoderRemovalScope(t, f)); err != nil || replay {
					t.Fatalf("reserve duplicate: replay %v, err %v", replay, err)
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newModelChangeFixture(t)
			tc.prepare(t, f)
			id := modelChangeTestID("eeeeeeeeeeee")
			response := f.serve(f.request(coderRemovalBody(id)))
			if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "could not verify earlier coder removal requests") {
				t.Fatalf("guard failure: HTTP %d: %s", response.Code, response.Body.String())
			}
			requireNoCoderRemovalSideEffects(t, f, id)
		})
	}
}

// Regression: PR #2213 review, a sent result must keep its reservation identity.
func TestOwnerCoderRemovalSentResultActionIDMustMatch(t *testing.T) {
	t.Parallel()
	f := newModelChangeFixture(t)
	id := modelChangeTestID("456745674566")
	mutateCoderRemovalJournal(t, f, id, func(record *board.OwnerActionRecord) {
		record.State = board.OwnerSendSent
		record.Result = board.AnswerResult{ActionID: "different-action", ID: "message-1", Recipient: "source-lead", Thread: "p2p/source-lead__user"}
	})
	response := f.serve(f.request(coderRemovalBody(id)))
	if response.Code != http.StatusBadGateway || len(ownerModelInbox(t, f)) != 0 {
		t.Fatalf("mismatched sent result was accepted: HTTP %d: %s", response.Code, response.Body.String())
	}
}

func TestOwnerCoderRemovalCorruptJournalFailsClosed(t *testing.T) {
	t.Parallel()
	f := newModelChangeFixture(t)
	q := coderRemovalRequest(modelChangeTestID("456745674567"))
	if _, replay, err := f.store.ReserveOwnerCoderRemoval(q, currentCoderRemovalScope(t, f)); err != nil || replay {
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
