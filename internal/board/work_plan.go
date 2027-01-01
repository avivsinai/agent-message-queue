package board

import (
	"bytes"
	"fmt"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/plan"
	"github.com/avivsinai/agent-message-queue/internal/planstore"
	"github.com/avivsinai/agent-message-queue/internal/route"
)

// workViewPage combines the Work page's card columns with the stored flow plan
// when one is available for the project.
type workViewPage struct {
	workPage
	Plan *workPlan
}

type workPlan struct {
	StaleNote      string
	Constraint     string
	Stages         []workPlanStage
	OrderNote      string
	Moves          []workPlanMove
	Notices        []string
	Unknown        []string
	UnknownSummary string
	From           string
}

type workPlanStage struct {
	Name   string
	Open   int
	Detail string
}

type workPlanMove struct {
	Seat      string
	NoSeat    bool
	Verb      string
	Item      string
	ItemTitle string
	Href      string
	External  bool
	Reason    string
}

func buildWorkViewPage(m Model, inboxLink bool) workViewPage {
	return workViewPage{
		workPage: buildWorkPage(m, inboxLink),
		Plan:     loadWorkPlan(m, m.GeneratedAt),
	}
}

// loadWorkPlan reads the published planstore record for the board's base root.
// When .amqrc sets dispatch.plan to "off", or when the record is missing,
// foreign, future, or unreadable, it returns nil so rendering never fails.
func loadWorkPlan(m Model, now time.Time) *workPlan {
	if m.BaseRoot == "" {
		return nil
	}
	if rc, err := (route.Walker{}).FindAmqrcForRoot(m.BaseRoot); err == nil {
		if mode, err := rc.DispatchPlan(); err == nil && mode == route.DispatchPlanOff {
			return nil
		}
	}
	if now.IsZero() {
		now = time.Now()
	}
	world, computed, err := planstore.Read(m.BaseRoot, now)
	if err != nil {
		return nil
	}
	return buildWorkPlan(m, world, computed, now)
}

func buildWorkPlan(m Model, world plan.World, computed plan.Plan, now time.Time) *workPlan {
	presented := plan.Present(world, computed, now, plan.PresentOptions{
		Freshness:   FreshnessWindow(m.Config),
		AccountName: workPlanAccountProjector(m),
	})
	var links map[string]workPlanLink
	if m.Generation != 0 && m.Generation == world.Generation {
		links = workPlanItemLinks(m)
	}
	p := &workPlan{
		StaleNote:  clean(presented.StaleNote),
		Constraint: clean(presented.Constraint),
		OrderNote:  clean(presented.OrderNote),
		From:       clean(presented.From),
	}
	for _, stage := range presented.Stages {
		detail := stage.Detail
		// Avoid repeating the taker/ready breakdown already printed in "Now limited by:".
		if strings.HasPrefix(presented.Constraint, stage.Name+". ") {
			if stage.Admission > 0 {
				detail = fmt.Sprintf("up to %d per worker", stage.Admission)
			} else {
				detail = ""
			}
		}
		p.Stages = append(p.Stages, workPlanStage{
			Name:   clean(stage.Name),
			Open:   stage.Open,
			Detail: clean(detail),
		})
	}
	for _, move := range presented.Moves {
		link := links[move.ItemID]
		p.Moves = append(p.Moves, workPlanMove{
			Seat:      clean(move.Seat),
			NoSeat:    move.Seat == plan.NoSeatLabel,
			Verb:      clean(string(move.Verb)),
			Item:      clean(move.Item),
			ItemTitle: clean(move.FullItem),
			Href:      link.href,
			External:  link.external,
			Reason:    clean(move.Reason),
		})
	}
	for _, line := range presented.Notices {
		p.Notices = append(p.Notices, clean(line))
	}
	for _, line := range presented.Unknown {
		p.Unknown = append(p.Unknown, clean(line))
	}
	if len(p.Unknown) > 0 {
		p.UnknownSummary = plan.UnknownSummary(len(p.Unknown))
	}
	return p
}

// workPlanAccountProjector maps raw plan account IDs to the Usage page's
// display name or a path-free public alias, omitting any raw local path.
func workPlanAccountProjector(m Model) func(string) string {
	pageNames := map[string]string{}
	if m.Usage != nil {
		for _, a := range m.Usage.Accounts {
			name := clean(accountPageName(a, m.Usage.Accounts))
			if name == "" || strings.ContainsAny(name, `/\`) {
				continue
			}
			if a.Key != "" {
				pageNames[a.Key] = name
			}
			if len(m.labelKey) == boardLabelKeySize {
				if pub := publicAccountKey(m.labelKey, a.Key); pub != "" {
					pageNames[pub] = name
				}
			}
		}
	}
	return func(accountID string) string {
		if accountID == "" {
			return ""
		}
		if name := pageNames[accountID]; name != "" {
			return name
		}
		if len(m.labelKey) == boardLabelKeySize {
			pub := publicAccountKey(m.labelKey, accountID)
			if name := pageNames[pub]; name != "" {
				return name
			}
			if pub != "" && !strings.ContainsAny(pub, `/\`) {
				return clean(pub)
			}
			return ""
		}
		if filepath.IsAbs(accountID) || strings.ContainsAny(accountID, `/\`) {
			return ""
		}
		return clean(accountID)
	}
}

type workPlanLink struct {
	href     string
	external bool
}

// workPlanItemLinks maps each Flow card's plan item ID (from planItemIDs) to
// its exact open GitHub PR URL or Work stage anchor, omitting any ambiguous
// match and never linking issues or closed items as pull requests.
func workPlanItemLinks(m Model) map[string]workPlanLink {
	cards := planCards(m)
	ids := planItemIDs(cards)

	links := map[string]workPlanLink{}
	ambiguous := map[string]bool{}
	record := func(itemID string, link workPlanLink) {
		if itemID == "" || link.href == "" || ambiguous[itemID] {
			return
		}
		if prev, exists := links[itemID]; exists && prev != link {
			delete(links, itemID)
			ambiguous[itemID] = true
			return
		}
		links[itemID] = link
	}
	for _, c := range cards {
		itemID := ids[c.ID]
		if itemID == "" {
			continue
		}
		var openPRs []Item
		for _, it := range c.Items {
			if it.Ref.Kind == RefForge && ForgeType(it) == ForgePullRequest && it.State != StateDone {
				openPRs = append(openPRs, it)
			}
		}
		sort.Slice(openPRs, func(i, j int) bool { return openPRs[i].Ref.ID < openPRs[j].Ref.ID })
		if len(openPRs) > 0 {
			if u := forgeItemHTTPSURL(openPRs[0]); u != "" {
				record(itemID, workPlanLink{href: u, external: true})
				continue
			}
		}
		if stageHref := workPlanStageAnchor(c.Stage); stageHref != "" {
			record(itemID, workPlanLink{href: stageHref})
		}
	}
	return links
}

func workPlanStageAnchor(stage Stage) string {
	switch stage {
	case StageReady, StageInProgress, StageInReview, StageShipped, StageBlocked, StageBacklog:
		return "#work-" + string(stage)
	default:
		return ""
	}
}

func forgeItemHTTPSURL(it Item) string {
	if rest, ok := strings.CutPrefix(it.Ref.ID, "github.com/"); ok {
		repo, n, ok := strings.Cut(rest, "#")
		if ok && boardcontract.IsRepoSlug(repo) && n != "" && strings.Trim(n, "0123456789") == "" {
			return "https://github.com/" + repo + "/pull/" + n
		}
	}
	for _, e := range it.Evidence {
		if e.URL == "" {
			continue
		}
		if u, err := url.Parse(e.URL); err == nil && u.Scheme == "https" && u.Host != "" {
			return e.URL
		}
	}
	return ""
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
	if p.OrderNote != "" {
		fmt.Fprintf(b, "  %s\n", p.OrderNote)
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
	for _, line := range p.Notices {
		fmt.Fprintf(b, "  %s\n", line)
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
