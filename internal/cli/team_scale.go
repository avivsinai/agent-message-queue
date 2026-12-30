package cli

import (
	"flag"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/team"
)

func runTeamScale(args []string) error {
	fs := flag.NewFlagSet("team scale", flag.ContinueOnError)
	common := addCommonFlags(fs)
	preview := fs.Bool("plan", false, "Preview without advancing timers")
	apply := fs.Bool("apply", false, "Reconcile dispatch eligibility as owner")
	usage := usageWithFlags(fs, "amq team scale (--plan | --apply) [--json] < snapshot.json", "Read one team observation from stdin. See internal/team/README.md for the snapshot format.")
	if handled, err := parseFlags(fs, args, usage); handled || err != nil {
		return err
	}
	if *preview == *apply || fs.NArg() != 0 {
		return UsageError("team scale requires exactly one of --plan or --apply and no positional arguments")
	}
	if *apply {
		if err := guardTeamRecordOwner(common.Root, common.Me, "amq team scale"); err != nil {
			return err
		}
	}
	in, err := team.ReadScaleInput(os.Stdin)
	if err != nil {
		return UsageError("team scale snapshot: %v", err)
	}
	child, base, err := resolveTeamSession(common, in.Session)
	if err != nil {
		return err
	}
	p, err := team.Scale(base, child, in, *apply)
	if err != nil {
		return ActionRequiredError("team scale: %v", err)
	}
	if common.JSON {
		return writeJSON(os.Stdout, p)
	}
	r := in.Review
	if err := writeStdout("F=max(0,max(2,%d)-%d-%d)=%d interval=%ds/60s cooldown=%ds/300s remaining\nheadroom %v -> %v\n", r.K, r.Q, r.P, p.F, p.Wait, p.Cooldown, in.Headroom, p.Remaining); err != nil {
		return err
	}
	for _, task := range in.Ready {
		if err := writeStdout("%q %s charges=%v\n", task.ID, task.Kind, task.Cost); err != nil {
			return err
		}
	}
	for _, g := range p.Groups {
		if err := writeStdout("(%q,%q,%q,%q) D_g=%d\n", g.Account, g.Provider, g.Model, g.Host, g.Desired); err != nil {
			return err
		}
	}
	for i, d := range p.Seats {
		s := in.Seats[i]
		if err := writeStdout("%s %s %s (%s) account=%q pinned=%t status=%s free=%d tasks=%q healthy=%d/2 dwell=%ds/900s surplus=%ds/900s remaining\n", d.Handle, d.Lifecycle, d.Action, d.Reason, s.Account, s.Pinned, s.Status, s.Free, d.Tasks, d.Confirmations, d.Dwell, d.Idle); err != nil {
			return err
		}
	}
	return nil
}
