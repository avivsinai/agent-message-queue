package cli

import (
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/dispatch"
)

func dispatchNext(args []string, run func([]string) ([]byte, error)) error {
	fs := flag.NewFlagSet("dispatch next", flag.ContinueOnError)
	common := addCommonFlags(fs)
	help := usageWithFlags(fs, "amq dispatch next [--me <seat>] [--json]", "Claim a ready, unassigned Beads item labeled fleet. The project .amqrc must name dispatch.lead.", "Items are ordered by priority, then oldest. Exit 3 means no claimable item.",
		"Open todos and review requests in the default thread open window block a new claim.")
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
		warnDispatchAggressiveness(rc)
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
			r := dispatch.Request{
				Action:          "next",
				Actor:           actor,
				To:              actor,
				PullLead:        lead,
				Root:            threadOpenScanRoot(absPath(auth.deliveryRoot)),
				WIPBaseRoot:     dispatchWIPBaseRoot(auth.deliveryRoot),
				WIPPressureFile: rc.DispatchPressureFile(),
			}
			beads := dispatch.Beads{Run: run, Required: true}
			send := func(threadID string, m dispatch.Message) (string, error) {
				return sendDispatchMessage(auth, step, 0, 0, threadID, m)
			}
			res, err := dispatch.Next(r, auth.deliveryFS, beads, send)
			if common.JSON {
				return errors.Join(err, writeJSON(os.Stdout, res))
			}
			if err != nil && res.Item != "" {
				return fmt.Errorf("%s: %w", sanitizeForTTY(res.Item), err)
			}
			if err != nil {
				return err
			}
			return writeStdout("%s: assigned to %s (request %s); notified %s.\nEnd the PR body with: Bead: %s\n", sanitizeForTTY(res.Item), actor, res.Opener, lead, sanitizeForTTY(res.Item))
		})
	})
}
