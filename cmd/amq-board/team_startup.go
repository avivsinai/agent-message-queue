package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	internallaunch "github.com/avivsinai/agent-message-queue/internal/launch"
)

type teamStartupState uint8

const (
	teamSeatStarting teamStartupState = iota
	teamSeatReady
	teamSeatExited
)

type teamStartupReport struct {
	state  teamStartupState
	reason string
}

type teamStartupProbe func(context.Context, board.Env, teamCreatePlan, ownerCommandFunc) teamStartupReport

func teamStartingReport(plan teamCreatePlan, detail string) teamStartupReport {
	return teamStartupReport{state: teamSeatStarting, reason: "Team " + plan.Request.Name + " is starting. " + detail}
}

func teamSeatStartupFailure(plan teamCreatePlan, handle, detail string) teamStartupReport {
	return teamStartupReport{state: teamSeatExited, reason: "Seat " + handle + " " + detail +
		" Replace it with amq launch seat replace --session " + plan.Request.Name + " --handle " + handle + "."}
}

func probeTeamStartup(ctx context.Context, child board.Env, plan teamCreatePlan, execCmd ownerCommandFunc) teamStartupReport {
	identity, err := fsq.SnapshotDeliveryRoot(plan.SessionRoot)
	if err == nil {
		var root *fsq.DeliveryRoot
		root, err = fsq.OpenDeliveryRoot(plan.SessionRoot, identity)
		if err == nil {
			defer func() { _ = root.Close() }()
			return probeTeamStartupRoot(ctx, child, plan, execCmd, root)
		}
	}
	return teamStartingReport(plan, "Its execution records are unavailable.")
}

func probeTeamStartupRoot(ctx context.Context, child board.Env, plan teamCreatePlan, execCmd ownerCommandFunc, root *fsq.DeliveryRoot) teamStartupReport {
	for _, seat := range plan.Fleet.Agents {
		ticket, err := internallaunch.LoadExecutionTicket(root, seat.Handle)
		if errors.Is(err, fs.ErrNotExist) {
			return teamSeatStartupFailure(plan, seat.Handle, "has no launch record.")
		}
		if err != nil {
			return teamStartingReport(plan, "Execution evidence for seat "+seat.Handle+" is unavailable.")
		}
		process, _ := ticket.SeatProcessState()
		if ticket.Reason == "spawn_failed" || process == internallaunch.LeaseStale {
			return teamSeatStartupFailure(plan, seat.Handle, "exited during startup.")
		}
		switch process {
		case internallaunch.LeaseValid:
			// Only a live recorded process can confirm startup below.
		case internallaunch.LeaseMissing:
			return teamStartingReport(plan, "Seat "+seat.Handle+" has no recorded process. Replace it with amq launch seat replace --session "+plan.Request.Name+" --handle "+seat.Handle+".")
		case internallaunch.LeaseUnverified:
			return teamStartingReport(plan, "Seat "+seat.Handle+" has an unverified process state.")
		default:
			return teamStartingReport(plan, "Seat "+seat.Handle+" has an unknown process state.")
		}
		raw, err := execCmd(ctx, child, plan.SessionRoot, []string{"amq", "wake", "check", "--me", seat.Handle, "--root", plan.SessionRoot, "--json", "--json-schema", "2"}, nil)
		if err != nil {
			return teamStartingReport(plan, "Startup evidence for seat "+seat.Handle+" is unavailable.")
		}
		var check struct {
			StartupHold *struct{ Harness string } `json:"startup_hold"`
		}
		if json.Unmarshal(raw, &check) != nil {
			return teamStartingReport(plan, "Startup evidence for seat "+seat.Handle+" is unreadable.")
		}
	}
	return teamStartupReport{state: teamSeatReady}
}

func checkTeamStartup(ctx context.Context, store board.Store, record board.OwnerActionRecord, q board.AnswerRequest,
	plan teamCreatePlan, operations teamCreateOperations, child board.Env) board.AnswerResult {
	probe := operations.startup
	if probe == nil {
		probe = probeTeamStartup
	}
	status := probe(ctx, child, plan, operations.exec)
	if status.state == teamSeatReady {
		plan.Mission.Outcome, plan.Mission.OK, plan.Mission.Reason = "done", true, ""
		if err := teamSaveProgress(store, q, record.State, teamComplete, plan.Mission, plan); err != nil {
			return teamIndeterminate(plan.Mission, store, plan.Request, record.State, "Startup was confirmed but completion could not be saved. Do not resend Mission", err)
		}
		return plan.Mission
	}
	result := plan.Mission
	result.Outcome, result.OK, result.Reason = "starting", false, status.reason
	if result.Reason == "" {
		result.Reason = "Team " + plan.Request.Name + " is starting."
	}
	plan.Mission = result
	if status.state == teamSeatExited {
		result.Outcome = "start_failed"
		plan.Mission = result
		if err := teamSaveProgress(store, q, record.State, teamRefused, result, plan); err != nil {
			return teamIndeterminate(result, store, plan.Request, record.State, "The startup failure could not be saved. Do not resend Mission", err)
		}
		return result
	}
	if record.TeamRequest == nil {
		result.Reason += " Resume with amq team new --action-id " + q.ActionID + "."
	} else {
		result.Reason += " Check again."
	}
	return saveTeamStarting(store, record, q, plan, result)
}

func saveTeamStarting(store board.Store, record board.OwnerActionRecord, q board.AnswerRequest,
	plan teamCreatePlan, result board.AnswerResult) board.AnswerResult {
	plan.Mission = result
	if err := teamSaveProgress(store, q, record.State, teamStarting, result, plan); err != nil {
		return teamIndeterminate(result, store, plan.Request, record.State, "The startup result could not be saved. Do not resend Mission", err)
	}
	return result
}
