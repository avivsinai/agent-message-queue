package board

import (
	"bytes"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/plan"
	"github.com/avivsinai/agent-message-queue/internal/planstore"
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
	Seat     string
	NoSeat   bool
	Verb     string
	Item     string
	Href     string
	External bool
	Reason   string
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
	return buildWorkPlan(m, world, computed, now)
}

func buildWorkPlan(m Model, world plan.World, computed plan.Plan, now time.Time) *workPlan {
	presented := plan.Present(world, computed, now, plan.PresentOptions{
		Freshness:   FreshnessWindow(m.Config),
		AccountName: workPlanAccountProjector(m),
	})
	links := workPlanItemLinks(m)
	p := &workPlan{
		StaleNote:  clean(presented.StaleNote),
		Constraint: clean(presented.Constraint),
		OrderNote:  clean(presented.OrderNote),
		From:       clean(presented.From),
	}
	for _, stage := range presented.Stages {
		p.Stages = append(p.Stages, workPlanStage{
			Name:   clean(stage.Name),
			Open:   stage.Open,
			Detail: clean(stage.Detail),
		})
	}
	for _, move := range presented.Moves {
		link := links[move.ItemID]
		p.Moves = append(p.Moves, workPlanMove{
			Seat:     clean(move.Seat),
			NoSeat:   move.Seat == plan.NoSeatLabel,
			Verb:     clean(string(move.Verb)),
			Item:     clean(move.Item),
			Href:     link.href,
			External: link.external,
			Reason:   clean(move.Reason),
		})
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

// workPlanItemLinks maps plan item IDs (PR "#N" or bead ID) to a GitHub PR URL
// or the card's Work stage anchor.
func workPlanItemLinks(m Model) map[string]workPlanLink {
	links := map[string]workPlanLink{}
	for _, c := range m.FlowCards() {
		stageHref := workPlanStageAnchor(c.Stage)
		var cardPR string
		for _, it := range c.Items {
			if it.Ref.Kind == RefForge {
				if u := forgeItemHTTPSURL(it); u != "" {
					if n := pullNumber(it); n != "" {
						links["#"+n] = workPlanLink{href: u, external: true}
					}
					if cardPR == "" {
						cardPR = u
					}
				} else if n := pullNumber(it); n != "" && stageHref != "" {
					if _, exists := links["#"+n]; !exists {
						links["#"+n] = workPlanLink{href: stageHref}
					}
				}
			}
		}
		for _, it := range c.Items {
			if it.Ref.Kind != RefBead || it.Ref.ID == "" {
				continue
			}
			switch {
			case stageHref != "":
				links[it.Ref.ID] = workPlanLink{href: stageHref}
			case cardPR != "":
				links[it.Ref.ID] = workPlanLink{href: cardPR, external: true}
			}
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
