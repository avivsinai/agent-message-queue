package boardcontract

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

var (
	beadShapeRe    = regexp.MustCompile(`^[a-z][a-z0-9-]*-[0-9a-z]+(?:\.[0-9]+)*$`)
	forgeNameRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]*$`)
	githubRemoteRe = regexp.MustCompile(`^(?:git@github\.com:|ssh://git@github\.com/|https://github\.com/)([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+?)(?:\.git)?/?$`)
	repoSlugRe     = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	shellSafeRe    = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)
)

// IsBeadID reports whether id matches the canonical Beads item identifier shape.
func IsBeadID(id string) bool {
	return beadShapeRe.MatchString(id)
}

// IsForgeName reports whether name matches a canonical forge host, owner, or
// repository component.
func IsForgeName(name string) bool {
	return forgeNameRe.MatchString(name)
}

// IsRepoSlug reports whether slug matches an owner/repo repository slug.
func IsRepoSlug(slug string) bool {
	return repoSlugRe.MatchString(slug)
}

// BeadTrailer reads the pull request body's "Bead: <id>" lines at column 0 and
// returns the first two distinct valid bead IDs in body order.
func BeadTrailer(body string) (string, string) {
	first, second := "", ""
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimRight(line, " \t\r")
		named, ok := strings.CutPrefix(line, "Bead: ")
		if !ok {
			continue
		}
		named = strings.TrimSpace(named)
		if !IsBeadID(named) || named == first || named == second {
			continue
		}
		if first == "" {
			first = named
		} else if second == "" {
			second = named
		} else {
			return first, second
		}
	}
	return first, second
}

// GitHubRemoteRepo extracts owner/repo from a github.com remote URL.
func GitHubRemoteRepo(url string) (string, bool) {
	m := githubRemoteRe.FindStringSubmatch(url)
	if m == nil {
		return "", false
	}
	return m[1] + "/" + m[2], true
}

// CanonicalRepoSlug normalizes a GitHub owner/repo slug to lowercase when valid.
func CanonicalRepoSlug(repository string) (string, bool) {
	if !repoSlugRe.MatchString(repository) {
		return "", false
	}
	return strings.ToLower(repository), true
}

// DispatchCardCounts reports whether a card prevents a seat from taking work.
// Only assigned work in progress can have an exclusion reason. Without
// evidence of an open blocker, an ordinary task still counts.
func DispatchCardCounts(status, assignee, seat, issueType string, openBlockers []string) (bool, string) {
	switch {
	case seat == "" || assignee != seat || status != "in_progress":
		return false, ""
	case issueType == "epic":
		return false, "epic"
	case len(openBlockers) > 0:
		ids := slices.Clone(openBlockers)
		slices.Sort(ids)
		return false, "blocked by " + strings.Join(slices.Compact(ids), ", ")
	default:
		return true, ""
	}
}

// ExcludedDispatchTodo reports whether an open todo belongs only to a card
// that does not count against its seat. A matching task reference without the
// dispatch work thread, or any review request, remains open work.
func ExcludedDispatchTodo(kind string, context map[string]any, threadID string, excluded map[string]bool) bool {
	if kind != format.KindTodo {
		return false
	}
	item, present, err := format.ParseTaskRef(context)
	return err == nil && present && excluded[item] && threadID == format.DispatchThreadID(item)
}

// Quote formats argv as a single copy-pasteable shell command line.
func Quote(argv []string) string {
	parts := make([]string, len(argv))
	for i, a := range argv {
		if shellSafeRe.MatchString(a) {
			parts[i] = a
		} else {
			parts[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
	}
	return strings.Join(parts, " ")
}

const (
	ModelConfirmed           = "confirmed"
	ModelDeclaredUnconfirmed = "declared_unconfirmed"
	ModelUnknown             = "unknown"
)

// NormalizeModelID normalizes a declared or observed model identifier.
func NormalizeModelID(model string) string {
	model = strings.ToLower(strings.TrimSpace(model))
	if open := strings.LastIndex(model, "["); open > 0 && strings.HasSuffix(model, "]") {
		tag := model[open+1 : len(model)-1]
		if tag != "" && !strings.ContainsAny(tag, "[]") {
			model = strings.TrimSpace(model[:open])
		}
	}
	for _, prefix := range []string{"anthropic/", "openai/"} {
		model = strings.TrimPrefix(model, prefix)
	}
	return model
}

// SameModel compares normalized model IDs. A declared Claude alias and a native
// full ID in its family describe the same model; other IDs compare exactly.
func SameModel(a, b string) bool {
	a, b = NormalizeModelID(a), NormalizeModelID(b)
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	switch a {
	case "opus", "sonnet", "haiku", "fable":
		return strings.HasPrefix(b, "claude-"+a+"-")
	}
	switch b {
	case "opus", "sonnet", "haiku", "fable":
		return strings.HasPrefix(a, "claude-"+b+"-")
	}
	return false
}

// MergedReviewPR is verified default-branch merge evidence for one pull request.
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

// ParseHandoffPullRequestRef extracts a canonical github.com/<owner>/<repo>#<n>
// reference from context.handoff.pull_request when present.
func ParseHandoffPullRequestRef(ctx map[string]any) (string, bool) {
	if ctx == nil {
		return "", false
	}
	handoff, ok := ctx[HandoffKey].(map[string]any)
	if !ok {
		return "", false
	}
	rawVal, present := handoff["pull_request"]
	if !present {
		return "", false
	}
	raw, ok := rawVal.(string)
	if !ok || raw == "" {
		return "", true
	}
	const prefix = "https://github.com/"
	if len(raw) <= len(prefix) || !strings.EqualFold(raw[:len(prefix)], prefix) {
		return "", true
	}
	parts := strings.Split(raw[len(prefix):], "/")
	if len(parts) != 4 || parts[2] != "pull" {
		return "", true
	}
	n, err := strconv.Atoi(parts[3])
	if err != nil || n <= 0 || strconv.Itoa(n) != parts[3] {
		return "", true
	}
	owner, repo := strings.ToLower(parts[0]), strings.ToLower(parts[1])
	if !forgeNameRe.MatchString(owner) || !forgeNameRe.MatchString(repo) {
		return "", true
	}
	return fmt.Sprintf("github.com/%s/%s#%d", owner, repo, n), true
}

// MatchMergedReviewRequest is the single exact matcher shared by dispatch land,
// board full/watch projection, and stale-resolved settlement.
func MatchMergedReviewRequest(ctx map[string]any, contextError string, candidates []MergedReviewPR) (MergedReviewPR, bool, bool) {
	if contextError != "" {
		return MergedReviewPR{}, true, false
	}
	headBound := false
	if ctx != nil {
		if _, present := ctx[HandoffKey]; present {
			headBound = true
		}
	}
	head, hasHead, headErr := ParseHandoffCommit(ctx)
	if headErr != nil {
		return MergedReviewPR{}, true, false
	}
	prRef, hasPR := ParseHandoffPullRequestRef(ctx)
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
		repo, ok := CanonicalRepoSlug(cand.Repo)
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
