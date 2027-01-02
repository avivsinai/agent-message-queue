package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	internallaunch "github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

type teamRequestAnswerFixture struct {
	teamCreateTestEnv
	q        board.AnswerRequest
	record   board.OwnerActionRecord
	ops      teamCreateOperations
	detailed teamNewDetailedPrepareFunc
}

func newTeamRequestAnswerFixture(t *testing.T) teamRequestAnswerFixture {
	t.Helper()
	return newTeamRequestAnswerFixtureWithPlan(t, "", time.Hour)
}

func newTeamRequestAnswerFixtureWithPlan(t *testing.T, displayedDigest string, lifetime time.Duration, prepareOverride ...func(string) teamNewDetailedPrepareFunc) teamRequestAnswerFixture {
	t.Helper()
	f, repository, request := teamNewPreviewFixture(t)
	f.request = request
	publicRequest, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	f.answer.Payload = string(publicRequest)
	ops := readyTeamRequestOperations(t, f.base, &f.applyCall)
	detailed := fakeTeamNewPrepare(f.project)
	if len(prepareOverride) > 0 {
		detailed = prepareOverride[0](f.project)
	}
	cfg, warnings := loadConfig(f.env.Dir)
	if len(warnings) != 0 {
		t.Fatal(warnings)
	}
	preview, err := previewTeamCreate(t.Context(), f.store, f.env, f.state, cfg, request, repository, f.answer.ActionID, detailed)
	if err != nil {
		t.Fatal(err)
	}
	declarations, err := teamDeclarationBytes(preview.Plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.project, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	for path, data := range declarations {
		if err := os.WriteFile(filepath.Join(f.project, path), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	requester := board.TeamRequester{Handle: "claude", Root: f.base, RootID: f.store.BaseRootID}
	if displayedDigest == "" {
		displayedDigest = preview.PlanDigest
	}
	expires := f.env.Now().Add(lifetime)
	requestNow := f.env.Now()
	if !expires.After(requestNow) {
		requestNow = expires.Add(-time.Hour)
	}
	trust := bindTeamRequestTrust(&preview)
	privatePlan, err := json.Marshal(preview.Plan)
	if err != nil {
		t.Fatal(err)
	}
	record, _, err := f.store.RequestTeamCreate(f.answer, requester, displayedDigest, expires, privatePlan, requestNow, trust)
	if err != nil {
		t.Fatal(err)
	}
	q := f.answer
	q.Payload = ""
	q.Item, q.Option, q.Expect = q.ActionID, board.TeamRequestApprove, displayedDigest
	q.SetSignoffDeadline(f.env.Now().Add(time.Minute))
	return teamRequestAnswerFixture{teamCreateTestEnv: f, q: q, record: record, ops: ops, detailed: detailed}
}

func readyTeamRequestOperations(t *testing.T, base string, applyCall *int) teamCreateOperations {
	t.Helper()
	prepare := func(_ context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, error) {
		if err := request.Validate(); err != nil {
			return launchapi.PrepareResultV1{}, err
		}
		if request.Target.SessionRoot != filepath.Join(base, request.Target.Session) || request.Target.BaseRoot != "" || request.Launcher != "tmux" {
			return launchapi.PrepareResultV1{}, errors.New("wrong authenticated team target")
		}
		return launchapi.PrepareResultV1{ResultVersion: launchapi.ResultVersionV1, SubjectSchema: launchapi.SubjectSchemaV2,
			Outcome: launchapi.PrepareOutcomeReady, SubjectDigest: "sha256:" + strings.Repeat("4", 64),
			Preview: launchapi.PreviewV1{Target: request.Target, Backend: "tmux"}}, nil
	}
	apply := func(_ context.Context, request launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error) {
		*applyCall++
		if err := request.Validate(); err != nil {
			return launchapi.ApplyResultV1{}, err
		}
		var roster []string
		var observations []launchapi.ParticipantObservationV1
		for _, participant := range request.Prepare.Intent.Participants {
			observations = append(observations, launchapi.ParticipantObservationV1{Handle: participant.Handle, Runnable: participant.Runnable})
			if participant.Runnable {
				roster = append(roster, participant.Handle)
			}
		}
		slices.Sort(roster)
		present, err := provisionTeamTestRoster(request.Prepare.Target.SessionRoot, roster)
		if err != nil {
			return launchapi.ApplyResultV1{}, err
		}
		return launchapi.ApplyResultV1{ResultVersion: launchapi.ResultVersionV1, SubjectSchema: launchapi.SubjectSchemaV2,
			SubjectDigest: request.SubjectDigest, Backend: "tmux", Outcome: "applied", Disposition: launchapi.MutationDispositionCommittedV1,
			BindingGeneration: "generation-1", Roster: teamTestRoster(roster, present), Observations: observations}, nil
	}
	return teamCreateOperations{prepare: prepare, apply: apply, confirmedTrust: true, startup: readyTeamStartup}
}

func (f teamRequestAnswerFixture) sign(t *testing.T) board.AnswerRequest {
	t.Helper()
	q := f.q
	digest, err := f.store.TeamRequestSignoffDigest(q, f.store.BaseRootID, f.env.Now())
	if err != nil {
		t.Fatal(err)
	}
	q.SetSignoffProof(digest, "credential-one")
	return q
}

func (f teamRequestAnswerFixture) submit(q board.AnswerRequest) board.AnswerResult {
	return submitTeamRequestAnswer(context.Background(), f.store, f.env, f.state, q, f.detailed, f.ops.apply, f.ops.startup, func(context.Context) bool { return true })
}

func TestTeamRequestApproveCreatesOnceAndNotifiesOnce(t *testing.T) {
	f := newTeamRequestAnswerFixture(t)
	if result, resolved := savedOwnerResultBeforeProof(f.store, f.q); resolved {
		t.Fatalf("pending request preflight resolved early: %+v", result)
	}
	unsigned := f.submit(f.q)
	if !strings.Contains(unsigned.Reason, "requires a passkey") || f.applyCall != 0 {
		t.Fatalf("unsigned result = %+v, applies = %d", unsigned, f.applyCall)
	}
	signed := f.sign(t)
	result := f.submit(signed)
	if !result.OK || result.Outcome != "created" || result.ID != "message-one" || result.Reason != "" {
		t.Fatalf("approval = %+v, applies = %d", result, f.applyCall)
	}
	replay := f.submit(signed)
	if !replay.OK || !replay.Replayed || replay.Outcome != "created" {
		t.Fatalf("replay = %+v, applies = %d", replay, f.applyCall)
	}
	mission, err := os.ReadFile(filepath.Join(f.evidence, "send-count"))
	if err != nil || string(mission) != "1" {
		t.Fatalf("mission count = %q, %v", mission, err)
	}
	notice, err := os.ReadFile(filepath.Join(f.evidence, "notice-count"))
	if err != nil || string(notice) != "1" {
		t.Fatalf("notice count = %q, %v", notice, err)
	}
	if replayed, resolved := savedOwnerResultBeforeProof(f.store, signed); !resolved || !replayed.Replayed || replayed.Outcome != "created" {
		committed, _, _ := f.store.ReadOwnerAction(f.q.ActionID)
		t.Fatalf("preflight replay = %+v, resolved = %t; state=%q terminal=%t result=%+v request=%+v signed option=%q expect=%q", replayed, resolved, committed.State, committed.Terminal, committed.Result, committed.TeamRequest, signed.Option, signed.Expect)
	}
	saved, found, err := f.store.ReadOwnerAction(f.q.ActionID)
	if err != nil || !found || saved.TeamRequest.NoticeID != "notice-one" || !saved.Terminal || saved.State != teamComplete {
		t.Fatalf("saved request = %+v, %t, %v", saved.TeamRequest, found, err)
	}
	stored, err := team.ReadRecord(f.store.BaseRoot, f.request.Name)
	if err != nil || stored.Coordinator != "claude" {
		t.Fatalf("approved request record coordinator = %q, %v; want claude", stored.Coordinator, err)
	}
}

func newSignedResumeApproval(t *testing.T) (teamRequestAnswerFixture, board.AnswerRequest, string) {
	t.Helper()
	currentDigest := "sha256:" + strings.Repeat("d", 64)
	t.Setenv("AMQ_TEST_TEAM_RESUME_DIGEST", currentDigest)
	f := newTeamRequestAnswerFixture(t)
	return f, f.sign(t), currentDigest
}

func resumeApprovalTrustStore(t *testing.T, f teamRequestAnswerFixture) *internallaunch.TrustStore {
	t.Helper()
	stateDir, err := internallaunch.DefaultLaunchStateDir()
	if err != nil {
		t.Fatal(err)
	}
	store, err := internallaunch.OpenSessionTrustStore(stateDir, f.project, "", filepath.Join(f.base, "alpha"))
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func requireResumeTrust(t *testing.T, f teamRequestAnswerFixture, digest string, want bool) {
	t.Helper()
	store := resumeApprovalTrustStore(t, f)
	_, found, err := store.LoadForDigest(digest)
	if err != nil || found != want {
		t.Fatalf("resume trust found = %t, %v; want %t", found, err, want)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(store.Path()), "resume-grant.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ordinary approval wrote a resume grant: %v", err)
	}
}

func TestTeamRequestSignedApprovalTrustsUnchangedResume(t *testing.T) {
	f, signed, currentDigest := newSignedResumeApproval(t)
	result := f.submit(signed)
	if !result.OK || result.Outcome != "created" || result.Reason != "" {
		t.Fatalf("approval = %+v", result)
	}
	requireResumeTrust(t, f, currentDigest, true)
}

func TestTeamRequestSignedApprovalRefusesChangedResumeDeclaration(t *testing.T) {
	t.Setenv("AMQ_TEST_TEAM_RESUME_EDIT", "1")
	f, signed, currentDigest := newSignedResumeApproval(t)
	result := f.submit(signed)
	if !result.OK || result.Outcome != "created" || !strings.Contains(result.Reason, "resume approval not saved:") {
		t.Fatalf("approval = %+v", result)
	}
	requireResumeTrust(t, f, currentDigest, false)
}

func TestTeamRequestResumeTrustWaitsForCheckAgain(t *testing.T) {
	f, signed, currentDigest := newSignedResumeApproval(t)
	f.ops.startup = func(context.Context, board.Env, teamCreatePlan, ownerCommandFunc) teamStartupReport {
		return teamStartupReport{state: teamSeatStarting, reason: "still starting"}
	}
	result := f.submit(signed)
	if result.OK || result.Outcome != "starting" {
		t.Fatalf("starting approval = %+v", result)
	}
	requireResumeTrust(t, f, currentDigest, false)

	f.ops.startup = readyTeamStartup
	f.q.Option = board.TeamRequestCheckAgain
	result = f.submit(f.sign(t))
	if !result.OK || result.Outcome != "created" || result.Reason != "" {
		t.Fatalf("check again = %+v", result)
	}
	requireResumeTrust(t, f, currentDigest, true)
}

func TestTeamRequestLaunchPreparedCheckAgainResumesSameRequest(t *testing.T) {
	f := newTeamRequestAnswerFixture(t)
	plan, err := decodeTeamCreatePlan(f.record.Payload, f.request, f.store)
	if err != nil {
		t.Fatal(err)
	}
	plan, _, err = createTeamSession(context.Background(), f.store, f.env, plan, f.ops)
	if err != nil {
		t.Fatal(err)
	}
	plan.SubjectDigest = "sha256:" + strings.Repeat("4", 64)
	payload, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.CommitOwnerAction(f.answer, board.OwnerActionPending, teamLaunchPrepared, board.AnswerResult{Indeterminate: true}, payload, false); err != nil {
		t.Fatal(err)
	}
	applyCalls := 0
	apply := f.ops.apply
	f.ops.apply = func(ctx context.Context, request launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error) {
		applyCalls++
		return apply(ctx, request)
	}
	f.q.Option = board.TeamRequestCheckAgain
	signed := f.sign(t)
	result := f.submit(signed)
	if !result.OK || result.Outcome != "created" || result.Indeterminate || applyCalls != 1 {
		t.Fatalf("check again = %+v, applies = %d", result, applyCalls)
	}
	replay := f.submit(signed)
	if !replay.OK || !replay.Replayed || replay.Outcome != "created" || applyCalls != 1 {
		t.Fatalf("check again replay = %+v, applies = %d", replay, applyCalls)
	}
}

func TestTeamRequestLaunchPreparedDriftStaysRecoverable(t *testing.T) {
	f := newTeamRequestAnswerFixture(t)
	plan, err := decodeTeamCreatePlan(f.record.Payload, f.request, f.store)
	if err != nil {
		t.Fatal(err)
	}
	plan, _, err = createTeamSession(context.Background(), f.store, f.env, plan, f.ops)
	if err != nil {
		t.Fatal(err)
	}
	plan.SubjectDigest = "sha256:" + strings.Repeat("4", 64)
	payload, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.CommitOwnerAction(f.answer, board.OwnerActionPending, teamLaunchPrepared, board.AnswerResult{Indeterminate: true}, payload, false); err != nil {
		t.Fatal(err)
	}
	prepare := f.detailed
	f.detailed = func(ctx context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launchapi.PrepareDetails, error) {
		prepared, detailed, err := prepare(ctx, request)
		prepared.PlanDigest = "sha256:" + strings.Repeat("f", 64)
		return prepared, detailed, err
	}
	f.q.Option = board.TeamRequestCheckAgain
	result := f.submit(f.sign(t))
	if result.OK || !result.Indeterminate || result.Outcome != "changed" || f.applyCall != 0 {
		t.Fatalf("recovery drift = %+v, applies = %d", result, f.applyCall)
	}
	saved, found, err := f.store.ReadOwnerAction(f.q.ActionID)
	if err != nil || !found || saved.Terminal || saved.State != teamLaunchPrepared {
		t.Fatalf("recovery drift terminalized the launch: %+v, %t, %v", saved, found, err)
	}
}

func TestTeamRequestCreationRefusesNonTrustActions(t *testing.T) {
	f := newTeamRequestAnswerFixture(t)
	t.Setenv("AM_ME", "claude")
	t.Setenv("AM_ROOT", f.base)
	t.Setenv("AM_ROOT_ID", f.store.BaseRootID)
	t.Setenv("AM_SESSION", "")
	preview := teamNewPreview{ActionID: f.answer.ActionID, Request: f.request, PlanDigest: "sha256:" + strings.Repeat("b", 64), Prepared: launchapi.PrepareResultV1{Outcome: launchapi.PrepareOutcomeActionRequired,
		RequiredActions: []launchapi.RequiredActionV1{{Kind: launchapi.RequiredActionStaleConversation, ReasonCode: "stale_conversation"}}}}
	if _, _, err := requestTeamNew(f.store, preview, f.env.Now()); err == nil || !strings.Contains(err.Error(), string(launchapi.RequiredActionStaleConversation)) {
		t.Fatalf("non-trust request error = %v", err)
	}
}

func TestTeamRequestPasskeyConfirmsTrustOnlyLaunchActions(t *testing.T) {
	trust := launchapi.RequiredActionV1{
		ActionID:         "sha256:" + strings.Repeat("1", 64),
		Kind:             launchapi.RequiredActionTrustConfirmation,
		ReasonCode:       "trust_confirmation_required",
		AllowedDecisions: []launchapi.DecisionChoiceV1{launchapi.DecisionTrustExactSubject, launchapi.DecisionDeny},
	}
	f := newTeamRequestAnswerFixtureWithPlan(t, "", time.Hour, func(project string) teamNewDetailedPrepareFunc {
		prepare := fakeTeamNewPrepare(project)
		return func(ctx context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launchapi.PrepareDetails, error) {
			prepared, detailed, err := prepare(ctx, request)
			if err == nil {
				prepared.Outcome = launchapi.PrepareOutcomeActionRequired
				prepared.RequiredActions = []launchapi.RequiredActionV1{trust}
			}
			return prepared, detailed, err
		}
	})
	applyCalls := 0
	apply := f.ops.apply
	f.ops.apply = func(ctx context.Context, request launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error) {
		applyCalls++
		return apply(ctx, request)
	}
	result := f.submit(f.sign(t))
	if !result.OK || result.Outcome != "created" || len(result.Choices) != 0 || applyCalls != 1 {
		t.Fatalf("trust-only approval = %+v, applies = %d", result, applyCalls)
	}
	saved, found, err := f.store.ReadOwnerAction(f.q.ActionID)
	if err != nil || !found || saved.State != teamComplete {
		t.Fatalf("saved trust-only request = %+v, %t, %v", saved, found, err)
	}
	plan, err := decodeTeamCreatePlan(saved.Payload, f.request, f.store)
	if err != nil || len(plan.Decisions) != 1 || plan.Decisions[0].ActionID != trust.ActionID || plan.Decisions[0].Choice != launchapi.DecisionTrustExactSubject {
		t.Fatalf("trust decision = %+v, %v", plan.Decisions, err)
	}
}

func TestTeamRequestTrustAppearingAfterRequestIsChanged(t *testing.T) {
	f := newTeamRequestAnswerFixture(t)
	prepare := f.detailed
	f.detailed = func(ctx context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launchapi.PrepareDetails, error) {
		prepared, detailed, err := prepare(ctx, request)
		if err == nil {
			prepared.Outcome = launchapi.PrepareOutcomeActionRequired
			prepared.RequiredActions = []launchapi.RequiredActionV1{{ActionID: "sha256:" + strings.Repeat("1", 64), Kind: launchapi.RequiredActionTrustConfirmation,
				ReasonCode: "trust_confirmation_required", AllowedDecisions: []launchapi.DecisionChoiceV1{launchapi.DecisionTrustExactSubject, launchapi.DecisionDeny}}}
		}
		return prepared, detailed, err
	}
	result := f.submit(f.sign(t))
	if !result.OK || result.Outcome != "changed" || result.Indeterminate || f.applyCall != 0 {
		t.Fatalf("new trust approval = %+v, applies = %d", result, f.applyCall)
	}
	saved, found, err := f.store.ReadOwnerAction(f.q.ActionID)
	if err != nil || !found || !saved.Terminal || saved.Result.Outcome != "changed" {
		t.Fatalf("new trust saved state = %+v, %t, %v", saved, found, err)
	}
}

func TestTeamRequestNonTrustChoicesAreChanged(t *testing.T) {
	f := newTeamRequestAnswerFixture(t)
	prepare := f.detailed
	f.detailed = func(ctx context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launchapi.PrepareDetails, error) {
		prepared, detailed, err := prepare(ctx, request)
		if err == nil {
			prepared.Outcome = launchapi.PrepareOutcomeActionRequired
			prepared.RequiredActions = []launchapi.RequiredActionV1{
				{ActionID: "sha256:" + strings.Repeat("1", 64), Kind: launchapi.RequiredActionTrustConfirmation,
					AllowedDecisions: []launchapi.DecisionChoiceV1{launchapi.DecisionTrustExactSubject, launchapi.DecisionDeny}},
				{ActionID: "sha256:" + strings.Repeat("2", 64), Kind: launchapi.RequiredActionStaleConversation,
					AllowedDecisions: []launchapi.DecisionChoiceV1{launchapi.DecisionFreshOnce, launchapi.DecisionAbort}},
			}
		}
		return prepared, detailed, err
	}
	result := f.submit(f.sign(t))
	if !result.OK || result.Indeterminate || result.Outcome != "changed" || len(result.Choices) != 0 ||
		!strings.Contains(result.Reason, string(launchapi.RequiredActionStaleConversation)) || f.applyCall != 0 {
		t.Fatalf("non-trust approval = %+v", result)
	}
	saved, found, err := f.store.ReadOwnerAction(f.q.ActionID)
	if err != nil || !found || !saved.Terminal || saved.State != teamRefused || saved.Result.Outcome != "changed" {
		t.Fatalf("non-trust saved state = %+v, %t, %v", saved, found, err)
	}
}

func TestTeamRequestRefusedOutcomesAreTerminal(t *testing.T) {
	t.Run("declined", func(t *testing.T) {
		f := newTeamRequestAnswerFixture(t)
		f.q.Option = board.TeamRequestDecline
		signed := f.sign(t)
		result := f.submit(signed)
		if !result.OK || result.Outcome != "declined" || result.ID != "notice-one" || f.applyCall != 0 {
			t.Fatalf("decline = %+v, applies = %d", result, f.applyCall)
		}
		replay := f.submit(signed)
		if !replay.Replayed || replay.Outcome != "declined" || replay.ID != "notice-one" {
			t.Fatalf("decline replay = %+v", replay)
		}
		body, err := os.ReadFile(filepath.Join(f.evidence, "notice-body-1"))
		if err != nil || !strings.Contains(string(body), f.answer.ActionID) || !strings.Contains(string(body), f.request.Name) {
			t.Fatalf("decline notice body = %q, %v", body, err)
		}
	})
	t.Run("expired", func(t *testing.T) {
		f := newTeamRequestAnswerFixtureWithPlan(t, "", -time.Hour)
		result := f.submit(f.sign(t))
		if !result.OK || result.Outcome != "expired" || f.applyCall != 0 {
			t.Fatalf("expiry = %+v, applies = %d", result, f.applyCall)
		}
	})
	t.Run("changed", func(t *testing.T) {
		f := newTeamRequestAnswerFixtureWithPlan(t, "sha256:"+strings.Repeat("b", 64), time.Hour)
		signed := f.sign(t)
		result := f.submit(signed)
		if !result.OK || result.Outcome != "changed" || f.applyCall != 0 {
			t.Fatalf("changed approval = %+v, applies = %d", result, f.applyCall)
		}
		replay := f.submit(signed)
		if !replay.Replayed || replay.Outcome != "changed" {
			t.Fatalf("changed replay = %+v", replay)
		}
	})
}

func TestTeamRequestConcurrentReplayNotifiesOnce(t *testing.T) {
	f := newTeamRequestAnswerFixture(t)
	result := board.AnswerResult{ActionID: f.q.ActionID, Outcome: "created", OK: true}
	if err := f.store.CommitOwnerAction(f.answer, board.OwnerActionPending, teamComplete, result, f.record.Payload, true); err != nil {
		t.Fatal(err)
	}
	record, found, err := f.store.ReadOwnerAction(f.q.ActionID)
	if err != nil || !found {
		t.Fatalf("terminal request = %t, %v", found, err)
	}
	const workers = 4
	start := make(chan struct{})
	results := make(chan board.AnswerResult, workers)
	var group sync.WaitGroup
	group.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer group.Done()
			<-start
			results <- replayTeamRequestResult(context.Background(), f.store, f.env, record, f.q, f.record.TeamRequest.Request)
		}()
	}
	close(start)
	group.Wait()
	close(results)
	for result := range results {
		if !result.OK || !result.Replayed || result.Outcome != "created" || result.ID != "notice-one" || result.Reason != "" {
			t.Fatalf("concurrent replay = %+v", result)
		}
	}
	notice, err := os.ReadFile(filepath.Join(f.evidence, "notice-count"))
	if err != nil || string(notice) != "1" {
		t.Fatalf("notice count = %q, %v", notice, err)
	}
}
