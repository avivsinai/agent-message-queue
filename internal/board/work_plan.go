package board

import (
	"bytes"
	"fmt"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/plan"
	"github.com/avivsinai/agent-message-queue/internal/planstore"
)

const workPlanSyncCommand = "amq-board sync --watch"

// workViewPage combines the Work page's card columns with the stored flow plan
// when one is available for the project.
type workViewPage struct {
	workPage
	Plan *workPlan
}

type workPlan struct {
	StaleNote  string
	Constraint string
	Stages     []workPlanStage
	Moves      []workPlanMove
	Unknown    []string
	From       string
}

type workPlanStage struct {
	Name   string
	Open   int
	Detail string
}

type workPlanMove struct {
	Seat   string
	Verb   string
	Item   string
	Reason string
}

func buildWorkViewPage(m Model, inboxLink bool) workViewPage {
	return workViewPage{
		workPage: buildWorkPage(m, inboxLink),
		Plan:     loadWorkPlan(m, m.GeneratedAt),
	}
}

// loadWorkPlan reads the published planstore record for the board's base root.
// Missing, foreign, future, or unreadable records return nil so page and text
// rendering never fail.
func loadWorkPlan(m Model, now time.Time) *workPlan {
	if m.BaseRoot == "" {
		return nil
	}
	if now.IsZero() {
		now = time.Now()
	}
	world, computed, err := planstore.Read(m.BaseRoot, now)
	if err != nil {
		return nil
	}
	return buildWorkPlan(world, computed, now, FreshnessWindow(m.Config))
}

func buildWorkPlan(world plan.World, computed plan.Plan, now time.Time, freshness time.Duration) *workPlan {
	p := &workPlan{
		Constraint: clean(computed.Constraint),
	}
	for _, stage := range computed.Stages {
		if stage.Open == 0 {
			continue
		}
		p.Stages = append(p.Stages, workPlanStage{
			Name:   clean(stage.Stage.Word()),
			Open:   stage.Open,
			Detail: clean(workPlanStageDetail(stage)),
		})
	}
	seatName, itemName := workPlanSeatNames(world), workPlanItemNames(world)
	for _, move := range computed.Moves {
		p.Moves = append(p.Moves, workPlanMove{
			Seat:   clean(seatName(move.Seat)),
			Verb:   clean(string(move.Verb)),
			Item:   clean(itemName(move.Item)),
			Reason: clean(move.Because.String()),
		})
	}
	p.Unknown = workPlanUnknowns(computed.Unknown, seatName)
	if !computed.ComputedAt.IsZero() {
		planAge := max(0, now.Sub(computed.ComputedAt))
		ageWords := workPlanAge(planAge)
		if freshness > 0 && planAge > freshness {
			p.StaleNote = fmt.Sprintf("This plan is %s old. Check that %s runs.", ageWords, workPlanSyncCommand)
		}
		p.From = fmt.Sprintf("From: snapshot %d, %s old. Advice only.", computed.Generation, ageWords)
	} else {
		p.From = fmt.Sprintf("From: snapshot %d. Advice only.", computed.Generation)
	}
	return p
}

func workPlanStageDetail(stage plan.StagePlan) string {
	var parts []string
	if stage.Admission > 0 {
		parts = append(parts, fmt.Sprintf("up to %d per worker", stage.Admission))
	}
	if stage.Available > 0 || (stage.Stage == plan.Building && (stage.Blocked != 0 || stage.Backlog != 0)) {
		parts = append(parts, stage.Takers())
	}
	return strings.Join(parts, "; ")
}

func workPlanSeatNames(world plan.World) func(string) string {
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

func workPlanItemNames(world plan.World) func(string) string {
	titles := map[string]string{}
	for _, item := range world.Items {
		titles[item.ID] = item.Title
	}
	return func(id string) string {
		if id == "" {
			return ""
		}
		title := []rune(clean(titles[id]))
		if len(title) > 40 {
			title = append(title[:39], '…')
		}
		return strings.TrimSpace(clean(id) + " " + string(title))
	}
}

func workPlanUnknowns(unknowns []plan.Unknown, seatName func(string) string) []string {
	type missing struct{ field, effect string }
	var order []missing
	seen := map[missing]bool{}
	touched := map[missing][]string{}
	for _, u := range unknowns {
		key := missing{u.Field, u.Effect}
		if !seen[key] {
			seen[key] = true
			order = append(order, key)
		}
		if target := strings.TrimSpace(u.Item + " " + seatName(u.Seat)); target != "" {
			touched[key] = append(touched[key], target)
		}
	}
	out := make([]string, 0, len(order))
	for _, key := range order {
		subject := strings.ReplaceAll(key.field, "_", " ")
		who := touched[key]
		switch key.field {
		case "author":
			if len(who) > 0 {
				subject = "who built " + strings.Join(who, ", ")
			}
		case "holder":
			if len(who) > 0 {
				subject = "who holds " + strings.Join(who, ", ")
			}
		default:
			if len(who) > 3 {
				subject += fmt.Sprintf(" of %s and %d more", strings.Join(who[:3], ", "), len(who)-3)
			} else if len(who) > 0 {
				subject += " of " + strings.Join(who, ", ")
			}
		}
		out = append(out, clean(subject)+": "+clean(key.effect))
	}
	return out
}

func workPlanAge(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%.0f s", max(0, d.Seconds()))
	}
	return plan.Span(d.Hours())
}

func writeWorkPlan(b *strings.Builder, p *workPlan) {
	if p == nil {
		return
	}
	if p.StaleNote != "" {
		fmt.Fprintf(b, "  %s\n", p.StaleNote)
	}
	fmt.Fprintf(b, "  Now limited by: %s.\n", p.Constraint)
	if len(p.Stages) > 0 {
		parts := make([]string, 0, len(p.Stages))
		for _, stage := range p.Stages {
			token := fmt.Sprintf("%s %d", stage.Name, stage.Open)
			if stage.Detail != "" {
				token += " (" + stage.Detail + ")"
			}
			parts = append(parts, token)
		}
		fmt.Fprintf(b, "  Open now: %s\n", strings.Join(parts, "  "))
	}
	if len(p.Moves) > 0 {
		var buf bytes.Buffer
		table := tabwriter.NewWriter(&buf, 0, 0, 2, ' ', 0)
		for _, move := range p.Moves {
			_, _ = fmt.Fprintf(table, "    %s\t%s\t%s\t%s\n", move.Seat, move.Verb, move.Item, move.Reason)
		}
		_ = table.Flush()
		b.WriteString(buf.String())
	}
	if len(p.Unknown) > 0 {
		b.WriteString("  Not known:\n")
		for _, line := range p.Unknown {
			fmt.Fprintf(b, "    %s\n", line)
		}
	}
	if p.From != "" {
		fmt.Fprintf(b, "  %s\n", p.From)
	}
}
