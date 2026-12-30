package cli

import (
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/dispatch"
)

func dispatchNext(args []string, run, medianRun func([]string) ([]byte, error)) error {
	fs := flag.NewFlagSet("dispatch next", flag.ContinueOnError)
	common := addCommonFlags(fs)
	help := usageWithFlags(fs, "amq dispatch next [--me <seat>] [--json]", "Claim a ready, unassigned Beads item labeled fleet. The project .amqrc must name dispatch.lead.", "Items are ordered by priority, then oldest. Exit 3 means no claimable item. Epics are not offered. JSON includes priority and estimated_minutes when available; missing and outlier estimates warn without blocking. The optional median read is capped at 2 seconds.",
		"An assigned Beads item in progress blocks a claim unless it is an epic or has an open blocker.",
		"Other open todos and review requests in the default thread open window block a new claim.",
		"With dispatch.wip_profile in .amqrc, a seat can hold more than one task and a full review queue holds new claims. See docs/wip-limits.md.")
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
			wip, err := loadDispatchWIP(rc, auth)
			if err != nil {
				return err
			}
			r := dispatch.Request{Action: "next", Actor: actor, To: actor, PullLead: lead, Root: threadOpenScanRoot(absPath(auth.deliveryRoot)), WIP: wip}
			beads := dispatch.Beads{Run: run, Required: true}
			send := func(threadID string, m dispatch.Message) (string, error) {
				return sendDispatchMessage(auth, step, 0, 0, threadID, m)
			}
			res, err := dispatch.Next(r, auth.deliveryFS, beads, send)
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
