package board

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// radarPR carries the already-synced forge facts. This layer never calls
// GitHub, never reads prose for an approval, and never merges or tags work.
type radarPR struct {
	repo                               string
	number                             int
	head                               string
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
	mergedAt                           time.Time
	release                            string
	releaseAt                          time.Time
	headReview, previousReview, author string
	previousReviewURL                  string
	reviewRequests                     int
	submittedReviews                   int
	linkedWork                         bool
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
				key := fmt.Sprintf("%s#%d", pr.repo, pr.number)
				if at, ok := seen[key]; ok {
					out[at].linkedWork = out[at].linkedWork || pr.linkedWork
					// The joined card, not its free-standing forge duplicate,
					// carries the bead's assigned builder.
					if out[at].builder.Handle == "" {
						out[at].builder = pr.builder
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
	pr := radarPR{repo: strings.TrimPrefix(repo, "github.com/"), number: n, owner: it.Owner}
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
		}
	}
	if pr.mergedAt.IsZero() && it.Reason.Field == "mergedAt" && !it.Reason.Since.IsZero() {
		pr.mergedAt = it.Reason.Since
	}
	return pr, true
}

// UnreleasedSummary reports one repository's unreleased merge set alongside
// its existing documented release entry point. A never-released repository
// has no comparison tag and therefore cannot falsely claim delayed releases.
type UnreleasedSummary struct {
	Repo      string    `json:"repo"`
	Count     int       `json:"count"`
	Oldest    time.Time `json:"oldest_merged_at"`
	Release   string    `json:"release"`
	ReleaseAt time.Time `json:"release_at"`
}

// Command is the repository's existing release command; the board only
// displays it and never executes it.
func (u UnreleasedSummary) Command() string { return "scripts/release.sh" }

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

func radarProblems(m Model, cfg Config, now time.Time) []Problem {
	var out []Problem
	for _, pr := range radarPRs(m) {
		if !pr.mergedAt.IsZero() || pr.draft || pr.head == "" {
			continue
		}
		id := fmt.Sprintf("%s#%d", pr.repo, pr.number)
		key := id + "@" + pr.head
		route := cfg.ReviewRoutes[pr.repo]
		old := !pr.createdAt.IsZero() && now.Sub(pr.createdAt) > time.Hour
		initial := old && pr.submittedReviews == 0 && pr.reviewRequests == 0
		switch {
		case route != "" && !pr.linkedWork && pr.owner.Kind == OwnerContributor && pr.reviewRequests == 0 &&
			pr.headReview != "reviewed" && (old || pr.previousReview != ""):
			problem := Problem{Kind: ProblemPRUnreviewed, CardID: key,
				Text: fmt.Sprintf("Lead: check review routing for %s at %s (%s): %s", id, pr.head, route, pr.url)}
			if pr.headReview == "unreviewed" && pr.author != "" && strings.EqualFold(pr.url, fmt.Sprintf("https://github.com/%s/pull/%d", pr.repo, pr.number)) && reviewCommitID.MatchString(pr.head) && (old || reviewCommitID.MatchString(pr.previousReview)) {
				problem.review = &pr
				problem.Text = fmt.Sprintf("Review required for %s at %s; designated reviewer %s: %s", id, pr.head, route, pr.url)
			}
			out = append(out, problem)
		case initial:
			out = append(out, Problem{Kind: ProblemPRUnreviewed, CardID: key,
				Text: fmt.Sprintf("PR #%d on %s by %s has waited %s with no reviews. Lead: find a reviewer: %s", pr.number, pr.repo, personWords(pr.owner), age(now.Sub(pr.createdAt)), pr.url)})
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
			if pr.decision == "APPROVED" {
				out = append(out, Problem{Kind: ProblemPRReadyToMerge, CardID: key,
					Text: fmt.Sprintf("PR #%d on %s is green and GitHub-approved on %.10s. Lead: merge it: %s", pr.number, pr.repo, pr.head, pr.url)})
			} else {
				out = append(out, Problem{Kind: ProblemPRGreenNeedsApproval, CardID: key,
					Text: fmt.Sprintf("PR #%d on %s is green but %s on %.10s. Lead: decide whether it can merge: %s", pr.number, pr.repo, approvalWords(pr.decision), pr.head, pr.url)})
			}
		}
	}
	for _, r := range unreleasedSummaries(m) {
		out = append(out, Problem{Kind: ProblemUnreleasedCommits, Source: r.Repo, CardID: r.Repo + "@" + r.Release,
			Text: fmt.Sprintf("%d merged PR(s) on %s are newer than %s (oldest %s ago). Release owner: run scripts/release.sh", r.Count, r.Repo, r.Release, age(now.Sub(r.Oldest)))})
	}
	return out
}

// addRadarFlowCards publishes  release rows through Next and Shipped.
// Their release commands are advice; this board does not execute releases.
func addRadarFlowCards(m *Model, now time.Time) {
	m.Unreleased = unreleasedSummaries(*m)
	m.Next = appendReleaseNext(m.Next, m.Unreleased)
	for _, r := range m.Unreleased {
		command := r.Command()
		c := Card{ID: "release:" + r.Repo, Column: ColumnHistorical,
			Title:   fmt.Sprintf("%d merged PR(s) awaiting release on %s", r.Count, r.Repo),
			Summary: fmt.Sprintf("Newer than %s; oldest merge %s ago: %s", r.Release, age(now.Sub(r.Oldest)), command),
			Items:   []Item{{Title: "Release " + r.Repo, Evidence: []Evidence{{Field: "summary", Text: "Run " + command + " through the documented release flow"}}}},
			Stage:   StageShipped, StageSince: r.Oldest, OpenedAt: r.Oldest}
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
