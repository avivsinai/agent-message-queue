package cli

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/dispatch"
	"github.com/avivsinai/agent-message-queue/internal/plan"
	"github.com/avivsinai/agent-message-queue/internal/planstore"
	"github.com/avivsinai/agent-message-queue/internal/route"
)

func followForNext(baseRoot, session, actor string, now time.Time, freshness time.Duration) *dispatch.FollowRequest {
	follow := &dispatch.FollowRequest{}
	world, computed, err := planstore.Read(baseRoot, now)
	if err != nil {
		if errors.Is(err, planstore.ErrNoPlan) {
			follow.Fallback = "no stored plan; using ordinary dispatch order"
		} else {
			follow.Fallback = "stored plan is unreadable or belongs to another project; using ordinary dispatch order"
		}
		return follow
	}
	if age := now.Sub(computed.ComputedAt); age > freshness {
		follow.Fallback = fmt.Sprintf("stored plan is %s old; using ordinary dispatch order", plan.Age(age))
		return follow
	}
	follow.World = world
	follow.BudgetFresh = true
	seatID := plan.SeatID(world.Host, session, actor)
	for i := range computed.Moves {
		if computed.Moves[i].Seat == seatID {
			move := computed.Moves[i]
			follow.Move = &move
			return follow
		}
	}
	follow.Fallback = "plan has no move for this seat; using ordinary dispatch order"
	return follow
}

func writeDispatchNextPlan(res dispatch.Result) error {
	if res.PlanFallback != "" {
		if err := writeStdout("Plan fallback: %s\n", sanitizeForTTY(res.PlanFallback)); err != nil {
			return err
		}
	}
	for _, unknown := range res.PlanBudgetUnknown {
		if err := writeStdout("Plan budget: %s\n", sanitizeForTTY(unknown)); err != nil {
			return err
		}
	}
	if res.PlanMove != nil {
		move := strings.TrimSpace(string(res.PlanMove.Verb) + " " + res.PlanMove.Item)
		reason := res.PlanMove.Because.String()
		if reason == "" {
			reason = "published move"
		}
		return writeStdout("Plan: %s: %s\n", sanitizeForTTY(move), sanitizeForTTY(reason))
	}
	return nil
}

func dispatchNext(args []string, run, medianRun func([]string) ([]byte, error)) error {
	fs := flag.NewFlagSet("dispatch next", flag.ContinueOnError)
	common := addCommonFlags(fs)
	help := usageWithFlags(fs, "amq dispatch next [--me <seat>] [--json]", "Claim a ready, unassigned Beads item labeled fleet. The project .amqrc must name dispatch.lead.", "Items are ordered by priority, then oldest unless dispatch.plan is follow and a fresh plan names this seat's Build move. A planned wait exits 6 with its reason; a missing, stale, foreign, or no-move plan falls back with one explanatory line. Exit 3 means no claimable item. Epics are not offered. JSON includes priority and estimated_minutes when available; missing and outlier estimates warn without blocking. The optional median read is capped at 2 seconds.",
		"An assigned Beads item in progress blocks a claim unless it is an epic or has an open blocker.",
		"Other open todos and review requests in the default thread open window block a new claim.")
	if done, err := parseFlags(fs, args, help); done || err != nil {
		return err
	}
	if err := requireMe(common.Me); err != nil {
		return err
	}
	actor, err := normalizeHandle(common.Me)
	if err != nil {
		return UsageError("--me: %v", err)
	}
	if pinned := defaultMe(); pinned != "" && pinned != actor {
		return ContextMismatchError("dispatch actor does not match AM_ME")
	}
	step := []string{"--me", actor, "--strict"}
	if common.rootExplicit() {
		step = append(step, "--root", common.Root)
	}
	// Authorize the seat and resolve the queue before reading its project config.
	return runSendStep(append(append([]string{}, step...), "--to", actor, "--allow-self"), nil, func(auth outgoingMessage) error {
		rc, err := findAmqrcForRoot(auth.deliveryRoot)
		if err != nil && !errors.Is(err, errAmqrcNotFound) {
			return err
		}
		lead, err := rc.DispatchLead()
		if err != nil {
			return err
		}
		if err := checkAssignmentProjectConfig(rc); err != nil {
			return err
		}
		if lead == actor {
			return ActionRequiredError("dispatch.lead must differ from the pulling seat")
		}
		// Check the lead's registration before making a tracker claim.
		return runAdmittedSendStep(append(append([]string{}, step...), "--to", lead), nil, &auth, func(_ outgoingMessage) error {
			r := dispatch.Request{Action: "next", Actor: actor, To: actor, PullLead: lead, Root: threadOpenScanRoot(absPath(auth.deliveryRoot)), BaseRoot: baseRootOf(absPath(auth.deliveryRoot))}
			mode, err := rc.DispatchPlan()
			if err != nil {
				return err
			}
			if mode == route.DispatchPlanFollow {
				r.Follow = followForNext(r.BaseRoot, r.Root.Session, actor, time.Now(), configuredPlanFreshnessWindow(absPath(auth.deliveryRoot)))
			}
			beads := dispatch.Beads{Run: run, Required: true}
			send := func(threadID string, m dispatch.Message) (string, error) {
				return sendDispatchMessage(auth, step, 0, 0, threadID, m)
			}
			res, err := dispatch.Next(r, auth.deliveryFS, beads, send)
			if !common.JSON {
				if planErr := writeDispatchNextPlan(res); planErr != nil {
					return planErr
				}
			}
			if common.JSON {
				if err != nil {
					return errors.Join(err, writeJSON(os.Stdout, res))
				}
				if err := writeJSON(os.Stdout, res); err != nil {
					return err
				}
				return writeDispatchSizeWarning("next", medianRun, res)
			}
			if err != nil && res.Item != "" {
				return fmt.Errorf("%s: %w", sanitizeForTTY(res.Item), err)
			}
			if err != nil {
				return err
			}
			if err := writeStdout("%s: assigned to %s (request %s); notified %s.\nEnd the PR body with: Bead: %s\n", sanitizeForTTY(res.Item), actor, res.Opener, lead, sanitizeForTTY(res.Item)); err != nil {
				return err
			}
			return writeDispatchSizeWarning("next", medianRun, res)
		})
	})
}
