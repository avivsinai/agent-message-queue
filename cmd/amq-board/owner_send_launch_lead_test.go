package main

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/roster"
	teamlayer "github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// recordFixtureTeam declares the "source" session as a team through the
// production record writer, as amq team declare does for an existing session.
// The board admits a session as a team only when its AMQ team record exists,
// and an owner send needs that team.
func recordFixtureTeam(t *testing.T, f *answerFixture, lead string) {
	t.Helper()
	if err := teamlayer.EnsureRecord(f.store.BaseRoot, teamlayer.Record{
		Schema: teamlayer.SchemaVersion, Origin: teamlayer.OriginDeclared, Name: "source", Repo: "/work/repository",
		Session: "source", State: "open", CreatedUTC: "2026-12-01T09:00:00Z",
		Lead: teamlayer.Seat{Handle: lead, Program: "pi", Worktree: "/work/lead"},
	}); err != nil {
		t.Fatal(err)
	}
}

func publishFixtureLaunchRole(t *testing.T, f *answerFixture, handle, role string) {
	t.Helper()
	record := agentidentity.New(handle, "pi", "", time.Now())
	record.Launch = &agentidentity.LaunchFacts{Role: role}
	identity, err := fsq.SnapshotDeliveryRoot(f.rootDir)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(f.rootDir, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if err := agentidentity.Publish(root, record); err != nil {
		t.Fatal(err)
	}
	refreshFixtureLaunchSnapshot(t, f)
}

func refreshFixtureLaunchSnapshot(t *testing.T, f *answerFixture) board.Snapshot {
	t.Helper()
	result := (source.AMQ{SessionEnv: func(ctx context.Context, env board.Env, session string) (board.Env, error) {
		_, pinned, err := resolveBoardSession(ctx, env, session)
		return pinned, err
	}}).Read(t.Context(), f.env)
	if result.Status != board.StatusOK {
		t.Fatalf("launch facts did not read: %+v", result)
	}
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	input := state.Input
	for i := range input.Results {
		if input.Results[i].Name == "amq" {
			input.Results[i].Result = result
		}
	}
	history, messages, blobs, receipts := source.ReadHistory(t.Context(), f.env, f.store.BaseRoot, nil, nil)
	if history.Status != board.StatusOK {
		t.Fatalf("history: %s", history.Detail)
	}
	acquisition := board.Acquisition{ProjectID: state.ProjectID, Input: input, Messages: messages, AnswerReceipts: receipts, Evidence: blobs}
	if err := f.store.Commit(t.Context(), acquisition); err != nil {
		t.Fatal(err)
	}
	updated, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	f.model = updated.Project(board.DefaultConfig(), time.Now(), "test")
	return updated
}

func TestOwnerSendNamedSessionRequiresUniquePublishedLead(t *testing.T) {
	t.Parallel()
	// A named send requires a launcher-backed team as well as a unique lead.
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "session_only_roster")
	recordFixtureTeam(t, f, "worker")
	publishFixtureLaunchRole(t, f, "worker", "lead")
	rolePublished := false
	for _, session := range f.model.Roster {
		for _, agent := range append(session.Agents, session.Quiet...) {
			rolePublished = rolePublished || agent.Session == "source" && agent.Handle == "worker" && agent.Role == "lead"
		}
	}
	if !rolePublished {
		t.Fatalf("named-session role was not published: %+v", f.model.Roster)
	}
	request := strings.Replace(ownerSendBody("A-000000000051", "Close after every seat exits"), `"kind"`, `"session":"source","kind"`, 1)
	response := f.serve(f.request(request))
	var result board.AnswerResult
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || response.Code != 200 || result.ID == "" || result.Recipient != "worker" {
		t.Fatalf("one-lead send = HTTP %d, result %+v, error %v", response.Code, result, err)
	}

	publishFixtureLaunchRole(t, f, "asker", "lead")
	response = f.serve(f.request(strings.Replace(ownerSendBody("A-000000000052", "Do not choose between leads"), `"kind"`, `"session":"source","kind"`, 1)))
	if response.Code != 409 || !strings.Contains(response.Body.String(), "the team is closed or its lead changed") {
		t.Fatalf("two-lead send = HTTP %d: %s", response.Code, response.Body.String())
	}
	raw := f.run("thread", "--root", f.rootDir, "--id", "p2p/user__worker", "--include-body", "--json")
	var entries []thread.Entry
	if err := json.Unmarshal(raw, &entries); err != nil || len(entries) != 1 || entries[0].Body == "Do not choose between leads" {
		t.Fatalf("lead delivery = %+v, %v", entries, err)
	}
}

// agent-message-queue-7p57: full-package load delayed a completed history
// command's pipe copy beyond exec.WaitDelay. This fixture spawns no descendants;
// run its real CLI processes outside the parallel set, preserving the runner bound.
func TestOwnerSendRequiresPublishedLeadThatMatchesLiveTeam(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "session_only_roster")
	recordFixtureTeam(t, f, "worker")
	publishFixtureLaunchRole(t, f, "user", "lead")
	publishFixtureLaunchRole(t, f, "worker", "lead")
	state := refreshFixtureLaunchSnapshot(t, f)
	if _, err := board.SelectView(t.Context(), "team", state, &f.model, true); err != nil {
		t.Fatal(err)
	}
	if got := board.PublishedLeadHandle(f.model, "source"); got != "" {
		t.Fatalf("published lead = %q, want an ambiguous published roster", got)
	}
	// Team excludes the human lead from its binding. Keep the published
	// snapshot, then let worker become the only live lead.
	if !teamSendBinding(&f.model, "source", "worker") {
		t.Fatalf("fixture did not bind the live team to worker: %+v", f.model.TeamPage)
	}
	declareOwnerTestRole(t, f.rootDir, "user", "coder")

	before := len(ownerChildSends(t, f, f.rootDir, "worker"))
	w := f.serve(f.request(ownerSessionSendBody("A-001122334455", "source", "worker", "Do not route around the published lead")))
	if w.Code != 409 || !strings.Contains(w.Body.String(), "recipient is not the unique published lead of this session") {
		t.Fatalf("send = HTTP %d: %s", w.Code, w.Body.String())
	}
	if entries := ownerChildSends(t, f, f.rootDir, "worker"); len(entries) != before {
		t.Fatalf("refusal delivered: before=%d after=%d", before, len(entries))
	}
}

func TestOwnerSendLeadDeclaredOnlyInNamedSession(t *testing.T) {
	t.Parallel()
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "session_only_roster")
	recordFixtureTeam(t, f, "worker")
	publishFixtureLaunchRole(t, f, "worker", "lead")
	base, session := roster.Read(f.store.BaseRoot), roster.Read(f.rootDir)
	if base.Err != nil || slices.Contains(base.Agents, "worker") || session.Err != nil || !slices.Contains(session.Agents, "worker") {
		t.Fatalf("worker must be declared only in the session: base %+v, session %+v", base, session)
	}

	// Review of PR #2056: a named-session lead need not be declared in the base.
	request := strings.Replace(ownerSendBody("A-000000000053", "Close when all seats have exited"), `"kind"`, `"session":"source","kind"`, 1)
	response := f.serve(f.request(request))
	var result board.AnswerResult
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || response.Code != 200 || result.ID == "" || result.Recipient != "worker" {
		t.Fatalf("session-only lead delivery = HTTP %d, result %+v, error %v", response.Code, result, err)
	}
	raw := f.run("thread", "--root", f.rootDir, "--id", "p2p/user__worker", "--include-body", "--json")
	var entries []thread.Entry
	if err := json.Unmarshal(raw, &entries); err != nil || len(entries) != 1 {
		t.Fatalf("session-only delivery = %+v, %v", entries, err)
	}
}
