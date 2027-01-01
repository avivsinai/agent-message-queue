package cli

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/plan"
	"github.com/avivsinai/agent-message-queue/internal/planstore"
	"github.com/avivsinai/agent-message-queue/internal/route"
)

const planSyncCommand = "amq-board sync --watch"

func dispatchPlan(args []string, now time.Time) error {
	fs := flag.NewFlagSet("dispatch plan", flag.ContinueOnError)
	var root string
	registerImplicitRootFlag(fs, &root, "Root directory for the queue")
	why := fs.String("why", "", "Say who takes this item and why, or why it waits")
	asJSON := fs.Bool("json", false, "Emit the stored plan as JSON")
	help := usageWithFlags(fs, "amq dispatch plan [--why <item>] [--json]",
		"Show what limits the project now and the next step of each free seat of this host, with the reason. Read-only advice: it claims and sends nothing.",
		"The background sync of the board ("+planSyncCommand+") writes the plan. A seat whose workers are all busy has no line.",
		"An old plan, using the board's configured liveness window, is shown with its age first. Exit 6 means that there is no usable plan. With --why, exit 3 means that the plan does not know the item.")
	if done, err := parseFlags(fs, args, help); done || err != nil {
		return err
	}
	explain := flagWasVisited(fs, "why")
	if explain && *asJSON {
		return UsageError("--why and --json are mutually exclusive")
	}
	root = resolveRoot(root)
	if err := guardPinnedSourceContext(fs, "dispatch plan", root, false, false, flagWasVisited(fs, "root")); err != nil {
		return err
	}
	baseRoot := baseRootOf(absPath(root))
	mode, rcPath, err := dispatchPlanMode(baseRoot)
	if err != nil {
		return UsageError("%v", err)
	}
	if mode == route.DispatchPlanOff {
		if *asJSON {
			return writeJSON(os.Stdout, map[string]string{"mode": route.DispatchPlanOff})
		}
		source := ".amqrc"
		if rcPath != "" {
			source = rcPath
		}
		return writeStdout("The flow planner is off (dispatch.plan in %s).\n", source)
	}
	world, computed, err := planstore.Read(baseRoot, now)
	if errors.Is(err, planstore.ErrNoPlan) {
		return ActionRequiredError("this project has no plan yet; start the background sync: %s (a project with no board needs amq-board sync --init first)", planSyncCommand)
	}
	if err != nil {
		return ActionRequiredError("the stored plan cannot be used: %w; the next pass of %s writes a new one", err, planSyncCommand)
	}
	if *asJSON {
		return writeJSON(os.Stdout, computed)
	}
	var text string
	if explain {
		moves := plan.Explain(world, *why)
		if len(moves) == 0 {
			return NotFoundError("the plan does not know item %q", *why)
		}
		text = planWhyText(world, moves)
	} else {
		text = planText(world, computed)
	}
	age := max(0, now.Sub(computed.ComputedAt))
	if age > configuredPlanFreshnessWindow(root) {
		text = fmt.Sprintf("This plan is %s old. Check that %s runs.\n\n", planAge(age), planSyncCommand) + text
	}
	return writeStdout("%s\nFrom: snapshot %d, %s old. Advice only.\n", text, computed.Generation, planAge(age))
}

func dispatchPlanMode(baseRoot string) (string, string, error) {
	rc, err := findAmqrcForRoot(baseRoot)
	if err != nil {
		if errors.Is(err, route.ErrAmqrcNotFound) {
			return route.DispatchPlanAdvise, "", nil
		}
		return "", "", err
	}
	mode, err := rc.DispatchPlan()
	if err != nil {
		return "", rc.Path, err
	}
	return mode, rc.Path, nil
}

func configuredPlanFreshnessWindow(root string) time.Duration {
	var userData []byte
	if home, err := amqhome.Dir(); err == nil {
		userData, _ = os.ReadFile(filepath.Join(home, boardcontract.ConfigFileName))
	}
	var projectData []byte
	if path := planProjectConfigPath(root); path != "" {
		projectData, _ = os.ReadFile(path)
	}
	return boardcontract.LivenessWindowFromConfigs(userData, projectData)
}

func planProjectConfigPath(root string) string {
	base := baseRootOf(absPath(root))
	if rc, err := findAmqrcForRoot(base); err == nil && rc.Dir != "" {
		return filepath.Join(rc.Dir, ".amq", boardcontract.ConfigFileName)
	}
	if filepath.Base(base) != defaultCoopRoot {
		return ""
	}
	return filepath.Join(filepath.Dir(base), ".amq", boardcontract.ConfigFileName)
}

func planText(world plan.World, computed plan.Plan) string {
	var out strings.Builder
	fmt.Fprintf(&out, "Now limited by: %s.\nOpen now:", sanitizeForTTY(computed.Constraint))
	for _, stage := range computed.Stages {
		if stage.Open == 0 {
			continue
		}
		fmt.Fprintf(&out, "  %s %d", sanitizeForTTY(stage.Stage.Word()), stage.Open)
		if stage.Available > 0 {
			fmt.Fprintf(&out, " (%s)", stage.Takers())
		}
	}
	out.WriteString("\n\n")
	names, items := planSeatNames(world), planItemNames(world)
	var rows [][]string
	for _, move := range computed.Moves {
		rows = append(rows, []string{names(move.Seat), string(move.Verb), items(move.Item), move.Because.String()})
	}
	out.WriteString(planTable(rows))
	for _, line := range computed.ProjectLines() {
		fmt.Fprintln(&out, sanitizeForTTY(line))
	}
	// One line for each missing input, with everything that it touches.
	type missing struct{ field, effect string }
	var order []missing
	touched := map[missing][]string{}
	for _, unknown := range computed.Unknown {
		key := missing{unknown.Field, unknown.Effect}
		if _, seen := touched[key]; !seen {
			order = append(order, key)
		}
		touched[key] = append(touched[key], strings.TrimSpace(unknown.Item+" "+names(unknown.Seat)))
	}
	for i, key := range order {
		if i == 0 {
			out.WriteString("\nNot known:\n")
		}
		subject := strings.ReplaceAll(key.field, "_", " ")
		who := touched[key]
		switch key.field {
		case "author":
			subject = "who built " + strings.Join(who, ", ")
		case "holder":
			subject = "who holds " + strings.Join(who, ", ")
		default:
			if len(who) > 3 {
				subject += fmt.Sprintf(" of %s and %d more", strings.Join(who[:3], ", "), len(who)-3)
			} else if who[0] != "" {
				subject += " of " + strings.Join(who, ", ")
			}
		}
		fmt.Fprintf(&out, " %s: %s\n", sanitizeForTTY(subject), sanitizeForTTY(key.effect))
	}
	return out.String()
}

// planWhyText prints the moves of one item. The seats that do not get it come last.
func planWhyText(world plan.World, moves []plan.Move) string {
	names, item := planSeatNames(world), planItemNames(world)(moves[0].Item)
	var out strings.Builder
	var rows [][]string
	for _, move := range moves {
		switch {
		case move.Verb != plan.Wait:
			fmt.Fprintf(&out, "%s: %s by %s. %s\n", item, move.Verb, sanitizeForTTY(names(move.Seat)), sanitizeForTTY(move.Because.String()))
		case move.Seat == "":
			fmt.Fprintf(&out, "%s: %s\n", item, sanitizeForTTY(move.Because.String()))
		default:
			rows = append(rows, []string{"not " + names(move.Seat), move.Because.String()})
		}
	}
	if out.Len() == 0 {
		fmt.Fprintf(&out, "%s: waits.\n", item)
	}
	return out.String() + planTable(rows)
}

func planTable(rows [][]string) string {
	var out bytes.Buffer
	table := tabwriter.NewWriter(&out, 0, 0, 2, ' ', 0)
	for _, row := range rows {
		for i := range row {
			row[i] = sanitizeForTTY(row[i])
		}
		_, _ = fmt.Fprintf(table, " %s\n", strings.Join(row, "\t"))
	}
	_ = table.Flush()
	return out.String()
}

// planSeatNames gives the handle of a seat, with its session when the handle
// is not unique, and the whole identity for a seat outside the world.
func planSeatNames(world plan.World) func(string) string {
	seats, handles := map[string]plan.Seat{}, map[string]int{}
	for _, seat := range world.Seats {
		seats[plan.SeatID(seat.Host, seat.Session, seat.Handle)] = seat
		handles[seat.Handle]++
	}
	return func(id string) string {
		seat, known := seats[id]
		switch {
		case !known:
			return id
		case handles[seat.Handle] > 1:
			return seat.Session + "/" + seat.Handle
		}
		return seat.Handle
	}
}

func planItemNames(world plan.World) func(string) string {
	titles := map[string]string{}
	for _, item := range world.Items {
		titles[item.ID] = item.Title
	}
	return func(id string) string {
		title := []rune(sanitizeForTTY(titles[id]))
		if len(title) > 40 {
			title = append(title[:39], '…')
		}
		return strings.TrimSpace(sanitizeForTTY(id) + " " + string(title))
	}
}

func planAge(age time.Duration) string {
	if age < time.Minute {
		return fmt.Sprintf("%.0f s", age.Seconds())
	}
	return plan.Span(age.Hours())
}
