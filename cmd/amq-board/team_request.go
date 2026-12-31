package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/route"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// teamRequesterFromEnv authenticates the coordinator's existing session pins.
// A request carries routing evidence only; it is never owner approval.
func teamRequesterFromEnv(store board.Store) (board.TeamRequester, error) {
	requester := board.TeamRequester{Handle: os.Getenv(sessionpin.EnvMe), Session: os.Getenv(sessionpin.EnvSession),
		Root: os.Getenv(sessionpin.EnvRoot), RootID: os.Getenv(sessionpin.EnvRootID)}
	handle, err := route.NormalizeHandle(requester.Handle)
	if err != nil || handle != requester.Handle || handle == thread.HumanHandle {
		return board.TeamRequester{}, exitcode.ContextMismatchError("team requests require a canonical, non-owner AM_ME pin")
	}
	walker := route.Walker{}
	requester.Root = walker.ResolveRoot(requester.Root)
	base := walker.ResolveRoot(store.BaseRoot)
	inBase := walker.SameTreeIdentity(requester.Root, base)
	inSession := walker.SameTreeIdentity(filepath.Dir(requester.Root), base)
	if !inBase && !inSession || inBase && requester.Session != "" || inSession && requester.Session != filepath.Base(requester.Root) {
		return board.TeamRequester{}, exitcode.ContextMismatchError("team requester AM_ROOT and AM_SESSION do not name this board's base or direct child session")
	}
	live, err := fsq.StableTreeIdentity(requester.Root)
	if err != nil || !fsq.SamePersistedTreeIdentity(requester.RootID, live) {
		return board.TeamRequester{}, exitcode.ContextMismatchError("team requester AM_ROOT_ID does not match AM_ROOT")
	}
	return requester, nil
}

func requestTeamNew(store board.Store, preview teamNewPreview, now time.Time) (board.OwnerActionRecord, bool, error) {
	requester, err := teamRequesterFromEnv(store)
	if err != nil {
		return board.OwnerActionRecord{}, false, err
	}
	requestPayload, err := json.Marshal(preview.Request)
	if err != nil {
		return board.OwnerActionRecord{}, false, err
	}
	planPayload, err := json.Marshal(preview.Plan)
	if err != nil {
		return board.OwnerActionRecord{}, false, err
	}
	q := board.AnswerRequest{Action: board.ActionTeamCreate, ActionID: preview.ActionID, Payload: string(requestPayload)}
	record, created, err := store.RequestTeamCreate(q, requester, preview.PlanDigest, now.Add(thread.DefaultObligationMaxAge), planPayload, now)
	if err != nil {
		return board.OwnerActionRecord{}, false, fmt.Errorf("team request was not saved: %w", err)
	}
	return record, created, nil
}

func withdrawTeamNew(store board.Store, actionID string, now time.Time, stdout io.Writer) error {
	requester, err := teamRequesterFromEnv(store)
	if err != nil {
		return err
	}
	record, changed, err := store.WithdrawTeamRequest(actionID, requester, now)
	if err != nil {
		return exitcode.ActionRequiredError("team request was not withdrawn: %v", err)
	}
	state := "withdrawn"
	if !changed {
		state = "already withdrawn"
	}
	_, err = fmt.Fprintf(stdout, "Team request %s %s. No team was created.\n", record.ActionID, state)
	return err
}
