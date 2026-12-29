package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/team"
)

type ownerLaunchFakeRunner struct {
	t       *testing.T
	calls   [][]string
	replies map[string][]byte
	errs    map[string]error
}

func (r *ownerLaunchFakeRunner) Run(_ context.Context, _ string, argv []string) ([]byte, error) {
	r.t.Helper()
	r.calls = append(r.calls, append([]string(nil), argv...))
	key := strings.Join(argv, " ")
	reply, ok := r.replies[key]
	if !ok {
		r.t.Fatalf("unexpected command: %s", key)
	}
	return reply, r.errs[key]
}

func (r *ownerLaunchFakeRunner) RunLimited(ctx context.Context, dir string, argv []string, _ int) ([]byte, error) {
	return r.Run(ctx, dir, argv)
}

func (r *ownerLaunchFakeRunner) count(argv ...string) int {
	key := strings.Join(argv, " ")
	n := 0
	for _, call := range r.calls {
		if strings.Join(call, " ") == key {
			n++
		}
	}
	return n
}

func ownerLaunchTestQuestion(action, id, generation string) board.AnswerRequest {
	return board.AnswerRequest{Action: action, ActionID: ownerSendTestID(id), Session: "collab", Generation: generation}
}

func TestDispatchOwnerLaunchCloseAndResume(t *testing.T) {
	t.Parallel()
	closePreview := `{"schema":"amq/launch-close/v1","session":"collab","generation":"generation-1","dry_run":true,"outcome":"would_close","exit_code":0}`
	closedPreview := `{"schema":"amq/launch-close/v1","session":"collab","dry_run":true,"outcome":"already_closed","exit_code":0}`
	for _, test := range []struct {
		name, id, generation, action, outcome, apply string
		replies                                      map[string][]byte
	}{
		{
			name: "close", id: "A-0123456789ab", generation: "generation-1", action: board.ActionCloseSession, outcome: "closed",
			apply: "amq launch close --session collab --if-generation generation-1 --json",
			replies: map[string][]byte{
				"amq launch close --session collab --dry-run --json":                    []byte(closePreview),
				"amq launch close --session collab --if-generation generation-1 --json": []byte(`{"schema":"amq/launch-close/v1","session":"collab","dry_run":false,"outcome":"closed","exit_code":0}`),
			},
		},
		{
			name: "close is idempotent", id: "A-0123456789ac", generation: "generation-1", action: board.ActionCloseSession, outcome: "already_closed",
			replies: map[string][]byte{"amq launch close --session collab --dry-run --json": []byte(closedPreview)},
		},
		{
			name: "reboot resume", id: "A-0123456789ad", generation: "generation-1", action: board.ActionResumeSession, outcome: "started",
			apply: "amq launch resume --session collab --if-generation generation-1 --json",
			replies: map[string][]byte{
				"amq launch resume --session collab --if-generation generation-1 --dry-run --json": []byte(`{"dry_run":true,"sessions":[{"session":"collab","status":"eligible","generation":"generation-1"}]}`),
				"amq launch resume --session collab --if-generation generation-1 --json":           []byte(`{"dry_run":false,"sessions":[{"session":"collab","status":"started"}]}`),
			},
		},
		{
			name: "closed resume keeps conversations", id: "A-0123456789ae", action: board.ActionResumeSession, outcome: "started",
			apply: "amq launch --session collab --resume-only --json",
			replies: map[string][]byte{
				"amq launch close --session collab --dry-run --json": []byte(closedPreview),
				"amq session list --json":                            []byte(`{"sessions":[{"name":"collab","kind":"canonical","agents":["lead","coder","user"],"conversations":[{"handle":"lead","id":"old-lead","state":"ready","source":"launch"},{"handle":"coder","id":"old-coder","state":"ready","source":"launch"}]}]}`),
				"amq launch --session collab --resume-only --json":   []byte(`{"session":"collab","outcome":"created","aggregate_code":0,"agents":[{"code":0,"conversation_disposition":"resumed"},{"code":0,"conversation_disposition":"resumed"}]}`),
			},
		},
		{
			name: "closed resume starts a declared fresh seat", id: "A-0123456789b3", action: board.ActionResumeSession, outcome: "started",
			apply: "amq launch --session collab --resume-only --json",
			replies: map[string][]byte{
				"amq launch close --session collab --dry-run --json": []byte(closedPreview),
				"amq session list --json":                            []byte(`{"sessions":[{"name":"collab","kind":"canonical","agents":["lead","coder","user"],"conversations":[{"handle":"lead","id":"old-lead","state":"ready","source":"launch"},{"handle":"coder","id":"old-coder","state":"ready","source":"launch"}]}]}`),
				// Regression (agent-message-queue-cxgm.5): the board reported a good
				// start of a declared fresh/disabled seat as "not confirmed".
				"amq launch --session collab --resume-only --json": []byte(`{"session":"collab","outcome":"created","aggregate_code":0,"agents":[{"code":0,"conversation_disposition":"resumed"},{"code":0,"conversation_disposition":"fresh"}]}`),
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := board.Store{Dir: t.TempDir()}
			q := ownerLaunchTestQuestion(test.action, test.id, test.generation)
			runner := &ownerLaunchFakeRunner{t: t, replies: test.replies}
			result := dispatchOwnerLaunch(t.Context(), store, runner, t.TempDir(), q)
			if result.Reason != "" || result.Indeterminate || result.ID != q.ActionID || result.Outcome != test.outcome {
				t.Fatalf("dispatch = %+v", result)
			}
			applies := 0
			if test.apply != "" {
				applies = 1
			}
			if test.apply != "" && runner.count(strings.Split(test.apply, " ")...) != applies {
				t.Fatalf("apply calls = %d, want %d: %v", runner.count(strings.Split(test.apply, " ")...), applies, runner.calls)
			}
			replay := dispatchOwnerLaunch(t.Context(), store, runner, t.TempDir(), q)
			if !replay.Replayed || replay.ID != result.ID || replay.Outcome != result.Outcome {
				t.Fatalf("replay = %+v", replay)
			}
			if test.apply != "" && runner.count(strings.Split(test.apply, " ")...) != applies {
				t.Fatalf("replay repeated apply: %v", runner.calls)
			}
		})
	}
}

func TestOwnerLaunchPreflightRefusalDoesNotReserve(t *testing.T) {
	t.Parallel()
	store := board.Store{Dir: t.TempDir()}
	q := ownerLaunchTestQuestion(board.ActionCloseSession, "A-0123456789af", "generation-1")
	runner := &ownerLaunchFakeRunner{t: t, errs: map[string]error{
		"amq launch close --session collab --dry-run --json": errors.New("amq: seat_live_or_unverified"),
	}, replies: map[string][]byte{
		"amq launch close --session collab --dry-run --json": []byte(`{"schema":"amq/launch-close/v1","session":"collab","dry_run":true,"outcome":"action_required","exit_code":6,"reason":"seat_live_or_unverified"}`),
	}}
	result := dispatchOwnerLaunch(t.Context(), store, runner, t.TempDir(), q)
	if result.Reason != "seat_live_or_unverified" || result.Indeterminate {
		t.Fatalf("preflight refusal = %+v", result)
	}
	if _, err := os.Stat(filepath.Join(store.Dir, "owner-actions", q.ActionID+".json")); !os.IsNotExist(err) {
		t.Fatalf("preflight refusal reserved an action: %v", err)
	}
}

func TestOwnerLaunchRefusesChangedGenerations(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, action, id string
		replies          map[string][]byte
	}{
		{name: "close", action: board.ActionCloseSession, id: "A-000000000011", replies: map[string][]byte{
			"amq launch close --session collab --dry-run --json": []byte(`{"schema":"amq/launch-close/v1","session":"collab","generation":"different","dry_run":true,"outcome":"would_close","exit_code":0}`),
		}},
		{name: "previous-boot resume", action: board.ActionResumeSession, id: "A-000000000012", replies: map[string][]byte{
			"amq launch resume --session collab --if-generation selected --dry-run --json": []byte(`{"dry_run":true,"sessions":[{"session":"collab","status":"eligible","generation":"different"}]}`),
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			q := ownerLaunchTestQuestion(test.action, test.id, "selected")
			runner := &ownerLaunchFakeRunner{t: t, replies: test.replies}
			store := board.Store{Dir: t.TempDir()}
			if result := dispatchOwnerLaunch(t.Context(), store, runner, t.TempDir(), q); !strings.Contains(result.Reason, "generation changed") || result.Indeterminate {
				t.Fatalf("stale generation = %+v", result)
			}
			if len(runner.calls) != 1 {
				t.Fatalf("stale generation dispatched %v", runner.calls)
			}
			if _, err := os.Stat(filepath.Join(store.Dir, "owner-actions", q.ActionID+".json")); !os.IsNotExist(err) {
				t.Fatalf("stale generation wrote a reservation: %v", err)
			}
		})
	}
}

func TestOwnerLaunchRefusesResumeWithoutEverySavedConversation(t *testing.T) {
	t.Parallel()
	q := ownerLaunchTestQuestion(board.ActionResumeSession, "A-000000000013", "")
	runner := &ownerLaunchFakeRunner{t: t, replies: map[string][]byte{
		"amq launch close --session collab --dry-run --json": []byte(`{"schema":"amq/launch-close/v1","session":"collab","dry_run":true,"outcome":"already_closed","exit_code":0}`),
		"amq session list --json":                            []byte(`{"sessions":[{"name":"collab","kind":"canonical","agents":["lead","coder"],"conversations":[{"handle":"lead","id":"saved-lead","state":"ready","source":"launch"},{"handle":"coder","state":"uncertain","source":"launch"}]}]}`),
	}}
	if result := dispatchOwnerLaunch(t.Context(), board.Store{Dir: t.TempDir()}, runner, t.TempDir(), q); !strings.Contains(result.Reason, "saved launch conversation") || result.Indeterminate {
		t.Fatalf("missing saved conversation = %+v", result)
	}
	if len(runner.calls) != 2 {
		t.Fatalf("unsafe resume dispatched %v", runner.calls)
	}
}

func TestOwnerLaunchRefusesDeclaredRecordBeforeReservation(t *testing.T) {
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	if err := team.EnsureRecord(f.store.BaseRoot, team.Record{
		Schema: team.SchemaVersion, Name: "source", Session: "source", Repo: "/work/repository",
		State: "open", Origin: team.OriginDeclared, CreatedUTC: "2026-12-09T20:00:00Z",
		Lead:   team.Seat{Handle: "director", Program: "claude", Model: "lead-model", Worktree: "/work/lead"},
		Coders: []team.Seat{{Handle: "writer", Program: "claude", Model: "coder-model", Worktree: "/work/coder"}},
	}); err != nil {
		t.Fatal(err)
	}
	publishOwnerSendRoster(t, f)
	q := ownerLaunchTestQuestion(board.ActionResumeSession, "A-0123456789d1", "")
	body := fmt.Sprintf(`{"action":"resume.session","action_id":%q,"session":"source"}`, q.ActionID)
	response := f.serve(f.request(body))
	want := "session source is reserved by a declared team; launch into a new session"
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), want) {
		t.Fatalf("declared owner launch: HTTP %d: %s", response.Code, response.Body.String())
	}
	if _, err := os.Stat(filepath.Join(f.store.Dir, "owner-actions", q.ActionID+".json")); !os.IsNotExist(err) {
		t.Fatalf("declared owner launch reserved an action: %v", err)
	}
}

func TestOwnerLaunchRefusesBaseReservationBeforeReservation(t *testing.T) {
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	identity, err := fsq.SnapshotDeliveryRoot(f.store.BaseRoot)
	if err != nil {
		t.Fatal(err)
	}
	base, err := fsq.OpenDeliveryRoot(f.store.BaseRoot, identity)
	if err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteDeclaredReservation(base, "source"); err != nil {
		t.Fatal(err)
	}
	if err := base.Close(); err != nil {
		t.Fatal(err)
	}
	publishOwnerSendRoster(t, f)
	q := ownerLaunchTestQuestion(board.ActionResumeSession, "A-0123456789d2", "")
	body := fmt.Sprintf(`{"action":"resume.session","action_id":%q,"session":"source"}`, q.ActionID)
	response := f.serve(f.request(body))
	want := "session source is reserved by a declared team; launch into a new session"
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), want) {
		t.Fatalf("base-reserved owner launch: HTTP %d: %s", response.Code, response.Body.String())
	}
	if _, err := os.Stat(filepath.Join(f.store.Dir, "owner-actions", q.ActionID+".json")); !os.IsNotExist(err) {
		t.Fatalf("base-reserved owner launch reserved an action: %v", err)
	}
}

func TestOwnerLaunchLogsIndeterminateResult(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	q := ownerLaunchTestQuestion(board.ActionCloseSession, "A-000000000014", "selected")
	if _, found, err := f.store.ReserveOwnerAction(q, board.OwnerActionPending); err != nil || found {
		t.Fatalf("reserve: found %t, error %v", found, err)
	}
	body := `{"action":"close.session","action_id":"` + q.ActionID + `","session":"collab","generation":"selected"}`
	if response := f.serve(f.request(body)); response.Code != 502 {
		t.Fatalf("pending response = %d: %s", response.Code, response.Body.String())
	}
	logs := f.log.String()
	if !strings.Contains(logs, "owner-launch action="+q.ActionID) || !strings.Contains(logs, "session=collab reason=indeterminate-launch") {
		t.Fatalf("launch diagnostic = %q", logs)
	}
}

func TestOwnerLaunchUnexpectedOutcomeStaysIndeterminate(t *testing.T) {
	t.Parallel()
	store := board.Store{Dir: t.TempDir()}
	q := ownerLaunchTestQuestion(board.ActionResumeSession, "A-0123456789b0", "generation-1")
	apply := []string{"amq", "launch", "resume", "--session", "collab", "--if-generation", "generation-1", "--json"}
	runner := &ownerLaunchFakeRunner{t: t, replies: map[string][]byte{
		"amq launch resume --session collab --if-generation generation-1 --dry-run --json": []byte(`{"dry_run":true,"sessions":[{"session":"collab","status":"eligible","generation":"generation-1"}]}`),
		strings.Join(apply, " "): []byte(`{"dry_run":false,"sessions":[{"session":"collab","status":"action_required","reason":"resume_failed"}]}`),
	}}
	result := dispatchOwnerLaunch(t.Context(), store, runner, t.TempDir(), q)
	if !result.Indeterminate || !strings.Contains(result.Reason, "did not confirm") {
		t.Fatalf("unexpected outcome = %+v", result)
	}
	record, found, err := store.LookupOwnerAction(q)
	if err != nil || !found || record.State != board.OwnerActionPending {
		t.Fatalf("saved record = %+v, found %t, error %v", record, found, err)
	}
	_ = dispatchOwnerLaunch(t.Context(), store, runner, t.TempDir(), q)
	if got := runner.count(apply...); got != 1 {
		t.Fatalf("indeterminate retry executed %d applies", got)
	}
}

func TestOwnerLaunchRebootPreviewRefusesFailedRunner(t *testing.T) {
	t.Parallel()
	q := ownerLaunchTestQuestion(board.ActionResumeSession, "A-0123456789b2", "generation-1")
	key := "amq launch resume --session collab --if-generation generation-1 --dry-run --json"
	runner := &ownerLaunchFakeRunner{t: t, replies: map[string][]byte{
		key: []byte(`{"dry_run":true,"sessions":[{"session":"collab","status":"eligible","generation":"generation-1"}]}`),
	}, errs: map[string]error{key: errors.New("preview failed")}}
	if err := ownerLaunchRebootPreview(t.Context(), runner, t.TempDir(), q); err == nil {
		t.Fatal("eligible preview with a failed runner was accepted")
	}
}

func TestOwnerLaunchRejectsFreshSessionResume(t *testing.T) {
	t.Parallel()
	raw := json.RawMessage(`{"session":"collab","outcome":"created","aggregate_code":0,"agents":[{"code":0,"conversation_disposition":"fresh_after_stale"}]}`)
	q := ownerLaunchTestQuestion(board.ActionResumeSession, "A-0123456789b1", "")
	if outcome, err := checkOwnerLaunchSessionResumeResult(q)(raw, nil); err == nil || outcome != "" {
		t.Fatalf("fresh resume was accepted: outcome %q error %v", outcome, err)
	}
}
