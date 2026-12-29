package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type ownerLaunchCloseReport struct {
	Schema     string  `json:"schema"`
	Session    *string `json:"session"`
	Generation *string `json:"generation"`
	DryRun     bool    `json:"dry_run"`
	Outcome    string  `json:"outcome"`
	Binding    string  `json:"binding"`
	ExitCode   int     `json:"exit_code"`
	Reason     string  `json:"reason"`
	Remedy     *string `json:"remedy"`
}

type ownerLaunchRebootReport struct {
	DryRun   bool `json:"dry_run"`
	Sessions []struct {
		Session    string `json:"session"`
		Status     string `json:"status"`
		Reason     string `json:"reason"`
		Generation string `json:"generation"`
	} `json:"sessions"`
}

type ownerLaunchPrepared struct {
	argv    []string
	outcome string
	check   func([]byte, error) (string, error)
}

func ownerLaunchReason(fallback, reason string) string {
	if reason != "" {
		return reason
	}
	return fallback
}

func declaredLaunchBrowserRefusal(session string) string {
	return "session " + session + " is reserved by a declared team; launch into a new session"
}

func ownerLaunchClosePreview(ctx context.Context, runner board.Runner, dir, session string) (ownerLaunchCloseReport, error) {
	var report ownerLaunchCloseReport
	raw, runErr := runner.Run(ctx, dir, []string{"amq", "launch", "close", "--session", session, "--dry-run", "--json"})
	decodeErr := json.Unmarshal(raw, &report)
	if decodeErr != nil || report.Schema != "amq/launch-close/v1" || report.Session == nil || *report.Session != session || !report.DryRun {
		return report, errors.New("close preview is unavailable")
	}
	if report.Outcome == "action_required" && report.ExitCode == exitcode.ExitActionRequired && runErr != nil {
		return report, nil
	}
	if report.ExitCode != 0 || runErr != nil {
		return report, errors.New(ownerLaunchReason("close preview refused the session", report.Reason))
	}
	return report, nil
}

func ownerLaunchRebootPreview(ctx context.Context, runner board.Runner, dir string, q board.AnswerRequest) error {
	raw, runErr := runner.Run(ctx, dir, []string{"amq", "launch", "resume", "--session", q.Session, "--if-generation", q.Generation, "--dry-run", "--json"})
	var report ownerLaunchRebootReport
	if json.Unmarshal(raw, &report) != nil || !report.DryRun || len(report.Sessions) != 1 || report.Sessions[0].Session != q.Session {
		return errors.New("reboot resume preview is unavailable")
	}
	row := report.Sessions[0]
	if row.Status != "eligible" {
		return errors.New(ownerLaunchReason("reboot resume refused the session", row.Reason))
	}
	if runErr != nil {
		return errors.New("reboot resume preview failed")
	}
	if row.Generation != q.Generation {
		return errors.New("launch generation changed")
	}
	return nil
}

func ownerLaunchCheckConversations(ctx context.Context, runner board.Runner, dir, session string) error {
	raw, err := runner.Run(ctx, dir, []string{"amq", "session", "list", "--json"})
	if err != nil {
		return errors.New("saved conversations are unavailable")
	}
	var report struct {
		Sessions []struct {
			Name, Kind    string
			Agents        []string
			Conversations []struct {
				Handle, ID, State, Source string
			} `json:"conversations"`
		} `json:"sessions"`
	}
	if json.Unmarshal(raw, &report) != nil {
		return errors.New("saved conversations are unreadable")
	}
	var found *struct {
		Name, Kind    string
		Agents        []string
		Conversations []struct {
			Handle, ID, State, Source string
		} `json:"conversations"`
	}
	for i := range report.Sessions {
		if report.Sessions[i].Name == session {
			if found != nil {
				return errors.New("session is not unique")
			}
			found = &report.Sessions[i]
		}
	}
	if found == nil || found.Kind != "canonical" {
		return errors.New("session is no longer available")
	}
	ready := map[string]bool{}
	for _, c := range found.Conversations {
		if c.Source == "launch" && c.State == "ready" && c.ID != "" {
			ready[c.Handle] = true
		}
	}
	launchSeats := 0
	for _, handle := range found.Agents {
		if handle == thread.HumanHandle {
			continue
		}
		launchSeats++
		if !ready[handle] {
			return errors.New("every seat needs a saved launch conversation before reopening")
		}
	}
	if launchSeats == 0 {
		return errors.New("the session has no launch seats")
	}
	return nil
}

func prepareOwnerLaunch(ctx context.Context, runner board.Runner, dir string, q board.AnswerRequest) (ownerLaunchPrepared, error) {
	if q.Action == board.ActionCloseSession {
		preview, err := ownerLaunchClosePreview(ctx, runner, dir, q.Session)
		if err != nil {
			return ownerLaunchPrepared{}, err
		}
		switch preview.Outcome {
		case "already_closed":
			return ownerLaunchPrepared{outcome: "already_closed"}, nil
		case "would_close":
			if preview.Generation == nil || *preview.Generation != q.Generation {
				return ownerLaunchPrepared{}, errors.New("launch generation changed")
			}
		default:
			return ownerLaunchPrepared{}, errors.New(ownerLaunchReason("session is not closable", preview.Reason))
		}
		return ownerLaunchPrepared{argv: []string{"amq", "launch", "close", "--session", q.Session, "--if-generation", q.Generation, "--json"}, check: func(raw []byte, runErr error) (string, error) {
			var report ownerLaunchCloseReport
			if runErr != nil || json.Unmarshal(raw, &report) != nil || report.Schema != "amq/launch-close/v1" || report.Session == nil || *report.Session != q.Session || report.DryRun || report.ExitCode != 0 || report.Outcome != "closed" && report.Outcome != "already_closed" {
				return "", errors.New("close did not confirm")
			}
			return report.Outcome, nil
		}}, nil
	}
	if q.Generation != "" {
		if err := ownerLaunchRebootPreview(ctx, runner, dir, q); err != nil {
			return ownerLaunchPrepared{}, err
		}
		return ownerLaunchPrepared{argv: []string{"amq", "launch", "resume", "--session", q.Session, "--if-generation", q.Generation, "--json"}, check: checkOwnerLaunchRebootResult(q)}, nil
	}
	preview, err := ownerLaunchClosePreview(ctx, runner, dir, q.Session)
	if err != nil || preview.Outcome != "already_closed" {
		return ownerLaunchPrepared{}, errors.New("the session is not closed")
	}
	if err := ownerLaunchCheckConversations(ctx, runner, dir, q.Session); err != nil {
		return ownerLaunchPrepared{}, err
	}
	return ownerLaunchPrepared{argv: []string{"amq", "launch", "--session", q.Session, "--resume-only", "--json"}, check: checkOwnerLaunchSessionResumeResult(q)}, nil
}

func checkOwnerLaunchRebootResult(q board.AnswerRequest) func([]byte, error) (string, error) {
	return func(raw []byte, runErr error) (string, error) {
		var report ownerLaunchRebootReport
		if runErr != nil || json.Unmarshal(raw, &report) != nil || report.DryRun || len(report.Sessions) != 1 || report.Sessions[0].Session != q.Session || report.Sessions[0].Status != "started" {
			return "", errors.New("reboot resume did not confirm")
		}
		return "started", nil
	}
}

func checkOwnerLaunchSessionResumeResult(q board.AnswerRequest) func([]byte, error) (string, error) {
	return func(raw []byte, runErr error) (string, error) {
		var report struct {
			Session, Outcome string
			AggregateCode    int `json:"aggregate_code"`
			Agents           []struct {
				Code                    int
				ConversationDisposition string `json:"conversation_disposition"`
			} `json:"agents"`
		}
		if runErr != nil || json.Unmarshal(raw, &report) != nil || report.Session != q.Session || report.Outcome != "created" || report.AggregateCode != 0 || len(report.Agents) == 0 {
			return "", errors.New("launch --resume-only did not confirm saved conversations")
		}
		for _, agent := range report.Agents {
			// A seat declared fresh or disabled starts a new conversation under
			// --resume-only; only the launch knows the declared policy, so these
			// dispositions are accepted with code 0 and every other is refused.
			confirmed := agent.ConversationDisposition == "resumed" || agent.ConversationDisposition == "fresh" || agent.ConversationDisposition == "disabled"
			if agent.Code != 0 || !confirmed {
				return "", errors.New("launch --resume-only did not confirm saved conversations")
			}
		}
		return "started", nil
	}
}

func dispatchOwnerLaunch(ctx context.Context, store board.Store, runner board.Runner, dir string, q board.AnswerRequest) board.AnswerResult {
	result := board.AnswerResult{ActionID: q.ActionID, Recipient: q.Session}
	prepared, err := prepareOwnerLaunch(ctx, runner, dir, q)
	if err != nil {
		result.Reason = err.Error()
		return result
	}
	reserved, found, err := store.ReserveOwnerAction(q, board.OwnerActionPending)
	if errors.Is(err, board.ErrOwnerActionConflict) {
		result.Reason = "action id already names another request"
		return result
	}
	if err != nil {
		result.Reason = "could not reserve the owner action"
		return result
	}
	if found {
		if replay, ok := board.OwnerLaunchReplay(q, reserved); ok {
			return replay
		}
		result.Reason = "launch action is indeterminate; inspect its current state before another attempt"
		result.Indeterminate, result.CheckThread = true, ownerLaunchCheckThread(store.BaseRoot, q.Session)
		return result
	}
	outcome := prepared.outcome
	if outcome == "" {
		runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), answerTimeout)
		defer cancel()
		raw, runErr := runner.Run(runCtx, dir, prepared.argv)
		outcome, err = prepared.check(raw, runErr)
		if err != nil {
			result.Reason = "launch action is indeterminate: " + err.Error()
			result.Indeterminate, result.CheckThread = true, ownerLaunchCheckThread(store.BaseRoot, q.Session)
			return result
		}
	}
	result.ID, result.Outcome = q.ActionID, outcome
	if err := store.CommitOwnerAction(q, board.OwnerActionPending, board.OwnerLaunchDone, result, nil, true); err != nil {
		result.ID = ""
		result.Reason = "launch action committed but its result could not be saved"
		result.Indeterminate, result.CheckThread = true, ownerLaunchCheckThread(store.BaseRoot, q.Session)
	}
	return result
}

func ownerLaunchCheckThread(baseRoot, session string) string {
	action, _ := board.SessionList(baseRoot, session)
	return action.Command
}

func submitOwnerLaunch(ctx context.Context, store board.Store, env board.Env, state board.Snapshot, q board.AnswerRequest, versionMatches func(context.Context) bool) board.AnswerResult {
	result := board.AnswerResult{ActionID: q.ActionID, Recipient: q.Session}
	refuse := func(reason string) board.AnswerResult { result.Reason = reason; return result }
	if notice := ownerAnswerNotice(env); notice != "" {
		return refuse(notice)
	}
	if reason, refused := boardOwnerWriteRefusal(store); refused {
		result := refuse(reason)
		result.MarkOwnerIdentityRefusal()
		return result
	}
	saved, found, lookupErr := store.LookupOwnerAction(q)
	if lookupErr != nil || found {
		if errors.Is(lookupErr, board.ErrOwnerActionConflict) {
			return refuse("action id already names another request")
		}
		if replay, ok := board.OwnerLaunchReplay(q, saved); lookupErr == nil && ok {
			return replay
		}
		result.Reason = "launch action is indeterminate; inspect its current state before another attempt"
		result.Indeterminate, result.CheckThread = true, ownerLaunchCheckThread(store.BaseRoot, q.Session)
		return result
	}
	if reason, refused := boardOwnerWriteRefusalWithEnv(store, env); refused {
		result := refuse(reason)
		result.MarkOwnerIdentityRefusal()
		return result
	}
	if board.OwnerActionInFuture(q.ActionID, env.Now()) {
		return refuse("action id is newer than the board clock; check the clock before retrying")
	}
	if board.OwnerActionExpired(q.ActionID, env.Now()) {
		result.Reason = "action id is older than the retention window; inspect launch state before another attempt"
		result.Indeterminate, result.CheckThread = true, ownerLaunchCheckThread(store.BaseRoot, q.Session)
		return result
	}
	if err := env.Run.(execRunner).amqValidate(ctx); err != nil {
		if !versionMatches(ctx) {
			return refuse(amqChanged)
		}
		return refuse("serve-start AMQ route changed")
	}
	healthy := map[string]bool{}
	for _, r := range state.Input.Results {
		healthy[r.Name] = r.Result.Status == board.StatusOK && !r.Result.ReadFailed
	}
	if !healthy["amq"] || !healthy["amq-history"] {
		return refuse("published AMQ sources are unavailable or degraded")
	}
	cfg, warnings := loadConfig(env.Dir)
	if len(warnings) > 0 {
		return refuse("board configuration could not be read")
	}
	fresh := store.Freshness()
	if err := board.CheckFreshnessAt(state, cfg.Board, env.Now(), fresh); err != nil {
		return refuse("update first: the published view is stale")
	}
	model := state.ProjectFresh(cfg.Board, env.Now(), version, fresh)
	if !slices.Contains(model.Sessions, q.Session) {
		return refuse("session is not in the published project")
	}
	if q.Action != board.ActionCloseSession {
		if err := team.CheckLaunchAllowed(store.BaseRoot, q.Session); err != nil {
			return refuse(declaredLaunchBrowserRefusal(q.Session))
		}
	}
	if !slices.ContainsFunc(model.LaunchSessions, func(session board.SessionInfo) bool { return session.Name == q.Session }) {
		return refuse("session is not a published managed launch")
	}
	root := filepath.Join(store.BaseRoot, q.Session)
	selection := boardSelection{session: q.Session, me: thread.HumanHandle}
	target, pinned, err := resolveBoardSelection(ctx, env, selection)
	if err != nil || target.BaseRootID != store.BaseRootID || target.BaseRoot != store.BaseRoot {
		return refuse("owner mailbox identity changed")
	}
	route, err := readBoardContext(ctx, pinned)
	if err != nil || route.Root != root || route.Session != q.Session || route.Me != thread.HumanHandle {
		return refuse("owner mailbox route changed")
	}
	runner := pinned.Run.(execRunner)
	if reason := ownerDispatchRefusal(ctx, runner, versionMatches); reason != "" {
		return refuse(reason)
	}
	return dispatchOwnerLaunch(ctx, store, runner, env.Dir, q)
}
