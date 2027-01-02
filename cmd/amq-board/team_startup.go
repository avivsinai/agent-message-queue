package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	internallaunch "github.com/avivsinai/agent-message-queue/internal/launch"
)

type teamStartupState uint8

const (
	teamSeatStarting teamStartupState = iota
	teamSeatReady
	teamSeatTrustWait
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
			StartupHold *struct{ Harness, Kind string } `json:"startup_hold"`
		}
		if json.Unmarshal(raw, &check) != nil {
			return teamStartingReport(plan, "Startup evidence for seat "+seat.Handle+" is unreadable.")
		}
		// An empty-kind Claude Startup marker exists only while folder trust
		// is pending. Codex holds release at its first typed prompt.
		if check.StartupHold != nil && check.StartupHold.Harness == internallaunch.ClaudeProvider && check.StartupHold.Kind == "" {
			return teamStartupReport{state: teamSeatTrustWait,
				reason: "Claude seat " + seat.Handle + " waits at its folder trust prompt. Answer that prompt in the seat's terminal."}
		}
	}
	return teamStartupReport{state: teamSeatReady}
}

const teamResumeTrustWarningPrefix = "The team runs. Its next resume asks for approval once at the computer. Cause: "

func teamResumeTrustWarning(ctx context.Context, child board.Env, plan teamCreatePlan, operations teamCreateOperations) string {
	if !operations.approvedResume {
		return ""
	}
	if err := validateTeamDeclarationOnDisk(plan); err != nil {
		return teamResumeTrustWarningPrefix + err.Error()
	}
	expected, err := teamDeclarationBytes(plan)
	if err != nil {
		return teamResumeTrustWarningPrefix + err.Error()
	}
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(expected[".amq/launch.json"]))
	dryRunCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	err = internallaunch.SaveApprovedResumeTrust(dryRunCtx, plan.Repository.ProjectRoot, plan.SessionRoot, plan.Request.Name, digest,
		func() error { return validateTeamDeclarationOnDisk(plan) },
		func(ctx context.Context, dir string, argv []string) ([]byte, error) {
			return operations.exec(ctx, child, dir, argv, nil)
		})
	if err != nil {
		return teamResumeTrustWarningPrefix + err.Error()
	}
	return ""
}

func checkTeamStartup(ctx context.Context, store board.Store, env board.Env, record board.OwnerActionRecord, q board.AnswerRequest,
	plan teamCreatePlan, operations teamCreateOperations, child board.Env) board.AnswerResult {
	probe := operations.startup
	if probe == nil {
		probe = probeTeamStartup
	}
	status := probe(ctx, child, plan, operations.exec)
	if status.state == teamSeatReady {
		plan.Mission.Outcome, plan.Mission.OK, plan.Mission.Reason = "done", true, teamResumeTrustWarning(ctx, child, plan, operations)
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
	} else if status.state != teamSeatTrustWait {
		result.Reason += " Check again."
	}
	return saveTeamStarting(ctx, store, env, record, q, plan, result, status.state == teamSeatTrustWait)
}

func saveTeamStarting(ctx context.Context, store board.Store, env board.Env, record board.OwnerActionRecord, q board.AnswerRequest,
	plan teamCreatePlan, result board.AnswerResult, notifyTrust bool) board.AnswerResult {
	plan.Mission = result
	if err := teamSaveProgress(store, q, record.State, teamStarting, result, plan); err != nil {
		return teamIndeterminate(result, store, plan.Request, record.State, "The startup result could not be saved. Do not resend Mission", err)
	}
	if !notifyTrust || record.TeamRequest == nil {
		return result
	}
	latest, found, err := store.ReadOwnerAction(q.ActionID)
	if err != nil || !found {
		log.Printf("amq-board: team request %q startup notice state unreadable: %v", q.ActionID, err)
		result.Reason += " Requester notice was not confirmed."
		return result
	}
	if err := deliverTeamRequestStartupNotice(ctx, store, env, latest, result.Reason); err != nil {
		log.Printf("amq-board: team request %q startup notice unconfirmed: %v", q.ActionID, err)
		result.Reason += " Requester notice was not confirmed."
	}
	return result
}
