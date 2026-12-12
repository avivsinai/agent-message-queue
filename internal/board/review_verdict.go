package board

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

// ReviewVerdict is a verified AMQ reviewer seat report anchored to one
// exact-commit review_request opener and response message ID. It is strictly
// the reviewer seat's report ("reviewer verdict (AMQ)"), never forge merge
// approval, release authority, or owner consent.
type ReviewVerdict struct {
	Verdict     string      `json:"verdict"`
	Commit      string      `json:"commit"`
	TransferTo  string      `json:"transfer_to,omitempty"`
	PullRequest string      `json:"pull_request,omitempty"`
	Seat        Participant `json:"seat"`
	ResponseID  string      `json:"response_id"`
	OpenerID    string      `json:"opener_id,omitempty"`
	Created     time.Time   `json:"created,omitzero"`
	Historical  bool        `json:"historical,omitempty"`
}

func shortCommitOID(oid string) string {
	if len(oid) > 10 {
		return oid[:10]
	}
	return oid
}

// commitIDIn reports whether commit exactly matches any full object id in
// heads. Each comparison is a typed full-OID match, so a short or malformed
// entry never counts as the head.
func commitIDIn(heads []string, commit string) bool {
	for _, h := range heads {
		if format.CommitIDsEqual(h, commit) {
			return true
		}
	}
	return false
}

// resolveRecipientVerdict verifies whether a scoped recipient of a
// review_request opener sent a valid structured review_verdict matching the
// opener's exact handoff.commit. Any invalid or unverified verdict returns nil
// so callers fall back to "replied, verdict unspecified".
func (x requestIndex) resolveRecipientVerdict(opener Message, openerSender *Participant, rec RequestRecipient) *ReviewVerdict {
	if opener.Kind != format.KindReviewRequest || !rec.Scoped || len(rec.DirectReplies) == 0 {
		return nil
	}
	if openerSender == nil || *openerSender == rec.participant() {
		return nil
	}
	openerCommit, hasCommit, commitErr := format.ParseHandoffCommit(opener.Context)
	if commitErr != nil || !hasCommit {
		return nil
	}
	var best *ReviewVerdict
	for _, replyKey := range rec.DirectReplies {
		rm := x.s.messageEnvelope(replyKey)
		if rm.Kind != format.KindReviewResponse {
			continue
		}
		v, ok, err := format.ParseReviewVerdict(rm.Context)
		if err != nil || !ok || !format.CommitIDsEqual(v.Commit, openerCommit) {
			continue
		}
		rt, _ := messageTime(rm)
		cand := ReviewVerdict{
			Verdict:    v.Verdict,
			Commit:     v.Commit,
			TransferTo: v.TransferTo,
			Seat:       rec.participant(),
			ResponseID: rm.ID,
			OpenerID:   opener.ID,
			Created:    rt,
		}
		if best == nil || verdictNewer(cand, *best) {
			cp := cand
			best = &cp
		}
	}
	return best
}

func verdictNewer(a, b ReviewVerdict) bool {
	if !a.Created.Equal(b.Created) {
		return a.Created.After(b.Created)
	}
	return a.ResponseID > b.ResponseID
}

type boundVerdict struct {
	verdict    ReviewVerdict
	tasks      []string
	prRef      string
	hasPRField bool
}

func parseHandoffPullRequestRef(ctx map[string]any) (string, bool) {
	if ctx == nil {
		return "", false
	}
	handoff, ok := ctx[format.HandoffKey].(map[string]any)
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
	ref, ok := ForgeItem("github.com", parts[0], parts[1], n)
	if !ok {
		return "", true
	}
	return ref.ID, true
}

// attachCardReviewVerdicts projects verified AMQ reviewer verdicts onto
// exactly associated PR cards alongside their forge reviewDecision facts.
func attachCardReviewVerdicts(m *Model) {
	var pool []boundVerdict
	for _, list := range [][]Request{m.Requests.Recent, m.Requests.Older, m.Requests.Undated} {
		for _, r := range list {
			if r.Message.Kind != format.KindReviewRequest {
				continue
			}
			var tasks []string
			for _, t := range r.Tasks {
				if t.TaskID != "" {
					tasks = append(tasks, t.TaskID)
				}
			}
			prRef, hasPRField := parseHandoffPullRequestRef(r.Message.Context)
			for _, rec := range r.Recipients {
				if rec.Verdict == nil {
					continue
				}
				pool = append(pool, boundVerdict{verdict: *rec.Verdict, tasks: tasks, prRef: prRef, hasPRField: hasPRField})
			}
		}
	}
	if len(pool) == 0 {
		return
	}
	apply := func(cards []Card) {
		for i := range cards {
			attachVerdictsToCard(&cards[i], pool)
		}
	}
	for i := range m.Columns {
		apply(m.Columns[i].Cards)
	}
	apply(m.Historical)
	apply(m.Forge)
}

func attachVerdictsToCard(c *Card, pool []boundVerdict) {
	var openHeads []string
	var allHeads []string
	prRefs := map[string]bool{}
	prHeads := map[string]string{}
	hasPR := false
	for _, it := range c.Items {
		if it.Source != "github" || ForgeType(it) != ForgePullRequest {
			continue
		}
		hasPR = true
		refID := ""
		if it.Ref.Kind == RefForge && it.Ref.ID != "" {
			refID = strings.ToLower(it.Ref.ID)
			prRefs[refID] = true
		}
		if head := evidenceValue(it, "headRefOid"); format.IsValidCommitOID(head) {
			if refID != "" {
				prHeads[refID] = head
			}
			if !slices.Contains(allHeads, head) {
				allHeads = append(allHeads, head)
			}
			if it.State != StateDone && !slices.Contains(openHeads, head) {
				openHeads = append(openHeads, head)
			}
		}
	}
	if !hasPR {
		return
	}
	cardTaskIDs := func(taskID string) bool {
		return taskID == c.ID || slices.Contains(c.Aliases, taskID)
	}
	type seatCommitPR struct {
		seat   Participant
		commit string
		prRef  string
	}
	byKey := map[seatCommitPR]ReviewVerdict{}
	for _, item := range pool {
		matched := false
		if item.hasPRField {
			matched = item.prRef != "" && prRefs[item.prRef]
		} else {
			for _, tid := range item.tasks {
				if cardTaskIDs(tid) {
					matched = true
					break
				}
			}
		}
		if !matched {
			continue
		}
		v := item.verdict
		if item.prRef != "" {
			v.PullRequest = item.prRef
			head := prHeads[item.prRef]
			v.Historical = head == "" || !format.CommitIDsEqual(head, v.Commit)
		} else {
			switch {
			case len(openHeads) > 0:
				v.Historical = !commitIDIn(openHeads, v.Commit)
			case len(allHeads) > 0:
				v.Historical = !commitIDIn(allHeads, v.Commit)
			default:
				v.Historical = true
			}
		}
		k := seatCommitPR{seat: v.Seat, commit: v.Commit, prRef: v.PullRequest}
		if prev, exists := byKey[k]; !exists || (!v.Historical && prev.Historical) || (v.Historical == prev.Historical && verdictNewer(v, prev)) {
			byKey[k] = v
		}
	}
	if len(byKey) == 0 {
		return
	}
	verdicts := make([]ReviewVerdict, 0, len(byKey))
	for _, v := range byKey {
		verdicts = append(verdicts, v)
	}
	slices.SortFunc(verdicts, func(a, b ReviewVerdict) int {
		if a.Historical != b.Historical {
			if !a.Historical {
				return -1
			}
			return 1
		}
		if !a.Created.Equal(b.Created) {
			if a.Created.After(b.Created) {
				return -1
			}
			return 1
		}
		if d := strings.Compare(participantLabel(a.Seat), participantLabel(b.Seat)); d != 0 {
			return d
		}
		if d := cmp.Compare(a.PullRequest, b.PullRequest); d != 0 {
			return d
		}
		if d := cmp.Compare(a.Commit, b.Commit); d != 0 {
			return d
		}
		return cmp.Compare(a.ResponseID, b.ResponseID)
	})
	c.ReviewVerdicts = verdicts
	type seatPR struct {
		seat  Participant
		prRef string
	}
	hasCurrentSeat := map[seatPR]bool{}
	for _, v := range verdicts {
		if !v.Historical {
			hasCurrentSeat[seatPR{seat: v.Seat, prRef: v.PullRequest}] = true
		}
	}
	for _, v := range verdicts {
		if !v.Historical {
			c.Facts = append(c.Facts, formatCardVerdictFact(v))
		}
	}
	for _, v := range verdicts {
		if v.Historical && !hasCurrentSeat[seatPR{seat: v.Seat, prRef: v.PullRequest}] {
			c.Facts = append(c.Facts, formatCardVerdictFact(v))
		}
	}
}

func formatCardVerdictFact(v ReviewVerdict) string {
	prefix := "reviewer verdict (AMQ)"
	if v.Historical {
		prefix = "historical reviewer verdict (AMQ)"
	}
	prSuffix := ""
	if slug := strings.TrimPrefix(v.PullRequest, "github.com/"); slug != "" && slug != v.PullRequest {
		if _, num, ok := strings.Cut(slug, "#"); ok && num != "" {
			prSuffix = fmt.Sprintf(" for PR #%s (%s)", num, slug)
		}
	}
	transferSuffix := ""
	if v.TransferTo != "" {
		transferSuffix = " to " + v.TransferTo
	}
	return fmt.Sprintf("%s: %s by %s%s on %s%s (msg %s)", prefix, v.Verdict, participantLabel(v.Seat), transferSuffix, shortCommitOID(v.Commit), prSuffix, v.ResponseID)
}

func formatRequestVerdictFact(v *ReviewVerdict) string {
	if v == nil {
		return "replied, verdict unspecified"
	}
	transferSuffix := ""
	if v.TransferTo != "" {
		transferSuffix = " to " + v.TransferTo
	}
	return fmt.Sprintf("reviewer verdict (AMQ): %s%s on %s (msg %s)", v.Verdict, transferSuffix, shortCommitOID(v.Commit), v.ResponseID)
}
