package board

import (
	"fmt"
	"iter"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

type amqSeatVerdict struct {
	verdict    string
	created    time.Time
	responseID string
}

func (a amqSeatVerdict) newerThan(b amqSeatVerdict) bool {
	if !a.created.Equal(b.created) {
		return a.created.After(b.created)
	}
	return a.responseID > b.responseID
}

// amqPRReview summarizes non-author AMQ review_response observations bound to
// an open pull request's current head SHA. AMQ verdicts keep their own
// provenance and never forge GitHub merge approval.
type amqPRReview struct {
	reviewedHead bool
	bySeat       map[Participant]amqSeatVerdict
	priorHead    *amqSeatVerdict
	priorSeat    Participant
	observations map[amqReviewKey]amqReviewObservation
	rounds       []amqReviewRound
}

type amqReviewKey struct {
	seat   Participant
	commit string
}

type amqReviewObservation struct {
	seat    Participant
	verdict amqSeatVerdict
	commit  string
	current bool
}

type amqReviewRound struct {
	namespace string
	thread    string
	verdict   amqSeatVerdict
}

// latestReviewRound settles a lineage on its newest recognized verdict. A
// transfer is not a review outcome, so it cannot settle an outstanding round.
func latestReviewRound(rounds []amqReviewRound) (amqReviewRound, int, bool) {
	var latest amqReviewRound
	count := 0
	for _, round := range rounds {
		if !format.IsValidReviewVerdict(round.verdict.verdict) || round.verdict.verdict == format.ReviewVerdictTransferred {
			continue
		}
		if latest.verdict.responseID == "" || round.verdict.newerThan(latest.verdict) {
			latest = round
		}
		if round.verdict.verdict == format.ReviewVerdictChangesRequested {
			count++
		}
	}
	return latest, count, latest.verdict.verdict == format.ReviewVerdictChangesRequested && count >= 3
}

// recordVerdict keeps the latest verdict for each seat and exact commit.
func (r *amqPRReview) recordVerdict(observation amqReviewObservation) {
	if !format.IsValidReviewVerdict(observation.verdict.verdict) {
		return
	}
	if r.observations == nil {
		r.observations = map[amqReviewKey]amqReviewObservation{}
	}
	key := amqReviewKey{seat: observation.seat, commit: observation.commit}
	if prior, ok := r.observations[key]; !ok || observation.verdict.newerThan(prior.verdict) {
		r.observations[key] = observation
	}
}

// projectEvidence selects surviving non-transfer review evidence once, after
// all same-commit verdicts have been reduced without input-order dependence.
func (r *amqPRReview) projectEvidence() {
	for _, latest := range r.observations {
		if latest.verdict.verdict == format.ReviewVerdictTransferred {
			continue
		}
		if latest.current {
			if r.bySeat == nil {
				r.bySeat = map[Participant]amqSeatVerdict{}
			}
			r.bySeat[latest.seat] = latest.verdict
			r.reviewedHead = true
		}
		if r.priorHead == nil || latest.verdict.newerThan(*r.priorHead) {
			prior := latest.verdict
			r.priorHead = &prior
			r.priorSeat = latest.seat
		}
	}
}

func (r amqPRReview) goApproved() bool {
	for _, v := range r.bySeat {
		if v.verdict == format.ReviewVerdictGo {
			return true
		}
	}
	return false
}

func (r amqPRReview) changesRequested() bool {
	for _, v := range r.bySeat {
		if v.verdict == format.ReviewVerdictChangesRequested || v.verdict == format.ReviewVerdictHold {
			return true
		}
	}
	return false
}

func amqPRReviewFor(m Model, pr radarPR) amqPRReview {
	id := strings.ToLower(fmt.Sprintf("github.com/%s#%d", pr.repo, pr.number))
	out := amqPRReview{}
	if stored, ok := m.reviewedPRs[id]; ok {
		for _, observation := range stored.observations {
			if reviewCommitMatchesHead(observation.commit, pr.head) {
				observation.commit = pr.head
			}
			out.recordVerdict(observation)
		}
	}
	for _, v := range pr.verdicts {
		if v.PullRequest != "" && !strings.EqualFold(v.PullRequest, id) {
			continue
		}
		if pr.builder.Handle != "" && v.Seat.Handle == pr.builder.Handle && (pr.builder.Session == "" || pr.builder.Session == v.Seat.Session) {
			continue
		}
		if v.Commit == "" {
			continue
		}
		verdict := amqSeatVerdict{verdict: v.Verdict, created: v.Created, responseID: v.ResponseID}
		commit := v.Commit
		if reviewCommitMatchesHead(commit, pr.head) {
			commit = pr.head
		}
		out.recordVerdict(amqReviewObservation{
			seat: v.Seat, verdict: verdict, commit: commit,
			current: !v.Historical && reviewCommitMatchesHead(v.Commit, pr.head),
		})
	}
	out.projectEvidence()
	return out
}

type openPRTarget struct {
	refID   string
	head    string
	builder Owner
}

// attachAMQPRReviews projects AMQ review_response messages onto open pull
// requests so radar checks count fleet reviews alongside GitHub reviews.
func (s Snapshot) attachAMQPRReviews(m *Model) {
	byRef := map[string]*openPRTarget{}
	byNumber := map[int][]string{}
	byTask := map[string][]string{}
	byAttached := map[string][]string{}
	addUnique := func(index map[string][]string, key, refID string) {
		if key != "" && !slices.Contains(index[key], refID) {
			index[key] = append(index[key], refID)
		}
	}
	collect := func(cards []Card) {
		for _, c := range cards {
			builder := radarBuilder(c)
			var cardPRs []string
			for _, it := range c.Items {
				if it.Source != "github" || it.State == StateDone || ForgeType(it) != ForgePullRequest {
					continue
				}
				pr, ok := radarFromItem(it)
				if !ok || !pr.mergedAt.IsZero() {
					continue
				}
				refID := strings.ToLower(fmt.Sprintf("github.com/%s#%d", pr.repo, pr.number))
				cardPRs = append(cardPRs, refID)
				if cur, exists := byRef[refID]; exists {
					if cur.builder.Handle == "" {
						cur.builder = builder
					}
					if cur.head == "" {
						cur.head = pr.head
					}
				} else {
					byRef[refID] = &openPRTarget{refID: refID, head: pr.head, builder: builder}
					if !slices.Contains(byNumber[pr.number], refID) {
						byNumber[pr.number] = append(byNumber[pr.number], refID)
					}
				}
			}
			if len(cardPRs) != 1 {
				continue
			}
			refID := cardPRs[0]
			addUnique(byTask, c.ID, refID)
			for _, alias := range c.Aliases {
				addUnique(byTask, alias, refID)
			}
			for _, it := range c.Items {
				if it.Ref.Kind == RefBead {
					addUnique(byTask, it.Ref.ID, refID)
				}
			}
			for _, a := range c.Attachments {
				if !a.Cancelled {
					addUnique(byAttached, a.Message.Key, refID)
				}
			}
		}
	}
	for i := range m.Columns {
		collect(m.Columns[i].Cards)
	}
	collect(m.Historical)
	collect(m.Forge)
	if len(byRef) == 0 {
		return
	}

	type msgIDKey struct{ ns, id string }
	byMsgID := make(map[msgIDKey]string, len(s.Messages))
	for key, raw := range s.Messages {
		if raw.ID != "" {
			byMsgID[msgIDKey{ns: raw.Namespace, id: raw.ID}] = key
		}
	}

	reviewed := map[string]amqPRReview{}
	for key := range s.reviewResponseKeys(byRef) {
		msg := s.messageEnvelope(key)
		if s.watch != nil && msg.ID == "" {
			return
		}
		if msg.ContextError != "" || msg.From == "" || msg.FromProject != "" || msg.ReplyProject != "" || msg.ReplyTo != "" {
			continue
		}
		var parent Message
		hasParent := false
		if len(msg.Refs) > 0 {
			id := msg.Refs[len(msg.Refs)-1]
			pKey, found := byMsgID[msgIDKey{ns: msg.Namespace, id: id}]
			if s.watch != nil {
				pKey = msg.Namespace + "#" + id
				_, found = s.HistoryMeta(pKey)
			}
			if found {
				parent = s.messageEnvelope(pKey)
				if s.watch != nil && parent.ID == "" {
					return
				}
				hasParent = parent.ID != "" && parent.ContextError == ""
			}
		}
		if hasParent && parent.From == msg.From {
			continue
		}
		derived := msg.derivedFields()
		var parentDerived MessageDerived
		if hasParent {
			parentDerived = parent.derivedFields()
		}
		targets := matchReviewResponsePRs(msg, derived, parent, hasParent, parentDerived, byRef, byNumber, byTask, byAttached)
		if len(targets) == 0 {
			continue
		}
		verdict, commit := extractAMQReviewVerdict(msg, derived, parent, hasParent, parentDerived)
		if commit == "" {
			continue
		}
		created, _ := messageTime(msg)
		seat := Participant{Session: msg.Session, Handle: msg.From}
		for _, refID := range targets {
			pr := byRef[refID]
			if pr.builder.Handle != "" && msg.From == pr.builder.Handle && (pr.builder.Session == "" || pr.builder.Session == msg.Session) {
				continue
			}
			rec := reviewed[refID]
			recorded := amqSeatVerdict{verdict: verdict, created: created, responseID: msg.ID}
			if reviewCommitMatchesHead(commit, pr.head) {
				commit = pr.head
			}
			rec.recordVerdict(amqReviewObservation{
				seat: seat, verdict: recorded, commit: commit,
				current: reviewCommitMatchesHead(commit, pr.head),
			})
			rec.rounds = append(rec.rounds, amqReviewRound{namespace: msg.Namespace, thread: msg.Thread, verdict: recorded})
			reviewed[refID] = rec
		}
	}
	for refID, rec := range reviewed {
		rec.projectEvidence()
		reviewed[refID] = rec
	}
	if len(reviewed) > 0 {
		m.reviewedPRs = reviewed
	}
}

// Compact admission retains the PR lineage alongside short commit references
// so older rounds remain available while the PR is open. Full message binding,
// reviewer identity and verdict validation still use the complete messages.
type watchReviewIndex struct {
	parents   map[uint32]string
	requests  map[uint32]string
	responses map[uint32]watchReviewRef
}

type watchReviewRef struct {
	commit, parentID, pr string
}

func (x *watchReviewIndex) drop(n, last uint32) {
	delete(x.parents, n)
	delete(x.requests, n)
	delete(x.responses, n)
	if n == last {
		return
	}
	if v, ok := x.parents[last]; ok {
		x.parents[n] = v
		delete(x.parents, last)
	}
	if v, ok := x.requests[last]; ok {
		x.requests[n] = v
		delete(x.requests, last)
	}
	if v, ok := x.responses[last]; ok {
		x.responses[n] = v
		delete(x.responses, last)
	}
}

func (x *watchReviewIndex) update(slot uint32, m Message) {
	summary := m.derivedFields().Summary
	textCommit := extractCommitToken(m.Subject, firstNonEmptyLine("", summary))
	parentCommit, _, _ := format.ParseHandoffCommit(m.Context)
	if parentCommit == "" {
		parentCommit = textCommit
	}
	if parentCommit == "" {
		delete(x.parents, slot)
	} else {
		if x.parents == nil {
			x.parents = make(map[uint32]string)
		}
		x.parents[slot] = strings.Clone(parentCommit)
	}
	if prRef, explicit := parseHandoffPullRequestRef(m.Context); explicit && m.Kind != format.KindReviewResponse {
		if x.requests == nil {
			x.requests = make(map[uint32]string)
		}
		x.requests[slot] = strings.Clone(strings.ToLower(prRef))
	} else {
		delete(x.requests, slot)
	}
	delete(x.responses, slot)
	if m.Kind != format.KindReviewResponse {
		return
	}
	ref := watchReviewRef{commit: textCommit}
	if prRef, explicit := parseHandoffPullRequestRef(m.Context); explicit {
		ref.pr = strings.Clone(strings.ToLower(prRef))
	}
	if v, ok, err := format.ParseReviewVerdict(m.Context); err == nil && ok {
		ref.commit = v.Commit
	}
	if ref.parentID == "" && len(m.Refs) > 0 {
		ref.parentID = strings.Clone(m.Refs[len(m.Refs)-1])
	}
	if ref.commit != "" || ref.parentID != "" {
		if x.responses == nil {
			x.responses = make(map[uint32]watchReviewRef)
		}
		ref.commit = strings.Clone(ref.commit)
		x.responses[slot] = ref
	}
}

func (s Snapshot) reviewResponseKeys(prs map[string]*openPRTarget) iter.Seq[string] {
	return func(yield func(string) bool) {
		if s.watch != nil && len(s.Messages) == 0 && len(s.droppedMessages) == 0 {
			matches := func(commit string) bool {
				if commit != "" {
					for _, pr := range prs {
						if reviewCommitMatchesHead(commit, pr.head) {
							return true
						}
					}
				}
				return false
			}
			index := &s.watch.reviews
			for slot, ref := range index.responses {
				row := s.watch.row(slot)
				parentSlot, hasParent := uint32(0), false
				if ref.parentID != "" {
					parentSlot, hasParent = s.watch.lookupNamespaceID(row.namespace, ref.parentID)
				}
				pr := ref.pr
				if pr == "" && hasParent {
					pr = index.requests[parentSlot]
				}
				parentCommit := ""
				if hasParent {
					parentCommit = index.parents[parentSlot]
				}
				_, bound := prs[pr]
				if (matches(ref.commit) || matches(parentCommit) || bound) && !yield(s.watch.rowKey(row)) {
					return
				}
			}
			return
		}
		if s.watch != nil {
			s.HistoryRange(func(m Message) bool {
				return m.Kind != format.KindReviewResponse || yield(m.Key)
			})
			return
		}
		for key, raw := range s.Messages {
			if raw.Kind == format.KindReviewResponse && !yield(key) {
				return
			}
		}
	}
}

var (
	githubPullURLRe = regexp.MustCompile(`(?i)https://github\.com/([a-z0-9_.-]+/[a-z0-9_.-]+)/pull/([1-9][0-9]*)(?:[^0-9]|$)`)
	repoHashPRRe    = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_.-])([a-z0-9_.-]+/[a-z0-9_.-]+)#([1-9][0-9]*)(?:[^a-z0-9]|$)`)
	bareHashPRRe    = regexp.MustCompile(`(?:^|[^a-zA-Z0-9_/-])#([1-9][0-9]*)(?:[^a-zA-Z0-9]|$)`)
	fullCommitRe    = regexp.MustCompile(`(?:^|[^0-9a-fA-F])([0-9a-fA-F]{40})(?:[^0-9a-fA-F]|$)`)
	prefixedCommit  = regexp.MustCompile(`(?i)\b(?:on|at|head|commit|sha)\s+([0-9a-f]{7,40})\b`)
)

func matchReviewResponsePRs(
	msg Message, derived MessageDerived,
	parent Message, hasParent bool, parentDerived MessageDerived,
	byRef map[string]*openPRTarget,
	byNumber map[int][]string,
	byTask map[string][]string,
	byAttached map[string][]string,
) []string {
	// 1. Explicit handoff.pull_request on parent or response binds strictly.
	for _, ctx := range []map[string]any{parent.Context, msg.Context} {
		if prRef, explicit := parseHandoffPullRequestRef(ctx); explicit {
			refID := strings.ToLower(prRef)
			if refID != "" && byRef[refID] != nil {
				return []string{refID}
			}
			return nil
		}
	}
	// 2. Explicit PR URL, repo#N, or unique #N in subject/refs first, then first line.
	headerTexts := []string{msg.Subject, strings.Join(msg.Refs, " ")}
	if hasParent {
		headerTexts = append(headerTexts, parent.Subject, strings.Join(parent.Refs, " "))
	}
	bodyTexts := []string{firstNonEmptyLine(msg.Body, derived.Summary)}
	if hasParent {
		bodyTexts = append(bodyTexts, firstNonEmptyLine(parent.Body, parentDerived.Summary))
	}
	var out []string
	add := func(refID string) {
		if byRef[refID] != nil && !slices.Contains(out, refID) {
			out = append(out, refID)
		}
	}
	scanPRTexts := func(texts []string) {
		for _, text := range texts {
			if text == "" {
				continue
			}
			for _, m := range githubPullURLRe.FindAllStringSubmatch(text, -1) {
				add(strings.ToLower("github.com/" + m[1] + "#" + m[2]))
			}
			for _, m := range repoHashPRRe.FindAllStringSubmatch(text, -1) {
				add(strings.ToLower("github.com/" + m[1] + "#" + m[2]))
			}
			for _, m := range bareHashPRRe.FindAllStringSubmatch(text, -1) {
				if n, err := strconv.Atoi(m[1]); err == nil && len(byNumber[n]) == 1 {
					add(byNumber[n][0])
				}
			}
		}
	}
	scanPRTexts(headerTexts)
	if len(out) > 0 {
		return out
	}
	scanPRTexts(bodyTexts)
	if len(out) > 0 {
		return out
	}
	// 3. Task / card attachment when the task maps uniquely to one open PR.
	for _, key := range []string{msg.Key, parent.Key} {
		if refs := byAttached[key]; len(refs) == 1 {
			add(refs[0])
		}
	}
	for _, ctx := range []map[string]any{msg.Context, parent.Context} {
		if taskRef, ok, err := format.ParseTaskRef(ctx); err == nil && ok {
			if refs := byTask[taskRef]; len(refs) == 1 {
				add(refs[0])
			}
		}
	}
	if len(out) > 0 {
		return out
	}
	for _, tok := range append(slices.Clone(derived.BeadTokens), parentDerived.BeadTokens...) {
		if refs := byTask[tok]; len(refs) == 1 {
			add(refs[0])
		}
	}
	return out
}

func extractAMQReviewVerdict(msg Message, derived MessageDerived, parent Message, hasParent bool, parentDerived MessageDerived) (verdict, commit string) {
	if v, ok, err := format.ParseReviewVerdict(msg.Context); err == nil && ok {
		return v.Verdict, v.Commit
	}
	if hasParent {
		if c, ok, err := format.ParseHandoffCommit(parent.Context); err == nil && ok {
			commit = c
		}
	}
	line := firstNonEmptyLine(msg.Body, derived.Summary)
	if commit == "" {
		commit = extractCommitToken(msg.Subject, line)
		if commit == "" && hasParent {
			commit = extractCommitToken(parent.Subject, firstNonEmptyLine(parent.Body, parentDerived.Summary))
		}
	}
	for _, label := range msg.Labels {
		switch strings.ToLower(strings.TrimSpace(label)) {
		case format.ReviewVerdictChangesRequested, "changes-requested":
			return format.ReviewVerdictChangesRequested, commit
		case format.ReviewVerdictHold:
			return format.ReviewVerdictHold, commit
		case format.ReviewVerdictGo:
			verdict = format.ReviewVerdictGo
		}
	}
	if verdict != "" {
		return verdict, commit
	}
	probe := line
	if probe == "" {
		probe = strings.TrimSpace(msg.Subject)
	}
	lower := strings.ToLower(probe)
	switch {
	case hasWordPrefix(lower, format.ReviewVerdictGo):
		return format.ReviewVerdictGo, commit
	case hasWordPrefix(lower, format.ReviewVerdictHold):
		return format.ReviewVerdictHold, commit
	case hasWordPrefix(lower, "changes requested"),
		hasWordPrefix(lower, format.ReviewVerdictChangesRequested),
		hasWordPrefix(lower, "no-go"),
		hasWordPrefix(lower, "nogo"):
		return format.ReviewVerdictChangesRequested, commit
	default:
		return "", commit
	}
}

func firstNonEmptyLine(body, summary string) string {
	for _, raw := range []string{body, summary} {
		for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
			if trimmed := strings.TrimSpace(line); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func extractCommitToken(texts ...string) string {
	for _, text := range texts {
		if m := fullCommitRe.FindStringSubmatch(text); len(m) == 2 {
			return strings.ToLower(m[1])
		}
	}
	for _, text := range texts {
		for _, m := range prefixedCommit.FindAllStringSubmatch(text, -1) {
			tok := strings.ToLower(m[1])
			if looksLikeCommitPrefix(tok) {
				return tok
			}
		}
	}
	return ""
}

func looksLikeCommitPrefix(tok string) bool {
	if len(tok) == 40 {
		return true
	}
	hasDigit, hasAlpha := false, false
	for _, r := range tok {
		if r >= '0' && r <= '9' {
			hasDigit = true
		} else if r >= 'a' && r <= 'f' {
			hasAlpha = true
		}
	}
	return hasDigit && hasAlpha
}

func hasWordPrefix(s, word string) bool {
	if !strings.HasPrefix(s, word) {
		return false
	}
	if len(s) == len(word) {
		return true
	}
	switch s[len(word)] {
	case ' ', '\t', ':', ',', '.', '!', '/', '-', '(':
		return true
	default:
		return false
	}
}

func reviewCommitMatchesHead(commit, head string) bool {
	if commit == "" || head == "" {
		return false
	}
	commit = strings.ToLower(commit)
	head = strings.ToLower(head)
	return commit == head || (len(commit) >= 7 && len(commit) < len(head) && strings.HasPrefix(head, commit))
}
