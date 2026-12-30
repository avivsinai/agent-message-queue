package board

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// radarPR carries the already-synced forge facts. This layer never calls
// GitHub, never reads prose for an approval, and never merges or tags work.
type radarPR struct {
	repo                               string
	number                             int
	head                               string
	headBranch, baseBranch             string
	mergeState, mergeSHA               string
	defaultBranch                      string
	forkHead                           bool
	decision                           string
	mergeable                          string
	draft                              bool
	checks                             string
	checksTruncated                    bool
	failureName                        string
	failureURL                         string
	title                              string
	url                                string
	owner                              Owner
	builder                            Owner
	createdAt                          time.Time
	closed                             bool
	mergedAt                           time.Time
	release                            string
	releaseAt                          time.Time
	headReview, previousReview, author string
	previousReviewURL                  string
	reviewRequests                     int
	submittedReviews                   int
	reviewsComplete                    bool
	linkedWork                         bool
	verdicts                           []ReviewVerdict
	sharedLoginReviews                 map[string]string
}

func (pr radarPR) terminal() bool {
	return pr.closed || !pr.mergedAt.IsZero()
}

// radarPRs uses both columns and unjoined forge cards. Related tokens name an
// exact task reference obtained while mapping the PR, not a substring in its
// prose. The map keys used here already passed the forge reference validator.
func radarPRs(m Model) []radarPR {
	groups := [][]Card{m.Forge, m.Historical}
	for _, col := range m.Columns {
		groups = append(groups, col.Cards)
	}
	var out []radarPR
	seen := map[string]int{}
	for _, cards := range groups {
		for _, c := range cards {
			if c.Historical && !c.current {
				continue
			}
			linkedWork := slices.ContainsFunc(c.Items, func(it Item) bool { return it.Source == "beads" || it.Source == "operator" })
			builder := radarBuilder(c)
			// A branch-name join may have assigned work without a bead
			// item on this card. Resolve that before projecting readiness.
			linkedWork = linkedWork || builder.Handle != ""
			for _, it := range c.Items {
				if it.Source != "github" || ForgeType(it) != ForgePullRequest {
					continue
				}
				pr, ok := radarFromItem(it)
				if !ok {
					continue
				}
				pr.title = c.Title
				pr.linkedWork = linkedWork
				pr.builder = builder
				pr.verdicts = append([]ReviewVerdict(nil), c.ReviewVerdicts...)
				key := fmt.Sprintf("%s#%d", pr.repo, pr.number)
				if at, ok := seen[key]; ok {
					// Terminal forge state is authoritative over a retained open
					// card, regardless of projection order.
					if pr.terminal() && !out[at].terminal() {
						linkedWork := out[at].linkedWork || pr.linkedWork
						builder := out[at].builder
						if builder.Handle == "" {
							builder = pr.builder
						}
						verdicts := append(out[at].verdicts, pr.verdicts...)
						out[at] = pr
						out[at].linkedWork = linkedWork
						out[at].builder = builder
						out[at].verdicts = verdicts
						continue
					}
					out[at].linkedWork = out[at].linkedWork || pr.linkedWork
					// The joined card, not its free-standing forge duplicate,
					// carries the bead's assigned builder.
					if out[at].builder.Handle == "" {
						out[at].builder = pr.builder
					}
					if len(pr.verdicts) > 0 {
						out[at].verdicts = append(out[at].verdicts, pr.verdicts...)
					}
					continue
				}
				seen[key] = len(out)
				out = append(out, pr)
			}
		}
	}
	return out
}

// radarBuilder reads the joined tracker/card ownership, not a forge login.
// Several agent owners leave repair routing with the configured lead.
func radarBuilder(c Card) Owner {
	var found *Owner
	for _, owner := range c.Owners {
		if owner.Kind != OwnerAgent {
			continue
		}
		if found != nil && *found != owner {
			return Owner{}
		}
		candidate := owner
		found = &candidate
	}
	if found != nil {
		return *found
	}
	for _, it := range c.Items {
		if it.Source == "beads" && it.Owner.Kind == OwnerAgent {
			return it.Owner
		}
	}
	return Owner{}
}

func radarFromItem(it Item) (radarPR, bool) {
	repo, number, ok := strings.Cut(it.Ref.ID, "#")
	if !ok {
		return radarPR{}, false
	}
	n, err := strconv.Atoi(number)
	if err != nil {
		return radarPR{}, false
	}
	pr := radarPR{repo: strings.TrimPrefix(repo, "github.com/"), number: n, owner: it.Owner, closed: it.State == StateDone}
	for _, e := range it.Evidence {
		switch e.Field {
		case "type":
			pr.url = e.URL
		case "reviewDecision":
			pr.decision = e.Value
		case "mergeable":
			pr.mergeable = e.Value
		case "isDraft":
			pr.draft = e.Value == "true"
		case "checks":
			pr.checks = e.Value
		case "head_checks_truncated":
			pr.checksTruncated = e.Value == "true"
		case "headRefOid":
			pr.head = e.Value
		case "headRefName":
			pr.headBranch = e.Value
		case "baseRefName":
			pr.baseBranch = e.Value
		case "mergeStateStatus":
			pr.mergeState = e.Value
		case "merge_sha":
			pr.mergeSHA = e.Value
		case "defaultBranch":
			pr.defaultBranch = e.Value
		case "fork_head":
			pr.forkHead = e.Value == "true"
		case "ci_failed_name":
			pr.failureName = e.Value
		case "ci_failed_url":
			pr.failureURL = e.URL
		case "createdAt":
			pr.createdAt, _ = time.Parse(time.RFC3339, e.Value)
		case "mergedAt":
			pr.mergedAt, _ = time.Parse(time.RFC3339, e.Value)
		case "latest_release":
			tag, published, _ := strings.Cut(e.Value, "@")
			pr.release = tag
			pr.releaseAt, _ = time.Parse(time.RFC3339, published)
		case "headReview":
			pr.headReview = e.Value
		case "previousReviewCommit":
			pr.previousReview = e.Value
			pr.previousReviewURL = e.URL
		case "author":
			pr.author = e.Text
		case "reviewRequests":
			pr.reviewRequests, _ = strconv.Atoi(e.Value)
		case "submittedReviews":
			pr.submittedReviews, _ = strconv.Atoi(e.Value)
		case "reviewsComplete":
			pr.reviewsComplete = e.Value == "true"
		case "sharedLoginReview":
			if pr.sharedLoginReviews == nil {
				pr.sharedLoginReviews = map[string]string{}
			}
			pr.sharedLoginReviews[strings.ToLower(e.Text)] = e.Value
		}
	}
	if pr.mergedAt.IsZero() && it.Reason.Field == "mergedAt" && !it.Reason.Since.IsZero() {
		pr.mergedAt = it.Reason.Since
	}
	return pr, true
}

// UnreleasedSummary counts known merges newer than the repository's latest release.
type UnreleasedSummary struct {
	Repo      string    `json:"repo"`
	Count     int       `json:"count"`
	Oldest    time.Time `json:"oldest_merged_at"`
	Release   string    `json:"release"`
	ReleaseAt time.Time `json:"release_at"`
}

func (u UnreleasedSummary) description(now time.Time) string {
	return fmt.Sprintf("%s since %s · oldest merge %s ago", pluralize(u.Count, "merged PR"), u.Release, age(now.Sub(u.Oldest)))
}

func unreleasedSummaries(m Model) []UnreleasedSummary {
	type acc struct {
		count     int
		oldest    time.Time
		release   string
		releaseAt time.Time
	}
	byRepo := map[string]acc{}
	for _, pr := range radarPRs(m) {
		if pr.mergedAt.IsZero() || pr.releaseAt.IsZero() || !pr.mergedAt.After(pr.releaseAt) {
			continue
		}
		r := byRepo[pr.repo]
		r.count++
		r.release, r.releaseAt = pr.release, pr.releaseAt
		if r.oldest.IsZero() || pr.mergedAt.Before(r.oldest) {
			r.oldest = pr.mergedAt
		}
		byRepo[pr.repo] = r
	}
	out := make([]UnreleasedSummary, 0, len(byRepo))
	for repo, r := range byRepo {
		out = append(out, UnreleasedSummary{Repo: repo, Count: r.count, Oldest: r.oldest, Release: r.release, ReleaseAt: r.releaseAt})
	}
	slices.SortFunc(out, func(a, b UnreleasedSummary) int { return cmp.Compare(a.Repo, b.Repo) })
	return out
}

// attachOpenReviews records who still owes a review, independently of forge approval.
// A handoff names its PR directly. A task attachment alone identifies a PR
// only when the card has exactly one open pull request.
func (s Snapshot) attachOpenReviews(m *Model) {
	live := map[Participant]bool{}
	for _, seat := range m.Stations {
		if seat.Wake.Live {
			live[Participant{Session: seat.Session, Handle: seat.Handle}] = true
		}
	}
	byPR := map[string]bool{}
	allByPR := map[string]bool{}
	byMessage := map[string]bool{}
	allByMessage := map[string]bool{}
	for _, ask := range m.openWork {
		if ask.Kind != "review_request" || s.ActionCancelled[ask.Key] {
			continue
		}
		msg := s.messageEnvelope(ask.Key)
		if msg.ContextError != "" {
			continue
		}
		if ref, explicit := parseHandoffPullRequestRef(msg.Context); explicit {
			if ref != "" {
				allByPR[ref] = true
				if live[ask.Owner] {
					byPR[ref] = true
				}
			}
		} else {
			allByMessage[ask.Key] = true
			if live[ask.Owner] {
				byMessage[ask.Key] = true
			}
		}
	}
	if len(allByPR)+len(byPR)+len(byMessage)+len(allByMessage) == 0 {
		return
	}
	m.requestedPRs = map[string]bool{}
	m.openReviewPRs = allByPR
	attach := func(cards []Card) {
		for i := range cards {
			c := &cards[i]
			if !c.current || len(c.Items) == 0 {
				continue
			}
			var refs []string
			for _, it := range c.Items {
				if it.Source == "github" && it.State != StateDone && ForgeType(it) == ForgePullRequest {
					refs = append(refs, it.Ref.ID)
				}
			}
			attached := len(refs) == 1 && slices.ContainsFunc(c.Attachments, func(a Attachment) bool {
				return !a.Cancelled && byMessage[a.Message.Key]
			})
			openAttached := len(refs) == 1 && slices.ContainsFunc(c.Attachments, func(a Attachment) bool {
				return !a.Cancelled && allByMessage[a.Message.Key]
			})
			for _, ref := range refs {
				if allByPR[ref] || openAttached {
					m.openReviewPRs[ref] = true
				}
				if byPR[ref] || attached {
					m.requestedPRs[ref] = true
					c.Facts = append(c.Facts, "Review requested (AMQ) for "+strings.TrimPrefix(ref, "github.com/"))
				}
			}
		}
	}
	for i := range m.Columns {
		attach(m.Columns[i].Cards)
	}
	attach(m.Historical)
}

func withdrawnDispatchPR(ob *thread.Obligation) string {
	if ob == nil || ob.Opener == nil || ob.ClosedBy == nil || ob.Opener.Kind != format.KindTodo || ob.ClosedBy.Kind != format.KindDecision ||
		ob.Opener.FromProject != "" || ob.Opener.ReplyProject != "" || ob.Opener.ContextError != "" ||
		ob.ClosedBy.FromProject != "" || ob.ClosedBy.ReplyProject != "" || ob.ClosedBy.ContextError != "" {
		return ""
	}
	item, ok, err := format.ParseTaskRef(ob.Opener.Context)
	if err != nil || !ok || ob.Opener.Thread != format.DispatchThreadID(item) || ob.ClosedBy.Thread != ob.Opener.Thread {
		return ""
	}
	if ob.ClosedBy.From == ob.Owner.Handle && ob.Owner.Handle != ob.Requester.Handle && ob.ClosedBy.From != reservedHuman ||
		!slices.Contains(ob.ClosedBy.Labels, "withdrawn") && !slices.Contains(ob.ClosedBy.Labels, thread.SettledThrough) {
		return ""
	}
	outcome, _ := ob.ClosedBy.Context[format.DispatchFinish].(string)
	if outcome != "withdrawn" && outcome != "wontfix" {
		return ""
	}
	ref, _ := ob.ClosedBy.Context[boardcontract.DispatchPullRequest].(string)
	repo, number, found := strings.Cut(ref, "#")
	n, err := strconv.Atoi(number)
	parts := strings.Split(repo, "/")
	if !found || err != nil || n <= 0 || len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return ""
	}
	return strings.ToLower(fmt.Sprintf("%s#%d", repo, n))
}

func radarProblems(m Model, cfg Config, now time.Time) []Problem {
	var out []Problem
	prs := radarPRs(m)
	for _, pr := range prs {
		if pr.terminal() || pr.draft || pr.head == "" {
			continue
		}
		id := fmt.Sprintf("%s#%d", pr.repo, pr.number)
		key := id + "@" + pr.head
		route := cfg.ReviewRoutes[pr.repo]
		old := !pr.createdAt.IsZero() && now.Sub(pr.createdAt) > time.Hour
		amqRev := amqPRReviewFor(m, pr)
		out = append(out, reviewRoundProblems(id, pr, m.reviewedPRs[strings.ToLower("github.com/"+id)].rounds)...)
		// Attribution is display evidence unless a distinct builder seat is
		// known: an unresolved builder (unjoined card or several agent
		// owners) must never let a same-login review clear review.
		sharedLoginReview := false
		for seat, commit := range pr.sharedLoginReviews {
			if !format.CommitIDsEqual(commit, pr.head) || pr.builder.Handle == "" || pr.builder.Handle == seat {
				continue
			}
			sharedLoginReview = true
		}
		fleetReview := pr.linkedWork && m.requestedPRs["github.com/"+id]
		openReview := m.openReviewPRs["github.com/"+id]
		initial := old && pr.submittedReviews == 0 && pr.reviewsComplete && pr.reviewRequests == 0 && !openReview && !fleetReview && !amqRev.reviewedHead && amqRev.priorHead == nil && !sharedLoginReview
		unreviewedSuppressed := m.withdrawnPRs[strings.ToLower(id)]
		switch {
		case !unreviewedSuppressed && route != "" && !pr.linkedWork && pr.owner.Kind == OwnerContributor && pr.reviewRequests == 0 &&
			pr.headReview != "reviewed" && !amqRev.reviewedHead && !sharedLoginReview && (old || pr.previousReview != ""):
			problem := Problem{Kind: ProblemPRUnreviewed, CardID: key,
				Text: fmt.Sprintf("Lead: check review routing for %s at %s (%s): %s", id, pr.head, route, pr.url)}
			if pr.headReview == "unreviewed" && pr.author != "" && strings.EqualFold(pr.url, fmt.Sprintf("https://github.com/%s/pull/%d", pr.repo, pr.number)) && reviewCommitID.MatchString(pr.head) && (old || reviewCommitID.MatchString(pr.previousReview)) {
				problem.review = &pr
				problem.Text = fmt.Sprintf("Review required for %s at %s; designated reviewer %s: %s", id, pr.head, route, pr.url)
			}
			out = append(out, problem)
		case !unreviewedSuppressed && amqRev.priorHead != nil && !amqRev.reviewedHead && !openReview && !fleetReview && pr.reviewRequests == 0 && pr.submittedReviews == 0 && pr.reviewsComplete && !sharedLoginReview:
			out = append(out, Problem{Kind: ProblemPRUnreviewed, CardID: key, Handle: amqRev.priorSeat.Handle, Session: amqRev.priorSeat.Session,
				Text: fmt.Sprintf("PR #%d on %s has moved to head %.10s after your earlier AMQ review. Re-review the current head: %s", pr.number, pr.repo, pr.head, pr.url)})
		case !unreviewedSuppressed && initial:
			out = append(out, Problem{Kind: ProblemPRUnreviewed, CardID: key,
				Text: fmt.Sprintf("PR #%d on %s by %s has waited %s with no reviews. Lead: find a reviewer: %s", pr.number, pr.repo, personWords(pr.owner), age(now.Sub(pr.createdAt)), pr.url)})
		}
		if pr.baseBranch != "" && pr.baseBranch != pr.defaultBranch && (pr.builder.Kind == OwnerAgent && pr.builder.Handle != "" || pr.owner.Kind == OwnerContributor || pr.linkedWork && pr.builder.Handle != "") {
			for _, base := range prs {
				if base.repo == pr.repo && !base.forkHead && base.headBranch != "" && base.headBranch != base.baseBranch && base.headBranch == pr.baseBranch && !base.mergedAt.IsZero() && base.mergeSHA != "" {
					into := base.baseBranch
					if into == "" {
						into = "the repository default branch"
					}
					text := fmt.Sprintf("PR #%d on %s has merged base PR #%d (merge SHA %s). Mergeable: %s; merge state: %s. Next: merge %s into the branch, resolve any conflicts, run focused tests, push, and re-request review at the new head: %s", pr.number, pr.repo, base.number, base.mergeSHA, pr.mergeable, pr.mergeState, into, pr.url)
					if pr.builder.Kind == OwnerAgent && pr.builder.Handle != "" {
						text = fmt.Sprintf("Your PR #%d on %s has merged base PR #%d (merge SHA %s). Mergeable: %s; merge state: %s. Next: merge %s into your branch, resolve any conflicts, run focused tests, push, and re-request review at the new head: %s", pr.number, pr.repo, base.number, base.mergeSHA, pr.mergeable, pr.mergeState, into, pr.url)
					}
					out = append(out, Problem{Kind: ProblemStackBaseMerged, CardID: fmt.Sprintf("stack-base-merge:%s@%s:%s", id, base.mergeSHA, pr.head),
						Handle: pr.builder.Handle, Session: pr.builder.Session, Text: text})
				}
			}
		}
		switch {
		case pr.checks == "FAILURE" || pr.checks == "ERROR":
			work := "PR"
			if pr.linkedWork {
				work = "Your linked PR"
			}
			failure := pr.failureName
			if failure == "" {
				failure = "GitHub checks"
			}
			url := pr.failureURL
			if url == "" {
				url = pr.url
			}
			out = append(out, Problem{Kind: ProblemPRCIFailed, CardID: key, Handle: pr.builder.Handle, Session: pr.builder.Session,
				Text: fmt.Sprintf("%s #%d on %s has red CI on its pushed head (%.10s): %s: %s", work, pr.number, pr.repo, pr.head, failure, url)})
		case !pr.linkedWork:
			// Green merge readiness requires linked work. External red
			// stays with the lead, but needs no invented bead authority.
		case pr.checks == "SUCCESS" && !pr.checksTruncated && pr.mergeable == "MERGEABLE":
			if amqRev.changesRequested() {
				// Changes requested or hold over AMQ means the PR is waiting on
				// the builder, not on the lead for approval.
			} else if pr.decision == "APPROVED" || amqRev.goApproved() {
				approval := "GitHub-approved"
				if pr.decision != "APPROVED" {
					approval = "AMQ-approved"
				}
				out = append(out, Problem{Kind: ProblemPRReadyToMerge, CardID: key,
					Text: fmt.Sprintf("PR #%d on %s is green and %s on %.10s. Exact-head reviewer: follow the project's merge authority: %s", pr.number, pr.repo, approval, pr.head, pr.url)})
			} else {
				out = append(out, Problem{Kind: ProblemPRGreenNeedsApproval, CardID: key,
					Text: fmt.Sprintf("PR #%d on %s is green but %s on %.10s. Exact-head reviewer: assess approval before the authorized merger acts: %s", pr.number, pr.repo, approvalWords(pr.decision), pr.head, pr.url)})
			}
		}
	}
	out = append(out, radarUnblockedCards(m)...)
	return out
}

func reviewRoundProblems(id string, pr radarPR, observations []amqReviewRound) []Problem {
	byLineage := map[string][]amqReviewRound{}
	for _, observation := range observations {
		if observation.namespace == "" || observation.thread == "" {
			continue
		}
		key := observation.namespace + "\x00" + observation.thread
		byLineage[key] = append(byLineage[key], observation)
	}
	var out []Problem
	for _, lineage := range byLineage {
		latest, rounds, alert := latestReviewRound(lineage)
		if !alert {
			continue
		}
		out = append(out, Problem{
			Kind: ProblemPRReviewRounds, Session: latest.namespace, Request: latest.thread,
			CardID: "github.com/" + id, Rounds: rounds,
			Text: fmt.Sprintf("Lead: rule or choose a fresh reviewer for %s after %d changes-requested rounds on one review thread: %s", id, rounds, pr.url),
		})
	}
	slices.SortFunc(out, func(a, b Problem) int {
		return cmp.Or(cmp.Compare(a.Session, b.Session), cmp.Compare(a.Request, b.Request))
	})
	return out
}

func radarUnblockedCards(m Model) []Problem {
	status := map[Ref]Item{}
	all := [][]Card{m.Forge, m.Historical}
	for _, col := range m.Columns {
		all = append(all, col.Cards)
	}
	for _, cards := range all {
		for _, c := range cards {
			for _, item := range c.Items {
				if item.Ref.Kind == RefBead {
					status[item.Ref] = item
				}
			}
		}
	}
	var out []Problem
	emittedCards := map[string]bool{}
	for _, cards := range all {
		for _, c := range cards {
			if seen := emittedCards[c.ID]; seen {
				continue
			}
			if !c.current || c.Historical || !nowStagesIncludes(c.Stage) {
				continue
			}
			owner := radarBuilder(c)
			relations := []Relation{}
			for _, item := range c.Items {
				if item.Ref.Kind == RefBead && item.State != StateDone {
					relations = append(relations, item.Relations...)
				}
			}
			blockers := []string{}
			hasBlocker, complete := false, len(relations) > 0
			last, lastAt := "", time.Time{}
			for _, rel := range relations {
				if rel.Basis != "blocks" || rel.To.Kind != RefBead {
					continue
				}
				hasBlocker = true
				blockers = append(blockers, rel.To.ID)
				dep, known := status[rel.To]
				if !known || dep.State != StateDone {
					complete = false
					continue
				}
				at := dep.Reason.Since
				for _, e := range dep.Evidence {
					if e.Field == "closed_at" && !e.At.IsZero() {
						at = e.At
					}
				}
				if at.After(lastAt) || at.Equal(lastAt) && rel.To.ID > last {
					last, lastAt = rel.To.ID, at
				}
			}
			if !complete || !hasBlocker || owner.Kind != OwnerAgent || owner.Handle == "" || last == "" {
				continue
			}
			slices.Sort(blockers)
			text := fmt.Sprintf("unblocked: %s closed. Your card %s (%s) has all blockers closed.", last, c.ID, c.Title)
			if c.Stage == StageReady {
				text += " Next: take the ready work and follow its acceptance criteria."
			} else {
				text += " Continue from its current stage."
			}
			emittedCards[c.ID] = true
			if len(blockers) > 1 {
				text += " Closed dependencies: " + strings.Join(blockers, ", ") + "."
			}
			out = append(out, Problem{Kind: ProblemCardUnblocked, CardID: "unblocked:" + c.ID + ":" + strings.Join(blockers, ","),
				Handle: owner.Handle, Session: owner.Session, Text: text})
		}
	}
	return out
}

func nowStagesIncludes(stage Stage) bool {
	_, included := nowStages[stage]
	return included
}

// unreleasedCardID is the Shipped card that carries a repository's
// unreleased summary.
func unreleasedCardID(repo string) string { return "release:" + repo }

// addRadarFlowCards publishes the unreleased summary in Shipped.
func addRadarFlowCards(m *Model, now time.Time) {
	m.Unreleased = unreleasedSummaries(*m)
	for _, r := range m.Unreleased {
		c := Card{ID: unreleasedCardID(r.Repo), Column: ColumnHistorical,
			Title: "Unreleased merges on " + r.Repo, Summary: r.description(now),
			Stage: StageShipped, StageSince: r.Oldest, OpenedAt: r.Oldest}
		m.Forge = append(m.Forge, c)
		for i := range m.Flow {
			if m.Flow[i].ID == StageShipped {
				m.Flow[i].CardIDs = append(m.Flow[i].CardIDs, c.ID)
			}
		}
	}
}

func approvalWords(decision string) string {
	switch decision {
	case "CHANGES_REQUESTED":
		return "GitHub still records changes requested"
	case "REVIEW_REQUIRED":
		return "GitHub has no recorded approval"
	default:
		return "the approval state is unknown, so it is not merge-ready"
	}
}
