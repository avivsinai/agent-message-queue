package board

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

// MergedReviewPR is verified default-branch merge evidence for one pull
// request: explicit canonical repository scope, exact reviewed head,
// verified default branch, merge commit, merge time, and any explicit bead
// links attached to the PR.
type MergedReviewPR struct {
	RefID       string
	Repo        string
	Number      int
	Head        string
	MergeCommit string
	Base        string
	MergedAt    time.Time
	LinkedBeads []string
}

// mergedReviewAsk records one open local review_request whose exact bound head
// merged onto the repository's default branch. The floor suppresses reviewer
// silence and owner withdrawal for it and shows the requester one settle line.
type mergedReviewAsk struct {
	root      string
	Key       string
	ID        string
	Subject   string
	Thread    string
	Requester Participant
	Owner     Participant
	Opened    time.Time
	PR        MergedReviewPR
}

// mergedReviewIndex holds verified default-branch merged PRs keyed by exact
// reviewed head commit OID. A stale, partial, or failed GitHub read yields an
// empty index so incomplete evidence never suppresses notices or settles work.
type mergedReviewIndex struct {
	byHead map[string][]MergedReviewPR
}

func (s Snapshot) mergedReviewIndex(cfg Config, now time.Time) mergedReviewIndex {
	var githubRes *Result
	for i := range s.Input.Results {
		nr := &s.Input.Results[i]
		if nr.Name != "github" {
			continue
		}
		if nr.Result.Status != StatusOK || nr.Result.ReadFailed || nr.Result.Coverage.Partial() {
			return mergedReviewIndex{}
		}
		if nr.Result.ObservedAt.IsZero() || nr.Result.ObservedAt.After(now) || now.Sub(nr.Result.ObservedAt) > FreshnessWindow(cfg) {
			return mergedReviewIndex{}
		}
		githubRes = &nr.Result
	}
	if githubRes == nil {
		return mergedReviewIndex{}
	}

	taskBeadsByPRRef := map[string][]string{}
	for _, task := range s.Tasks {
		beadID := ""
		if task.Fact.Ref.Kind == RefBead && task.Fact.Ref.ID != "" {
			beadID = task.Fact.Ref.ID
		} else if strings.HasPrefix(task.Authority, "beads:") {
			beadID = strings.TrimPrefix(task.Authority, "beads:")
		}
		if beadID == "" {
			continue
		}
		for _, alias := range task.Aliases {
			if ref, ok := canonicalGitHubPRRef(alias); ok {
				if !slices.Contains(taskBeadsByPRRef[ref], beadID) {
					taskBeadsByPRRef[ref] = append(taskBeadsByPRRef[ref], beadID)
				}
			}
		}
	}

	byHead := map[string][]MergedReviewPR{}
	seenRef := map[string]bool{}
	for _, it := range githubRes.Items {
		merged, ok := mergedReviewPRFromItem(it, taskBeadsByPRRef)
		if !ok || seenRef[merged.RefID] {
			continue
		}
		seenRef[merged.RefID] = true
		byHead[merged.Head] = append(byHead[merged.Head], merged)
	}
	return mergedReviewIndex{byHead: byHead}
}

func mergedReviewPRFromItem(it Item, taskBeadsByPRRef map[string][]string) (MergedReviewPR, bool) {
	if it.Source != "github" || it.Ref.Kind != RefForge || ForgeType(it) != ForgePullRequest || it.State != StateDone {
		return MergedReviewPR{}, false
	}
	if evidenceValue(it, "default_base_merge") != "true" {
		return MergedReviewPR{}, false
	}
	pr, ok := radarFromItem(it)
	if !ok || pr.number <= 0 || pr.mergedAt.IsZero() {
		return MergedReviewPR{}, false
	}
	repo, ok := canonicalRetroRepository(strings.ToLower(strings.TrimSpace(pr.repo)))
	if !ok {
		return MergedReviewPR{}, false
	}
	refID := fmt.Sprintf("github.com/%s#%d", repo, pr.number)
	if !strings.EqualFold(it.Ref.ID, refID) {
		return MergedReviewPR{}, false
	}
	if !format.IsValidCommitOID(pr.head) || !format.IsValidCommitOID(pr.mergeSHA) {
		return MergedReviewPR{}, false
	}
	if pr.baseBranch == "" || (pr.defaultBranch != "" && pr.baseBranch != pr.defaultBranch) {
		return MergedReviewPR{}, false
	}
	var linkedBeads []string
	for _, rel := range it.Relations {
		if !rel.Inferred && rel.To.Kind == RefBead && rel.To.ID != "" && !slices.Contains(linkedBeads, rel.To.ID) {
			linkedBeads = append(linkedBeads, rel.To.ID)
		}
	}
	for _, beadID := range taskBeadsByPRRef[refID] {
		if !slices.Contains(linkedBeads, beadID) {
			linkedBeads = append(linkedBeads, beadID)
		}
	}
	slices.Sort(linkedBeads)
	return MergedReviewPR{
		RefID:       refID,
		Repo:        repo,
		Number:      pr.number,
		Head:        pr.head,
		MergeCommit: pr.mergeSHA,
		Base:        pr.baseBranch,
		MergedAt:    pr.mergedAt,
		LinkedBeads: linkedBeads,
	}, true
}

func canonicalGitHubPRRef(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimPrefix(trimmed, "forge:")
	if strings.HasPrefix(strings.ToLower(trimmed), "github.com/") {
		repoPart, numPart, ok := strings.Cut(trimmed[len("github.com/"):], "#")
		if !ok || numPart == "" {
			return "", false
		}
		repo, ok := canonicalRetroRepository(strings.ToLower(repoPart))
		if !ok {
			return "", false
		}
		return fmt.Sprintf("github.com/%s#%s", repo, numPart), true
	}
	return "", false
}

// match evaluates one local review_request message against the verified
// default-branch merge index. A foreign-project message never matches this
// project's GitHub merge evidence.
func (idx mergedReviewIndex) match(m Message) (MergedReviewPR, bool, bool) {
	if m.Kind != format.KindReviewRequest {
		return MergedReviewPR{}, false, false
	}
	if m.FromProject != "" || m.ReplyProject != "" {
		_, headBound, _ := MatchMergedReviewRequest(m.Context, m.ContextError, nil)
		return MergedReviewPR{}, headBound, false
	}
	var candidates []MergedReviewPR
	if m.ContextError == "" {
		if head, ok, err := format.ParseHandoffCommit(m.Context); err == nil && ok {
			candidates = idx.byHead[head]
		}
	}
	return MatchMergedReviewRequest(m.Context, m.ContextError, candidates)
}

// MatchMergedReviewRequest is the single exact matcher shared by dispatch land,
// board full/watch projection, and stale-resolved settlement.
//
// It returns headBound=true whenever the request carries a handoff binding (or
// unreadable context), so callers never fall back to generic closed-bead or
// done-task suppression for an older-head or malformed review request. It
// returns matched=true only when the request's exact handoff.commit uniquely
// matches one verified default-branch merged PR and honors any explicit
// handoff.pull_request and task_ref bindings.
func MatchMergedReviewRequest(ctx map[string]any, contextError string, candidates []MergedReviewPR) (MergedReviewPR, bool, bool) {
	if contextError != "" {
		return MergedReviewPR{}, true, false
	}
	headBound := false
	if ctx != nil {
		if _, present := ctx[format.HandoffKey]; present {
			headBound = true
		}
	}
	head, hasHead, headErr := format.ParseHandoffCommit(ctx)
	if headErr != nil {
		return MergedReviewPR{}, true, false
	}
	prRef, hasPR := parseHandoffPullRequestRef(ctx)
	if !hasHead {
		return MergedReviewPR{}, headBound || hasPR, false
	}
	if hasPR && prRef == "" {
		return MergedReviewPR{}, true, false
	}
	taskRef, hasTask, taskErr := format.ParseTaskRef(ctx)
	if hasTask && taskErr != nil {
		return MergedReviewPR{}, true, false
	}

	var matched []MergedReviewPR
	for _, cand := range candidates {
		if cand.Head != head || cand.Number <= 0 || cand.Base == "" || cand.MergedAt.IsZero() {
			continue
		}
		repo, ok := canonicalRetroRepository(strings.ToLower(strings.TrimSpace(cand.Repo)))
		if !ok {
			continue
		}
		refID := fmt.Sprintf("github.com/%s#%d", repo, cand.Number)
		if cand.RefID != "" && !strings.EqualFold(cand.RefID, refID) {
			continue
		}
		if !format.IsValidCommitOID(cand.MergeCommit) {
			continue
		}
		if hasPR && !strings.EqualFold(refID, prRef) {
			continue
		}
		if hasTask && len(cand.LinkedBeads) > 0 && !slices.Contains(cand.LinkedBeads, taskRef) {
			continue
		}
		cand.Repo = repo
		cand.RefID = refID
		matched = append(matched, cand)
	}
	if len(matched) != 1 {
		return MergedReviewPR{}, true, false
	}
	return matched[0], true, true
}

func formatMergedReviewReason(pr MergedReviewPR) string {
	return fmt.Sprintf("%s#%d merged at %s", pr.Repo, pr.Number, shortCommitOID(pr.MergeCommit))
}

// mergedReviewRequesterRoot reports whether a merged-head review_request is
// executable by its local requester via `amq thread settle --stale-resolved`
// (one local copy, same session, single non-human recipient matching the
// obligation owner, no reply-to/cross-project indirection). Full projection,
// watch projection, and settleCommand share this predicate so the floor never
// prescribes a command SettledRequests or thread settle refuses.
func mergedReviewRequesterRoot(m Message, requester, owner Participant) (string, bool) {
	if m.Kind != format.KindReviewRequest || m.FromProject != "" || m.ReplyProject != "" || m.ReplyTo != "" ||
		len(m.Copies) != 1 || m.Copies[0].Root == "" ||
		requester.Project != "" || owner.Project != "" ||
		requester.Handle == "" || owner.Handle == "" ||
		requester.Handle == reservedHuman || owner.Handle == reservedHuman ||
		m.From != requester.Handle ||
		requester.Session != owner.Session ||
		m.Copies[0].Session != requester.Session ||
		len(m.To) != 1 || m.To[0] != owner.Handle ||
		!slices.Contains(m.Copies[0].Agents, requester.Handle) ||
		!slices.Contains(m.Copies[0].Agents, owner.Handle) {
		return "", false
	}
	return m.Copies[0].Root, true
}
