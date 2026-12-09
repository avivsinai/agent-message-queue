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
	repo             string
	number           int
	head             string
	decision         string
	mergeable        string
	draft            bool
	checks           string
	failureName      string
	failureURL       string
	title            string
	url              string
	owner            Owner
	createdAt        time.Time
	mergedAt         time.Time
	release          string
	releaseAt        time.Time
	reviewRequests   int
	submittedReviews int
	linkedWork       bool
	amqApproved      bool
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
			linkedWork := c.Authority != "" || len(c.Related) > 0
			var linkedTasks []string
			for _, ref := range c.Refs {
				if ref.Kind == RefBead || ref.Kind == "task" {
					linkedTasks = append(linkedTasks, ref.ID)
				}
			}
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
				for _, task := range linkedTasks {
					if m.ReviewResponses != nil && m.ReviewResponses[task] {
						pr.amqApproved = true
					}
				}
				key := fmt.Sprintf("%s#%d", pr.repo, pr.number)
				if at, ok := seen[key]; ok {
					out[at].linkedWork = out[at].linkedWork || pr.linkedWork
					out[at].amqApproved = out[at].amqApproved || pr.amqApproved
					continue
				}
				seen[key] = len(out)
				out = append(out, pr)
			}
		}
	}
	return out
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

func radarProblems(m Model, now time.Time) []Problem {
	var out []Problem
	for _, pr := range radarPRs(m) {
		if !pr.mergedAt.IsZero() || pr.draft || pr.head == "" {
			continue
		}
		id := fmt.Sprintf("%s#%d", pr.repo, pr.number)
		key := id + "@" + pr.head
		if pr.submittedReviews == 0 && pr.reviewRequests == 0 && !pr.createdAt.IsZero() && now.Sub(pr.createdAt) > time.Hour {
			out = append(out, Problem{Kind: ProblemPRUnreviewed, CardID: key,
				Text: fmt.Sprintf("PR #%d on %s by %s has waited %s with no reviews. Lead: find a reviewer: %s", pr.number, pr.repo, personWords(pr.owner), age(now.Sub(pr.createdAt)), pr.url)})
		}
		// Ready and red are tied to one task-linked PR head. Unreviewed above
		// intentionally includes every author's otherwise-unobserved open PR.
		if !pr.linkedWork {
			continue
		}
		switch {
		case pr.checks == "FAILURE" || pr.checks == "ERROR":
			failure := pr.failureName
			if failure == "" {
				failure = "GitHub checks"
			}
			url := pr.failureURL
			if url == "" {
				url = pr.url
			}
			out = append(out, Problem{Kind: ProblemPRCIFailed, CardID: key, Handle: pr.owner.Handle, Session: pr.owner.Session,
				Text: fmt.Sprintf("Your linked PR #%d on %s has red CI on its pushed head (%.10s): %s: %s", pr.number, pr.repo, pr.head, failure, url)})
		case pr.decision != "CHANGES_REQUESTED" && pr.checks == "SUCCESS" && pr.mergeable == "MERGEABLE" && (pr.decision == "APPROVED" || pr.amqApproved):
			out = append(out, Problem{Kind: ProblemPRReadyToMerge, CardID: key,
				Text: fmt.Sprintf("PR #%d on %s is green and approved on %.10s. Lead: merge it: %s", pr.number, pr.repo, pr.head, pr.url)})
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

// reviewResponses indexes exact task bindings of settled positive reviews.
// The requester's structured done label is the acceptance; withdrawn and
// replacements remain open through the board's ordinary review reduction.
// Neither verdict prose nor subject text grants approval.
func (s Snapshot) reviewResponses() map[string]bool {
	approved := map[string]bool{}
	for _, ns := range s.requestNamespaces() {
		for _, ob := range ns.obligations(s, time.Time{}) {
			if ob.Opener.Kind != "review_request" {
				continue
			}
			ref, ok := questionTaskRef(Message{Thread: ob.Opener.Thread, Context: ob.Opener.Context})
			if !ok {
				continue
			}
			if ob.Open() {
				approved[ref] = false
			} else if ob.ClosedBy != nil && ob.ClosedBy.From == ob.Requester.Handle &&
				(slices.Contains(ob.ClosedBy.Labels, "done") &&
					(ob.ClosedBy.Kind == "status" || ob.ClosedBy.Kind == "review_request")) {
				approved[ref] = true
			}
		}
	}
	return approved
}
