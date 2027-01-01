package board

import (
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/plan"
)

// A missing or partial read cannot distinguish a clean repository from one
// whose release is already running.
func planReleases(s Snapshot, cfg Config, now time.Time) []plan.ReleaseState {
	unknown := []plan.ReleaseState{{}}
	i := slices.IndexFunc(s.Input.Results, func(n NamedResult) bool { return n.Name == "github" })
	if i < 0 {
		return unknown
	}
	src := s.Input.Results[i].Result
	if src.Status != StatusOK || src.ReadFailed || src.ObservedAt.IsZero() ||
		src.ObservedAt.After(now) || now.Sub(src.ObservedAt) > FreshnessWindow(cfg) {
		return unknown
	}
	// A bounded history still covers the interval after a release inside it.
	var floor time.Time
	if window := src.Coverage.Window; window != "" {
		stamp, ok := strings.CutPrefix(window, forgeShippedWindow)
		at, err := time.Parse(time.RFC3339, stamp)
		if !ok || err != nil {
			return unknown
		}
		floor = at
		src.Coverage.Window = ""
	}
	if src.Coverage.Partial() {
		return unknown
	}

	byRepo := map[string]*releaseBatch{}
	for _, it := range src.Items {
		// The stored result names its source. Individual items acquire the
		// source name later, when the board builds cards.
		if it.Ref.Kind != RefForge || !strings.HasPrefix(it.Ref.ID, "github.com/") ||
			ForgeType(it) != ForgePullRequest || it.State != StateDone {
			continue
		}
		base := evidenceValue(it, "default_base_merge")
		if base == "false" {
			continue
		}
		pr, ok := radarFromItem(it)
		repo, valid := canonicalRetroRepository(pr.repo)
		if !ok || !valid || pr.number <= 0 {
			return unknown
		}
		r := byRepo[repo]
		if r == nil {
			r = &releaseBatch{ReleaseState: plan.ReleaseState{Repo: repo, ReleasedAt: pr.releaseAt, Running: new(bool)}}
			byRepo[repo] = r
		}
		if base != "true" || pr.defaultBranch == "" || pr.baseBranch != pr.defaultBranch ||
			!pr.releaseAt.After(floor) || pr.releaseAt.After(now) || !pr.releaseAt.Equal(r.ReleasedAt) ||
			pr.mergedAt.IsZero() || pr.mergedAt.After(now) {
			r.Running = nil
		} else if r.Running != nil {
			r.add(it, pr, now)
		}
	}
	if len(byRepo) == 0 && !floor.IsZero() {
		return unknown
	}
	var out []plan.ReleaseState
	for _, r := range byRepo {
		if r.Running == nil || !r.uncertain.IsZero() && !r.uncertain.Before(r.cut) {
			out = append(out, plan.ReleaseState{Repo: r.Repo})
			continue
		}
		// A release marker can follow newer changes in the batch. Wait for
		// the whole history before deciding which titles start a release.
		for _, change := range r.pending {
			if r.releasePlease && !startsRelease(change.title) {
				continue
			}
			r.Count++
			if r.Oldest.IsZero() || change.mergedAt.Before(r.Oldest) {
				r.Oldest = change.mergedAt
			}
		}
		if *r.Running || r.Count > 0 {
			out = append(out, r.ReleaseState)
		}
	}
	slices.SortFunc(out, func(a, b plan.ReleaseState) int { return strings.Compare(a.Repo, b.Repo) })
	return out
}

// Count unfamiliar titles so a project-specific convention cannot hide work.
func startsRelease(title string) bool {
	prefix, _ := commitPrefix(title)
	if strings.HasSuffix(prefix, "!") {
		return true
	}
	kind, _, _ := strings.Cut(prefix, "(")
	switch kind {
	case "docs", "chore", "test", "ci", "refactor", "build", "style":
		return false
	}
	return true
}

type pendingChange struct {
	title    string
	mergedAt time.Time
}

// A release includes its default-branch history up to the release merge.
// Uncertainty at or after that cut can hide a change made during publication.
type releaseBatch struct {
	plan.ReleaseState
	cut, uncertain time.Time
	releasePlease  bool
	pending        []pendingChange
}

func (r *releaseBatch) add(it Item, pr radarPR, now time.Time) {
	marker := pr.headBranch == "release-please--branches--"+pr.defaultBranch && !pr.forkHead
	if !format.IsValidCommitOID(pr.mergeSHA) || pr.headBranch == "" || marker && evidenceValue(it, "fork_head") != "false" {
		r.uncertain = later(r.uncertain, pr.mergedAt)
		return
	}
	r.releasePlease = r.releasePlease || marker
	released, reason := retroDeliveryReleaseEvidence(it, pr.mergedAt, now)
	switch {
	case released.After(r.ReleasedAt):
		r.Running = nil
	case !released.IsZero():
		if marker && released.Equal(r.ReleasedAt) {
			r.cut = later(r.cut, pr.mergedAt)
		}
	case !pr.mergedAt.After(r.ReleasedAt) && reason != "no_containing_release":
		r.uncertain = later(r.uncertain, pr.mergedAt)
	case marker:
		*r.Running = true
	default:
		r.pending = append(r.pending, pendingChange{title: it.Title, mergedAt: pr.mergedAt})
	}
}
