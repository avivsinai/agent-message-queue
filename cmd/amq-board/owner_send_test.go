package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	teamlayer "github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func ownerSendTestID(id string) string {
	if len(id) == 14 && strings.HasPrefix(id, "A-") {
		return fmt.Sprintf("A-%08x-%s", time.Now().UTC().Unix()/60, id[2:])
	}
	return id
}

func ownerSendBody(id, text string) string {
	id = ownerSendTestID(id)
	return fmt.Sprintf(`{"action":"send.handle","action_id":%q,"handle":"worker","kind":"todo","text":%q}`, id, text)
}

func ownerSends(t *testing.T, f *answerFixture) []thread.Entry {
	t.Helper()
	raw := f.run("thread", "--root", filepath.Dir(f.rootDir), "--id", "p2p/user__worker", "--include-body", "--json")
	var entries []thread.Entry
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatal(err)
	}
	return entries
}

func postOwnerSend(f *answerFixture, body string) board.AnswerResult {
	w := f.serve(f.request(body))
	var result board.AnswerResult
	_ = json.Unmarshal(w.Body.Bytes(), &result)
	return result
}

func TestOwnerSendDeliversAndReplaysItsSavedResult(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	id := ownerSendTestID("A-0123456789ab")
	w := f.serve(f.request(ownerSendBody(id, "Please inspect this")))
	var first board.AnswerResult
	if err := json.Unmarshal(w.Body.Bytes(), &first); err != nil || w.Code != 200 || first.ID == "" || first.Recipient != "worker" || first.ActionID != id || first.Replayed {
		t.Fatalf("send: HTTP %d result %+v error %v", w.Code, first, err)
	}
	sent := ownerSends(t, f)
	if len(sent) != 1 || sent[0].From != thread.HumanHandle || strings.TrimSpace(sent[0].Body) != "Please inspect this" || sent[0].Kind != "todo" {
		t.Fatalf("unexpected delivered mail: %+v", sent)
	}
	w = f.serve(f.request(ownerSendBody(id, "Please inspect this")))
	var replay board.AnswerResult
	if err := json.Unmarshal(w.Body.Bytes(), &replay); err != nil || w.Code != 200 || !replay.Replayed || replay.ID != first.ID || replay.Thread != first.Thread {
		t.Fatalf("replay: HTTP %d result %+v error %v", w.Code, replay, err)
	}
	if got := len(ownerSends(t, f)); got != 1 {
		t.Fatalf("replay delivered a duplicate: %d sends", got)
	}
	w = f.serve(f.request(ownerSendBody(id, "Changed text")))
	if w.Code != 409 || !strings.Contains(w.Body.String(), "another request") || len(ownerSends(t, f)) != 1 {
		t.Fatalf("conflicting id delivered or returned HTTP %d: %s", w.Code, w.Body.String())
	}

	// Lost-response reproduction: the view goes stale after the committed
	// send. The identical retry must still replay, not take a freshness refusal.
	dir := f.model.Dir + "/.amq"
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/"+board.ConfigFile, []byte(`{"liveness_window":"1ns"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	w = f.serve(f.request(ownerSendBody(id, "Please inspect this")))
	if w.Code != 200 || len(ownerSends(t, f)) != 1 || !strings.Contains(w.Body.String(), `"replayed":true`) {
		t.Fatalf("stale retry did not replay: HTTP %d: %s", w.Code, w.Body.String())
	}
}

func TestOwnerSendNamedSessionRequiresPublishedLead(t *testing.T) {
	t.Parallel()
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "session_only_roster")
	// Publish the named roster without assigning any seat the lead role.
	refreshFixtureLaunchSnapshot(t, f)
	body := strings.Replace(ownerSendBody("A-0123456789ab", "Close when every seat exits"), `"kind"`, `"session":"source","kind"`, 1)
	w := f.serve(f.request(body))
	if w.Code != 409 || !strings.Contains(w.Body.String(), "the team is closed or its lead changed") {
		t.Fatalf("send without a lead: HTTP %d: %s", w.Code, w.Body.String())
	}
	var entries []thread.Entry
	raw := f.run("thread", "--root", f.rootDir, "--id", "p2p/user__worker", "--include-body", "--json")
	if err := json.Unmarshal(raw, &entries); err != nil || len(entries) != 0 {
		t.Fatalf("send without a lead delivered: %+v, error %v", entries, err)
	}
	q := board.AnswerRequest{Action: board.ActionSendHandle, ActionID: ownerSendTestID("A-000000000021"), Session: "source", Handle: "worker", Kind: "todo", Text: "Inspect named root"}
	if _, found, err := f.store.ReserveOwnerAction(q, board.OwnerActionPending); err != nil || found {
		t.Fatalf("reserve named action: found %t, error %v", found, err)
	}
	body = `{"action":"send.handle","action_id":"` + q.ActionID + `","session":"source","handle":"worker","kind":"todo","text":"Inspect named root"}`
	w = f.serve(f.request(body))
	if w.Code != 502 || strings.Contains(w.Body.String(), f.rootDir) || !strings.Contains(w.Body.String(), "amq env --session source") || !strings.Contains(w.Body.String(), "p2p/user__worker") {
		t.Fatalf("named inspection lost its session route: HTTP %d: %s", w.Code, w.Body.String())
	}
}

func TestOwnerSendConcurrentRetryReplays(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	responses := make(chan int, 2)
	for range 2 {
		go func() { responses <- f.serve(f.request(ownerSendBody("A-fedcba987654", "Concurrent"))).Code }()
	}
	codes := []int{<-responses, <-responses}
	slices.Sort(codes)
	if !slices.Equal(codes, []int{200, 200}) || len(ownerSends(t, f)) != 1 {
		t.Fatalf("concurrent retry results %v, sends %d", codes, len(ownerSends(t, f)))
	}
}

func TestOwnerSendKeepsTypedMetadataInsideTheValidatedCommand(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	body := strings.TrimSuffix(ownerSendBody("A-131313131313", "Inspect the baseline"), "}") + `,"context":{"event":"retro-fix"},"labels":["retro-fix"]}`
	if w := f.serve(f.request(body)); w.Code != http.StatusBadRequest || len(ownerSends(t, f)) != 0 {
		t.Fatalf("page bypassed typed-send validation: HTTP %d: %s", w.Code, w.Body.String())
	}

	now := time.Now().UTC()
	fix := board.RetroFixBaseline{Event: board.RetroFixEvent, Metric: board.RetroMetricClosed, Target: 2,
		BaselineWindow: board.BaselineWindow{Period: time.Hour, BaselineSince: now.Add(-time.Hour), BaselineUntil: now, Started: now}}
	q, err := newRetroFixRequest("worker", fix, now)
	if err != nil {
		t.Fatal(err)
	}
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	exec := func(_ context.Context, _ board.Env, _ string, argv []string, stdin io.Reader) ([]byte, error) {
		calls++
		if !slices.Contains(argv, "--context") || !slices.Contains(argv, "--labels") {
			t.Fatalf("missing typed message arguments: %q", argv)
		}
		text, _ := io.ReadAll(stdin)
		if string(text) != q.Text {
			t.Fatalf("body = %q, want %q", text, q.Text)
		}
		return []byte(`{"id":"typed-1","thread":"p2p/user__worker","to":["worker"],"outbox":{"written":true}}`), nil
	}
	result := runOwnerActionWithExec(t.Context(), f.store, f.env, state, q, ownerSendSpec(), exec, func(context.Context) bool { return true })
	if result.ID != "typed-1" || calls != 1 {
		t.Fatalf("typed owner command = %+v after %d sends", result, calls)
	}
	replay := runOwnerActionWithExec(t.Context(), f.store, f.env, state, q, ownerSendSpec(), exec, func(context.Context) bool { return true })
	if !replay.Replayed || calls != 1 {
		t.Fatalf("typed replay = %+v after %d sends", replay, calls)
	}
	q.Context = []byte(`{"event":"changed"}`)
	changed := runOwnerActionWithExec(t.Context(), f.store, f.env, state, q, ownerSendSpec(), exec, func(context.Context) bool { return true })
	if !strings.Contains(changed.Reason, "another request") || calls != 1 {
		t.Fatalf("metadata conflict = %+v after %d sends", changed, calls)
	}
}

func TestOwnerSendQuestionKind(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	request := strings.Replace(ownerSendBody("A-555555555555", "Question"), `"kind":"todo"`, `"kind":"question"`, 1)
	if w := f.serve(f.request(request)); w.Code != 200 || ownerSends(t, f)[0].Kind != "question" {
		t.Fatalf("question request: HTTP %d: %s", w.Code, w.Body.String())
	}
}

func TestOwnerSendPendingReservationRefusesRetry(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	q := board.AnswerRequest{Action: board.ActionSendHandle, ActionID: ownerSendTestID("A-0123456789ab"), Handle: "worker", Kind: "todo", Text: "Never dispatched"}
	if _, replay, err := f.store.ReserveOwnerAction(q, board.OwnerActionPending); err != nil || replay {
		t.Fatalf("reserve: replay %v error %v", replay, err)
	}
	w := f.serve(f.request(ownerSendBody(q.ActionID, q.Text)))
	if w.Code != 502 || !strings.Contains(w.Body.String(), `"indeterminate":true`) || !strings.Contains(w.Body.String(), "check_thread") || len(ownerSends(t, f)) != 0 {
		t.Fatalf("pending retry: HTTP %d: %s", w.Code, w.Body.String())
	}
	logs := f.log.String()
	if !strings.Contains(logs, q.ActionID) || !strings.Contains(logs, "recipient=worker reason=indeterminate-delivery") || strings.Contains(logs, q.Text) {
		t.Fatalf("indeterminate diagnostic lacks non-sensitive context: %s", logs)
	}
	raw, err := os.ReadFile(f.store.Dir + "/owner-actions/" + q.ActionID + ".json")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), q.Text) || !strings.Contains(string(raw), `"state": "pending"`) {
		t.Fatalf("reservation leaked text or lost its state: %s", raw)
	}
	if err := os.WriteFile(f.store.Dir+"/owner-actions/"+q.ActionID+".json", []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if w = f.serve(f.request(ownerSendBody(q.ActionID, q.Text))); w.Code != 502 || len(ownerSends(t, f)) != 0 {
		t.Fatalf("corrupt reservation did not fail closed: HTTP %d: %s", w.Code, w.Body.String())
	}
}

func TestOwnerSendExpiredIDRequiresInspectionWithoutAnotherSend(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	id := fmt.Sprintf("A-%08x-0123456789ab", time.Now().Add(-31*24*time.Hour).UTC().Unix()/60)
	w := f.serve(f.request(ownerSendBody(id, "Do not retry an expired reservation")))
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "older than the retention window") || !strings.Contains(w.Body.String(), "amq thread") || len(ownerSends(t, f)) != 0 {
		t.Fatalf("expired id: HTTP %d: %s", w.Code, w.Body.String())
	}
	if _, err := os.Lstat(f.store.Dir + "/owner-actions/" + id + ".json"); !os.IsNotExist(err) {
		t.Fatalf("expired id created a new reservation: %v", err)
	}
	q := board.AnswerRequest{Action: board.ActionSendHandle, ActionID: id, Handle: "worker", Kind: "todo", Text: "A retained old result"}
	if _, replay, err := f.store.ReserveOwnerAction(q, board.OwnerActionPending); err != nil || replay {
		t.Fatalf("reserve retained old result: replay %v error %v", replay, err)
	}
	if err := f.store.CommitOwnerAction(q, board.OwnerActionPending, board.OwnerSendSent, board.AnswerResult{ID: "old-message", Recipient: "worker", Thread: ownerSendRequestThread(q), ActionID: id}, nil, false); err != nil {
		t.Fatal(err)
	}
	result := postOwnerSend(f, ownerSendBody(id, q.Text))
	if !result.Replayed || result.ID != "old-message" || len(ownerSends(t, f)) != 0 {
		t.Fatalf("retained old result did not replay: %+v", result)
	}
}

func TestOwnerSendFutureIDRefusesBeforeDelivery(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	id := fmt.Sprintf("A-%08x-0123456789ab", time.Now().Add(time.Minute).UTC().Unix()/60)
	w := f.serve(f.request(ownerSendBody(id, "A future attempt is not sent")))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "newer than the board clock") || len(ownerSends(t, f)) != 0 {
		t.Fatalf("future id: HTTP %d: %s", w.Code, w.Body.String())
	}
	if _, err := os.Lstat(f.store.Dir + "/owner-actions/" + id + ".json"); !os.IsNotExist(err) {
		t.Fatalf("future id created a reservation: %v", err)
	}
}

func TestOwnerSendRefusesSeatPinBeforeDelivery(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "", func(f *answerFixture) { f.actor = "worker" })
	w := f.serve(f.request(ownerSendBody("A-0123456789ab", "From the owner")))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "pinned to seat worker") {
		t.Fatalf("seat-pinned send: HTTP %d: %s", w.Code, w.Body.String())
	}
	if entries := ownerSends(t, f); len(entries) != 0 {
		t.Fatalf("seat-pinned send delivered: %+v", entries)
	}
}

func TestOwnerSendGuardRefusals(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	q := board.AnswerRequest{Action: board.ActionSendHandle, ActionID: ownerSendTestID("A-0123456789ab"), Handle: "worker", Kind: "todo", Text: "Not sent"}
	for _, tc := range []struct {
		name, want string
		change     func(*board.Snapshot, *board.Store)
		matches    func(context.Context) bool
	}{
		{name: "installed AMQ changed", want: "identity changed", matches: func(context.Context) bool { return false }},
		{name: "degraded AMQ source", want: "unavailable or degraded", change: func(s *board.Snapshot, _ *board.Store) {
			s.Input.Results[0].Result.Status = board.StatusDegraded
		}},
		{name: "stale publication", want: "published view is stale", change: func(s *board.Snapshot, _ *board.Store) {
			s.PublishedAt = time.Now().Add(-31 * time.Minute)
		}},
		{name: "owner root changed", want: "owner mailbox", change: func(_ *board.Snapshot, s *board.Store) {
			s.BaseRoot += "/other"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := state
			state.Input.Results = slices.Clone(state.Input.Results)
			store := f.store
			if tc.change != nil {
				tc.change(&state, &store)
			}
			matches := tc.matches
			if matches == nil {
				matches = func(context.Context) bool { return true }
			}
			result := submitOwnerSend(t.Context(), store, f.env, state, q, matches)
			if !strings.Contains(result.Reason, tc.want) || len(ownerSends(t, f)) != 0 {
				t.Fatalf("guard did not refuse: %+v", result)
			}
		})
	}
	t.Run("unreadable board config", func(t *testing.T) {
		dir := f.model.Dir + "/.amq"
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir+"/"+board.ConfigFile, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		result := submitOwnerSend(t.Context(), f.store, f.env, state, q, func(context.Context) bool { return true })
		if result.Reason != "board configuration could not be read" || len(ownerSends(t, f)) != 0 {
			t.Fatalf("bad config did not refuse: %+v", result)
		}
	})
	// Review finding: a board.json the last release accepted names the
	// removed Work and New team pages. It is still valid, so the owner's
	// message goes out.
	t.Run("board config from the last release", func(t *testing.T) {
		dir := f.model.Dir + "/.amq"
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		body := `{"pages":["newteam","inbox","flow","projects"],"landing_view":"flow"}`
		if err := os.WriteFile(dir+"/"+board.ConfigFile, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if w := f.serve(f.request(ownerSendBody("A-0123456789ac", "Sent"))); w.Code != http.StatusOK || len(ownerSends(t, f)) != 1 {
			t.Fatalf("last release config: HTTP %d: %s", w.Code, w.Body.String())
		}
	})
}

func TestOwnerSendReservedHumanDoesNotReserve(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	id := ownerSendTestID("A-0123456789ab")
	request := strings.Replace(ownerSendBody(id, "Not sent"), `"handle":"worker"`, `"handle":"user"`, 1)
	if w := f.serve(f.request(request)); w.Code != 409 || len(ownerSends(t, f)) != 0 {
		t.Fatalf("human recipient: HTTP %d: %s", w.Code, w.Body.String())
	}
	if _, err := os.Lstat(f.store.Dir + "/owner-actions/" + id + ".json"); !os.IsNotExist(err) {
		t.Fatalf("human recipient reserved an id: %v", err)
	}
}

func TestOwnerSendPredispatchRefusalDoesNotReserve(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	q := board.AnswerRequest{Action: board.ActionSendHandle, ActionID: ownerSendTestID("A-0123456789ab"), Handle: "worker", Kind: "todo", Text: "Not sent"}
	result := submitOwnerSend(t.Context(), f.store, f.env, state, q, func(context.Context) bool { return false })
	if result.Reason == "" || len(ownerSends(t, f)) != 0 {
		t.Fatalf("version refusal delivered: %+v", result)
	}
	if _, err := os.Lstat(f.store.Dir + "/owner-actions/A-0123456789ab.json"); !os.IsNotExist(err) {
		t.Fatalf("pre-dispatch refusal reserved an id: %v", err)
	}
}

func TestOwnerSendUnreadableRosterRefuses(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	config := filepath.Dir(f.rootDir) + "/meta/config.json"
	if err := os.WriteFile(config, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if w := f.serve(f.request(ownerSendBody("A-0123456789ab", "Not sent"))); w.Code != 409 || len(ownerSends(t, f)) != 0 {
		t.Fatalf("unreadable roster: HTTP %d: %s", w.Code, w.Body.String())
	}
}

func ownerSessionSendBody(id, session, handle, text string) string {
	return fmt.Sprintf(`{"action":"send.handle","action_id":%q,"session":%q,"handle":%q,"kind":"todo","text":%q}`, ownerSendTestID(id), session, handle, text)
}

func publishOwnerSendRoster(t *testing.T, f *answerFixture) {
	t.Helper()
	result := (source.AMQ{}).Read(t.Context(), f.env)
	if result.Status != board.StatusOK {
		t.Fatalf("published roster read failed: %s", result.Detail)
	}
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	input := state.Input
	input.Results = append([]board.NamedResult(nil), input.Results...)
	for i := range input.Results {
		if input.Results[i].Name == "amq" {
			input.Results[i].Result = result
		}
	}
	if err := f.store.Commit(t.Context(), board.Acquisition{ProjectID: f.store.ProjectID, Input: input}); err != nil {
		t.Fatal(err)
	}
	state, err = f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	f.model = state.Project(board.DefaultConfig(), time.Now(), "test")
}

const (
	ownerTestLead  = "source-lead"
	ownerTestCoder = "source-1"
)

func declareOwnerTestRole(t *testing.T, root, handle, role string) {
	t.Helper()
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = deliveryRoot.Close() }()
	record := agentidentity.New(handle, "pi", "", time.Now())
	record.Launch = &agentidentity.LaunchFacts{Role: role}
	if err := agentidentity.Publish(deliveryRoot, record); err != nil {
		t.Fatal(err)
	}
}

func openOwnerTestTeam(t *testing.T, f *answerFixture) {
	t.Helper()
	declareOwnerTestRole(t, f.rootDir, ownerTestLead, "lead")
	declareOwnerTestRole(t, f.rootDir, ownerTestCoder, "coder")
	if err := teamlayer.EnsureRecord(f.store.BaseRoot, teamlayer.Record{
		Schema: teamlayer.SchemaVersion, Name: "source", Repo: "/work/repository", Session: "source",
		State: "open", SubjectDigest: "sha256:" + strings.Repeat("a", 64), CreatedUTC: "2026-12-01T09:00:00Z",
		Lead:   teamlayer.Seat{Handle: ownerTestLead, Program: "pi", Worktree: "/work/lead"},
		Coders: []teamlayer.Seat{{Handle: ownerTestCoder, Program: "pi", Worktree: "/work/coder", Model: "provider/shared-model"}},
	}); err != nil {
		t.Fatal(err)
	}
}

func closeOwnerTestTeam(t *testing.T, f *answerFixture) {
	t.Helper()
	records, err := teamlayer.List(f.store.BaseRoot)
	if err != nil || len(records) != 1 {
		t.Fatalf("records = %d, error %v", len(records), err)
	}
	records[0].State = "closed"
	records[0].ClosedUTC = "2026-12-03T09:00:00Z"
	data, err := json.MarshalIndent(records[0], "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.store.BaseRoot, "extensions", "amq-team", "teams", "source.json")
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func ownerChildSends(t *testing.T, f *answerFixture, root, handle string) []thread.Entry {
	t.Helper()
	id := ownerSendRequestThread(board.AnswerRequest{Handle: handle})
	raw := f.run("thread", "--root", root, "--id", id, "--include-body", "--json")
	var entries []thread.Entry
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatal(err)
	}
	return entries
}

func TestOwnerSendDeliversToAPublishedChildSession(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	otherRoot := filepath.Join(filepath.Dir(f.rootDir), "other")
	provisionAnswerQueue(t, otherRoot, []string{"other-only", "user"})
	provisionAnswerQueue(t, f.rootDir, []string{ownerTestLead, ownerTestCoder, "user"})
	openOwnerTestTeam(t, f)
	publishOwnerSendRoster(t, f)
	sourceRoot := f.rootDir

	foreign := ownerSessionSendBody("A-abc123456789", "source", "other-only", "Must not cross sessions")
	w := f.serve(f.request(foreign))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "the team is closed or its lead changed") || len(ownerChildSends(t, f, sourceRoot, "other-only")) != 0 {
		t.Fatalf("a handle declared only in another session was accepted: HTTP %d: %s", w.Code, w.Body.String())
	}

	id := ownerSendTestID("A-bcd123456789")
	w = f.serve(f.request(ownerSessionSendBody(id, "source", ownerTestLead, "Please inspect the child session")))
	delivered := ownerChildSends(t, f, sourceRoot, ownerTestLead)
	var result board.AnswerResult
	decodeErr := json.Unmarshal(w.Body.Bytes(), &result)
	if decodeErr != nil || w.Code != http.StatusOK || len(delivered) != 1 || delivered[0].ID != result.ID || delivered[0].Thread != result.Thread || delivered[0].From != thread.HumanHandle || !slices.Equal(delivered[0].To, []string{ownerTestLead}) || delivered[0].Kind != "todo" || strings.TrimSpace(delivered[0].Body) != "Please inspect the child session" {
		t.Fatalf("child did not receive the actual CLI delivery: HTTP %d: %s; entries = %+v", w.Code, w.Body.String(), delivered)
	}
	// Closing a team must not invalidate a saved result or duplicate its mail.
	closeOwnerTestTeam(t, f)
	w = f.serve(f.request(ownerSessionSendBody(id, "source", ownerTestLead, "Please inspect the child session")))
	result = board.AnswerResult{}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != http.StatusOK || !result.Replayed || len(ownerChildSends(t, f, sourceRoot, ownerTestLead)) != 1 {
		t.Fatalf("closed-team replay: HTTP %d result %+v error %v", w.Code, result, err)
	}

	// A real child is still outside the owner action's published session set.
	laterRoot := filepath.Join(filepath.Dir(f.rootDir), "later")
	provisionAnswerQueue(t, laterRoot, []string{"later-user", "user"})
	unpublished := ownerSessionSendBody("A-def123456789", "later", "later-user", "Must stay outside the published roster")
	w = f.serve(f.request(unpublished))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "owner mailbox route changed") || len(ownerChildSends(t, f, laterRoot, "later-user")) != 0 {
		t.Fatalf("an unpublished child session was accepted: HTTP %d: %s", w.Code, w.Body.String())
	}
}

func TestOwnerSendRequiresTheSelectedTeamLeadClosed(t *testing.T) {
	t.Parallel()
	testOwnerSendRequiresTheSelectedTeamLead(t, "closed team")
}
func TestOwnerSendRequiresTheSelectedTeamLeadCoder(t *testing.T) {
	t.Parallel()
	testOwnerSendRequiresTheSelectedTeamLead(t, "coder recipient")
}
func TestOwnerSendRequiresTheSelectedTeamLeadNonTeam(t *testing.T) {
	t.Parallel()
	testOwnerSendRequiresTheSelectedTeamLead(t, "published non-team session")
}
func TestOwnerSendRequiresTheSelectedTeamLeadChanged(t *testing.T) {
	t.Parallel()
	testOwnerSendRequiresTheSelectedTeamLead(t, "live lead changed without republish")
}
func TestOwnerSendRequiresTheSelectedTeamLeadTwoLeads(t *testing.T) {
	t.Parallel()
	testOwnerSendRequiresTheSelectedTeamLead(t, "two live leads")
}

func testOwnerSendRequiresTheSelectedTeamLead(t *testing.T, selected string) {
	matched := 0
	for _, test := range []struct{ name, id, handle string }{
		{name: "closed team", id: "A-ccd123456789", handle: ownerTestLead},
		{name: "coder recipient", id: "A-ddc123456789", handle: ownerTestCoder},
		{name: "published non-team session", id: "A-eec123456789", handle: "worker"},
		{name: "live lead changed without republish", id: "A-ffc123456789", handle: ownerTestLead},
		{name: "two live leads", id: "A-abc12345678a", handle: ownerTestLead},
	} {
		if test.name != selected {
			continue
		}
		matched++
		t.Run(test.name, func(t *testing.T) {
			f := newAnswerFixture(t, buildAnswerCLI(t), "")
			if test.name != "published non-team session" {
				provisionAnswerQueue(t, f.rootDir, []string{ownerTestLead, ownerTestCoder, "user"})
				openOwnerTestTeam(t, f)
			}
			publishOwnerSendRoster(t, f)
			if test.name == "closed team" {
				closeOwnerTestTeam(t, f)
			}
			if test.name == "live lead changed without republish" {
				// The published roster still has the old lead. Only the live
				// identity records have changed, so the old route must close.
				declareOwnerTestRole(t, f.rootDir, ownerTestLead, "coder")
				declareOwnerTestRole(t, f.rootDir, ownerTestCoder, "lead")
			}
			if test.name == "two live leads" {
				declareOwnerTestRole(t, f.rootDir, ownerTestCoder, "lead")
			}
			w := f.serve(f.request(ownerSessionSendBody(test.id, "source", test.handle, "This recipient is not authorized")))
			if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "the team is closed or its lead changed") || len(ownerChildSends(t, f, f.rootDir, test.handle)) != 0 {
				t.Fatalf("unauthorized send: HTTP %d: %s", w.Code, w.Body.String())
			}
			id := ownerSendTestID(test.id)
			if _, err := os.Lstat(filepath.Join(f.store.Dir, "owner-actions", id+".json")); !os.IsNotExist(err) {
				t.Fatalf("refused send reserved an action: %v", err)
			}
		})
	}
	if matched != 1 {
		t.Fatalf("selected owner send row %q matched %d rows", selected, matched)
	}
}

func TestOwnerSendIsolatesAnUnreadableTeamRecord(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	provisionAnswerQueue(t, f.rootDir, []string{ownerTestLead, ownerTestCoder, "user"})
	openOwnerTestTeam(t, f)
	otherRoot := filepath.Join(f.store.BaseRoot, "other")
	provisionAnswerQueue(t, otherRoot, []string{"other-lead", "other-1", "user"})
	declareOwnerTestRole(t, otherRoot, "other-lead", "lead")
	declareOwnerTestRole(t, otherRoot, "other-1", "coder")
	if err := teamlayer.EnsureRecord(f.store.BaseRoot, teamlayer.Record{
		Schema: teamlayer.SchemaVersion, Name: "other", Repo: "/work/other", Session: "other",
		State: "open", SubjectDigest: "sha256:" + strings.Repeat("b", 64), CreatedUTC: "2026-12-01T09:00:00Z",
		Lead:   teamlayer.Seat{Handle: "other-lead", Program: "pi", Worktree: "/work/lead"},
		Coders: []teamlayer.Seat{{Handle: "other-1", Program: "pi", Worktree: "/work/coder", Model: "provider/shared-model"}},
	}); err != nil {
		t.Fatal(err)
	}
	publishOwnerSendRoster(t, f)
	record := filepath.Join(f.store.BaseRoot, "extensions", "amq-team", "teams", "source.json")
	if err := os.WriteFile(record, []byte(`{"schema":`), 0o600); err != nil {
		t.Fatal(err)
	}

	badID := ownerSendTestID("A-bad12345678a")
	if w := f.serve(f.request(ownerSessionSendBody(badID, "source", ownerTestLead, "Refuse an unreadable team"))); w.Code != http.StatusConflict || len(ownerChildSends(t, f, f.rootDir, ownerTestLead)) != 0 {
		t.Fatalf("unreadable team send: HTTP %d: %s", w.Code, w.Body.String())
	}
	if _, err := os.Lstat(filepath.Join(f.store.Dir, "owner-actions", badID+".json")); !os.IsNotExist(err) {
		t.Fatalf("unreadable team reserved an action: %v", err)
	}
	goodID := ownerSendTestID("A-fa112345678a")
	if w := f.serve(f.request(ownerSessionSendBody(goodID, "other", "other-lead", "Keep a good team working"))); w.Code != http.StatusOK || len(ownerChildSends(t, f, otherRoot, "other-lead")) != 1 {
		t.Fatalf("good team send: HTTP %d: %s", w.Code, w.Body.String())
	}
}

func TestTeamSendBindingMatchesSessionAndRecipient(t *testing.T) {
	t.Parallel()
	model := board.Model{TeamPage: board.TeamViewPage{Sessions: []board.TeamSessionPage{
		{Session: "alpha", OwnerSendSession: "alpha", OwnerSendHandle: "lead"},
		{Session: "beta", OwnerSendSession: "beta", OwnerSendHandle: "lead"},
	}}}
	for _, test := range []struct {
		name, session, handle string
		want                  bool
	}{
		{name: "alpha", session: "alpha", handle: "lead", want: true},
		{name: "beta", session: "beta", handle: "lead", want: true},
		{name: "same handle in another session", session: "missing", handle: "lead", want: false},
		{name: "same session another handle", session: "alpha", handle: "coder", want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := teamSendBinding(&model, test.session, test.handle); got != test.want {
				t.Fatalf("binding %q/%q = %v, want %v", test.session, test.handle, got, test.want)
			}
		})
	}
}

func TestTeamSendRecordClosedState(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		records teamlayer.ListResult
		want    bool
	}{
		{name: "open record", records: teamlayer.ListResult{Teams: []teamlayer.Record{{Session: "alpha", State: "open"}}}, want: true},
		{name: "closed record", records: teamlayer.ListResult{Teams: []teamlayer.Record{{Session: "alpha", State: "closed"}}}, want: false},
		{name: "unreadable record", records: teamlayer.ListResult{Skipped: []teamlayer.SkippedRecord{{Name: "alpha.json"}}}, want: false},
		{name: "other session closed", records: teamlayer.ListResult{Teams: []teamlayer.Record{{Session: "beta", State: "closed"}}}, want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := teamSendRecordOpen(test.records, "alpha"); got != test.want {
				t.Fatalf("record open = %v, want %v", got, test.want)
			}
		})
	}
}

func TestOwnerSendRefusesClientMetadata(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	id := ownerSendTestID("A-ada123456789")
	before := len(ownerSends(t, f))
	for _, field := range []string{
		`"context":"retro-fix"`,
		`"context":{"event":"retro-fix"}`,
		`"labels":"retro-fix"`,
		`"labels":["retro-fix"]`,
	} {
		t.Run(field, func(t *testing.T) {
			body := strings.TrimSuffix(ownerSendBody(id, "Client metadata is not accepted"), "}") + "," + field + "}"
			w := f.serve(f.request(body))
			if w.Code != http.StatusBadRequest || len(ownerSends(t, f)) != before {
				t.Fatalf("client metadata was accepted: HTTP %d: %s", w.Code, w.Body.String())
			}
			if _, err := os.Lstat(filepath.Join(f.store.Dir, "owner-actions", id+".json")); !os.IsNotExist(err) {
				t.Fatalf("client metadata reserved an action: %v", err)
			}
		})
	}
}

func TestOwnerSendRefusesUnknownAndPathLikeSessions(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	publishOwnerSendRoster(t, f)
	for _, test := range []struct {
		id, session, reason string
	}{
		{id: "A-cde123456789", session: "missing", reason: "owner mailbox route changed"},
		{id: "A-def123456789", session: "..", reason: "invalid answer request"},
		{id: "A-ef0123456789", session: "../source", reason: "invalid answer request"},
		{id: "A-f0123456789a", session: "other/path", reason: "invalid answer request"},
	} {
		t.Run(test.session, func(t *testing.T) {
			w := f.serve(f.request(ownerSessionSendBody(test.id, test.session, "worker", "Must not leave the selected session")))
			if w.Code < 400 || w.Code >= 500 || !strings.Contains(w.Body.String(), test.reason) {
				t.Fatalf("unsafe session: HTTP %d: %s", w.Code, w.Body.String())
			}
		})
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(f.rootDir), "missing")); !os.IsNotExist(err) {
		t.Fatalf("an unknown session created a queue directory: %v", err)
	}
}

func TestOwnerSendRequestRefusals(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	id := ownerSendTestID("A-0123456789ab")
	for _, tc := range []struct{ name, body string }{
		{"missing id", strings.Replace(ownerSendBody(id, "text"), `"action_id":"`+id+`",`, "", 1)},
		{"bad id", ownerSendBody("A-0123456789AB", "text")},
		{"unknown kind", strings.Replace(ownerSendBody(id, "text"), `"todo"`, `"request"`, 1)},
		{"missing handle", strings.Replace(ownerSendBody(id, "text"), `"handle":"worker",`, "", 1)},
		{"invalid handle", strings.Replace(ownerSendBody(id, "text"), `"worker"`, `"Worker"`, 1)},
		{"invalid session", strings.Replace(ownerSendBody(id, "text"), `"kind"`, `"session":"../source","kind"`, 1)},
		{"unknown session", strings.Replace(ownerSendBody(id, "text"), `"kind"`, `"session":"missing","kind"`, 1)},
		{"outside roster", strings.Replace(ownerSendBody(id, "text"), `"worker"`, `"stranger"`, 1)},
		{"blank text", strings.Replace(ownerSendBody(id, "text"), `"text"`, `" "`, 1)},
		{"client command", strings.TrimSuffix(ownerSendBody(id, "text"), "}") + `,"argv":["amq","send"]}`},
		{"fanout is not this PR", `{"action":"send.session","action_id":"` + ownerSendTestID("A-0123456789ab") + `","session":"source","kind":"todo","text":"text"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if w := f.serve(f.request(tc.body)); w.Code < 400 || w.Code >= 500 {
				t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
			}
		})
	}
	t.Run("text bytes", func(t *testing.T) {
		if w := f.serve(f.request(ownerSendBody("A-fedcba987650", strings.Repeat("é", 32<<10)))); w.Code != 200 {
			t.Fatalf("64 KiB text refused: HTTP %d: %s", w.Code, w.Body.String())
		}
		before := len(ownerSends(t, f))
		result := postOwnerSend(f, ownerSendBody("A-fedcba987654", strings.Repeat("a", 64<<10+1)))
		if result.Reason != "the message is over the length limit" || len(ownerSends(t, f)) != before {
			t.Fatalf("overlong text did not get the specific refusal: %+v", result)
		}
	})
	for _, decline := range []string{"stranger", "missing"} {
		raw := f.run("thread", "--root", filepath.Dir(f.rootDir), "--id", "p2p/user__"+decline, "--json")
		var entries []thread.Entry
		if json.Unmarshal(raw, &entries) == nil && len(entries) != 0 {
			t.Fatalf("refusal delivered to %s", decline)
		}
	}
}
