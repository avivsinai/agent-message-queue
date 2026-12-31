package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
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

func newTeamRequestAnswerFixtureWithPlan(t *testing.T, displayedDigest string, lifetime time.Duration) teamRequestAnswerFixture {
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
	cfg, warnings := loadConfig(f.env.Dir)
	if len(warnings) != 0 {
		t.Fatal(warnings)
	}
	preview, err := previewTeamCreate(t.Context(), f.store, f.env, f.state, cfg, request, repository, f.answer.ActionID, detailed)
	if err != nil {
		t.Fatal(err)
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
	privatePlan, err := json.Marshal(preview.Plan)
	if err != nil {
		t.Fatal(err)
	}
	record, _, err := f.store.RequestTeamCreate(f.answer, requester, displayedDigest, expires, privatePlan, requestNow)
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
	return teamCreateOperations{prepare: prepare, apply: apply, confirmedTrust: true}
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
	return submitTeamRequestAnswer(context.Background(), f.store, f.env, f.state, q, f.detailed, f.ops.apply, func(context.Context) bool { return true })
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
}

func TestTeamRequestRefusedOutcomesAreTerminal(t *testing.T) {
	t.Run("declined", func(t *testing.T) {
		f := newTeamRequestAnswerFixture(t)
		f.q.Option = board.TeamRequestDecline
		signed := f.sign(t)
		result := f.submit(signed)
		if !result.OK || result.Outcome != "declined" || f.applyCall != 0 {
			t.Fatalf("decline = %+v, applies = %d", result, f.applyCall)
		}
		replay := f.submit(signed)
		if !replay.Replayed || replay.Outcome != "declined" {
			t.Fatalf("decline replay = %+v", replay)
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
