package board

import (
	"fmt"
	"iter"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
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
		if !boardcontract.IsValidReviewVerdict(round.verdict.verdict) || round.verdict.verdict == boardcontract.ReviewVerdictTransferred {
			continue
		}
		if latest.verdict.responseID == "" || round.verdict.newerThan(latest.verdict) {
			latest = round
		}
		if round.verdict.verdict == boardcontract.ReviewVerdictChangesRequested {
			count++
		}
	}
	return latest, count, latest.verdict.verdict == boardcontract.ReviewVerdictChangesRequested && count >= 3
}

// recordVerdict keeps the latest verdict for each seat and exact commit.
func (r *amqPRReview) recordVerdict(observation amqReviewObservation) {
	if !boardcontract.IsValidReviewVerdict(observation.verdict.verdict) {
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
		if latest.verdict.verdict == boardcontract.ReviewVerdictTransferred {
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
		if v.verdict == boardcontract.ReviewVerdictGo {
			return true
		}
	}
	return false
}

func (r amqPRReview) changesRequested() bool {
	for _, v := range r.bySeat {
		if v.verdict == boardcontract.ReviewVerdictChangesRequested || v.verdict == boardcontract.ReviewVerdictHold {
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
	for key := range s.reviewResponseKeys(byRef, byNumber) {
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
		// Canonicalize the head once at admission: a short or malformed token is
		// rejected here so map keys and comparisons below only ever see a full
		// canonical object id (or an empty unknown). Structured verdict and
		// handoff commits are already strict wire form; prose tokens are
		// canonicalized by extractCommitToken.
		if commit != "" {
			id, err := format.ParseCommitID(commit)
			if err != nil {
				continue
			}
			commit = id.String()
		}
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
	requests  map[uint32]watchPRCandidates
	responses map[uint32]watchReviewRef
}

// watchPRCandidates retains the structured pull_request binding separately from
// every prose-named PR so compact admission stays a conservative prefilter: a
// response's prose never masks its parent's authoritative structured binding,
// and a prose mention of a closed PR never displaces a later open one. Final
// precedence is decided by matchReviewResponsePRs on the full messages.
type watchPRCandidates struct {
	structured string
	prose      []string
}

// bound reports whether any candidate resolves to a current open PR. A full ref
// id matches directly; a "#N" marker resolves through the number index only
// when it names exactly one open PR, matching full projection's ambiguity rule.
func (c watchPRCandidates) bound(prs map[string]*openPRTarget, byNumber map[int][]string) bool {
	if c.structured != "" {
		if _, ok := prs[c.structured]; ok {
			return true
		}
	}
	for _, p := range c.prose {
		ref := p
		if strings.HasPrefix(ref, "#") {
			n, err := strconv.Atoi(ref[1:])
			if err != nil || len(byNumber[n]) != 1 {
				continue
			}
			ref = byNumber[n][0]
		}
		if _, ok := prs[ref]; ok {
			return true
		}
	}
	return false
}

type watchReviewRef struct {
	commit, parentID string
	prs              watchPRCandidates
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
	parentCommit, _, _ := boardcontract.ParseHandoffCommit(m.Context)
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
	prRef, explicitPR := parseHandoffPullRequestRef(m.Context)
	// Retain the structured pull_request binding and every prose-named PR as
	// separate candidates, at admission time when the full message text is still
	// available. Keeping them separate means a response's prose never masks an
	// authoritative parent binding, and a closed-PR prose mention never displaces
	// a later open one.
	prose := extractProsePRRefs(m.Subject, strings.Join(m.Refs, " "), firstNonEmptyLine(m.Body, summary))
	candidates := watchPRCandidates{structured: strings.ToLower(prRef), prose: prose}
	if !explicitPR {
		candidates.structured = ""
	}
	if (candidates.structured != "" || len(candidates.prose) > 0) && m.Kind != format.KindReviewResponse {
		if x.requests == nil {
			x.requests = make(map[uint32]watchPRCandidates)
		}
		x.requests[slot] = candidates
	} else {
		delete(x.requests, slot)
	}
	delete(x.responses, slot)
	if m.Kind != format.KindReviewResponse {
		return
	}
	ref := watchReviewRef{commit: textCommit, prs: candidates}
	if v, ok, err := boardcontract.ParseReviewVerdict(m.Context); err == nil && ok {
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

func (s Snapshot) reviewResponseKeys(prs map[string]*openPRTarget, byNumber map[int][]string) iter.Seq[string] {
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
				parentCommit := ""
				var parentPRs watchPRCandidates
				if hasParent {
					parentCommit = index.parents[parentSlot]
					parentPRs = index.requests[parentSlot]
				}
				// Conservative prefilter: admit when the response's own candidates or
				// its parent's candidates independently resolve to a current open PR,
				// or a commit matches. Response prose never masks the parent binding.
				bound := ref.prs.bound(prs, byNumber) || parentPRs.bound(prs, byNumber)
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
)

// extractProsePRRefs returns every pull-request reference named in the given
// texts, deduplicated and in first-seen order. An explicit GitHub URL or
// owner/repo#N yields the full ref id ("github.com/owner/repo#N"); a bare "#N"
// yields the "#N" marker form, which the caller resolves against the open-PR
// number index. Returning all candidates — not just the first — keeps compact
// admission a conservative prefilter: a prose mention of a closed PR never
// displaces a later open one. The compact watch index retains these at
// admission time, when the full message text is still available, so a later
// head change does not drop the prior reviewer route.
func extractProsePRRefs(texts ...string) []string {
	var out []string
	seen := make(map[string]bool)
	add := func(ref string) {
		if !seen[ref] {
			seen[ref] = true
			out = append(out, ref)
		}
	}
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
			add("#" + m[1])
		}
	}
	return out
}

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
	if v, ok, err := boardcontract.ParseReviewVerdict(msg.Context); err == nil && ok {
		return v.Verdict, v.Commit
	}
	line := firstNonEmptyLine(msg.Body, derived.Summary)
	// A structured parent handoff is authoritative for the head and short-circuits
	// prose extraction entirely: a valid structured verdict wins first, then a
	// valid structured parent, and only an unbound reply resolves its head from
	// prose. A stale structured parent stays stale (it is never overridden by
	// current-head prose), and a current structured parent needs no SHA in prose.
	if hasParent {
		if c, ok, err := boardcontract.ParseHandoffCommit(parent.Context); err == nil && ok {
			commit = c
			return finishAMQVerdict(msg, line, commit)
		}
	}
	// Unbound reply: classify the reply body line first. A full id is the head;
	// an explicit but short/unresolved token is an unknown head that must not
	// inherit anything; only an absent reference falls back to the (quoted)
	// subject and then the parent prose. The quoted subject may itself carry a
	// full head, so it is consulted only when the body names no commit.
	switch classifyCommitRef(line) {
	case commitRefFull:
		commit = extractCommitToken(line)
	case commitRefUnresolved:
		commit = ""
	default: // absent from the body: consult the reply subject, then parent prose.
		switch classifyCommitRef(msg.Subject) {
		case commitRefFull:
			commit = extractCommitToken(msg.Subject)
		case commitRefUnresolved:
			commit = ""
		default:
			if hasParent {
				commit = extractCommitToken(parent.Subject, firstNonEmptyLine(parent.Body, parentDerived.Summary))
			}
		}
	}
	return finishAMQVerdict(msg, line, commit)
}

// finishAMQVerdict resolves the verdict label for a response whose commit head
// has already been determined by extractAMQReviewVerdict.
func finishAMQVerdict(msg Message, line, head string) (verdict, commit string) {
	commit = head
	for _, label := range msg.Labels {
		switch strings.ToLower(strings.TrimSpace(label)) {
		case boardcontract.ReviewVerdictChangesRequested, "changes-requested":
			return boardcontract.ReviewVerdictChangesRequested, commit
		case boardcontract.ReviewVerdictHold:
			return boardcontract.ReviewVerdictHold, commit
		case boardcontract.ReviewVerdictGo:
			verdict = boardcontract.ReviewVerdictGo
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
	case hasWordPrefix(lower, boardcontract.ReviewVerdictGo):
		return boardcontract.ReviewVerdictGo, commit
	case hasWordPrefix(lower, boardcontract.ReviewVerdictHold):
		return boardcontract.ReviewVerdictHold, commit
	case hasWordPrefix(lower, "changes requested"),
		hasWordPrefix(lower, boardcontract.ReviewVerdictChangesRequested),
		hasWordPrefix(lower, "no-go"),
		hasWordPrefix(lower, "nogo"):
		return boardcontract.ReviewVerdictChangesRequested, commit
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

// extractCommitToken returns the first full 40- or 64-hex commit id in the
// text. A short token is not a full commit id and yields "": a short prose
// reference is an unknown head, never a distinct historical commit, so it must
// not be indexed or promoted. Tokens are parsed as whole alphanumeric spans, so
// a 64-hex id is matched whole and an id embedded in a longer token
// ("<full>xyz") is not treated as a clean full id.
func extractCommitToken(texts ...string) string {
	for _, text := range texts {
		for _, tok := range alphanumericSpans(text) {
			if tok.prRef {
				continue
			}
			if id, ok := fullSpanCommitID(tok.text); ok {
				return id
			}
		}
	}
	return ""
}

// alphanumericSpans splits text into maximal runs of ASCII letters and digits,
// recording whether each span is immediately preceded by '#' (a PR or issue
// reference). Parsing whole spans with their boundaries avoids both consuming a
// shared separator between two tokens and matching an id embedded in a longer
// token.
type alphanumericSpan struct {
	text  string
	prRef bool // immediately preceded by '#', e.g. "#2088"
}

func alphanumericSpans(text string) []alphanumericSpan {
	var spans []alphanumericSpan
	i := 0
	for i < len(text) {
		c := text[i]
		if !isASCIIAlnum(c) {
			i++
			continue
		}
		start := i
		for i < len(text) && isASCIIAlnum(text[i]) {
			i++
		}
		spans = append(spans, alphanumericSpan{
			text:  text[start:i],
			prRef: start > 0 && text[start-1] == '#',
		})
	}
	return spans
}

func isASCIIAlnum(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isHexString(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isDigit := c >= '0' && c <= '9'
		isLowerHex := c >= 'a' && c <= 'f'
		isUpperHex := c >= 'A' && c <= 'F'
		if !isDigit && !isLowerHex && !isUpperHex {
			return false
		}
	}
	return true
}

// fullSpanCommitID reports whether the whole span is exactly a full 40- or
// 64-hex commit id and returns its canonical form.
func fullSpanCommitID(span string) (string, bool) {
	if len(span) != 40 && len(span) != 64 {
		return "", false
	}
	if !isHexString(span) {
		return "", false
	}
	id, err := format.ParseCommitID(span)
	if err != nil {
		return "", false
	}
	return id.String(), true
}

// commitRefKind classifies how a text references a commit id.
type commitRefKind int

const (
	// commitRefAbsent: the text names no commit id at all.
	commitRefAbsent commitRefKind = iota
	// commitRefFull: the text carries a full 40- or 64-hex object id.
	commitRefFull
	// commitRefUnresolved: the text explicitly references a short or otherwise
	// non-full token, which is an unknown head rather than a full object id.
	commitRefUnresolved
)

// classifyCommitRef reports how the text references a commit, parsing whole
// alphanumeric tokens. A span that is exactly a full 40/64-hex object id is a
// full reference. A span immediately preceded by '#' is a PR or issue reference
// and is skipped (it is not a commit). Any other hex span of 4-64 chars —
// including a pure-decimal abbreviated id such as "60941537359" — is an
// explicit but unresolved (short) reference, and a longer alphanumeric span
// that begins with a full object id but carries extra characters
// ("<full>xyz") is a malformed explicit target, also unresolved. Inheritance is
// allowed only on unambiguous absence (no commit-like token at all, e.g. a
// plain verdict word or a lone PR reference).
func classifyCommitRef(text string) commitRefKind {
	if text == "" {
		return commitRefAbsent
	}
	kind := commitRefAbsent
	for _, tok := range alphanumericSpans(text) {
		if tok.prRef {
			continue
		}
		if _, ok := fullSpanCommitID(tok.text); ok {
			return commitRefFull
		}
		span := tok.text
		switch {
		case len(span) >= 4 && len(span) <= 64 && isHexString(span):
			// A short (possibly pure-decimal) hex token: an abbreviated id.
			kind = commitRefUnresolved
		case len(span) > 40 && (hasHexPrefix(span, 40) || hasHexPrefix(span, 64)):
			// A full id with extra characters appended: a malformed target.
			kind = commitRefUnresolved
		}
	}
	return kind
}

// hasHexPrefix reports whether the first n characters of s are all hex and the
// span is longer than n (so a full id is embedded but not the whole token).
func hasHexPrefix(s string, n int) bool {
	return len(s) > n && isHexString(s[:n])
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

// reviewCommitMatchesHead reports whether commit is exactly the head object id.
// Both sides are parsed as full CommitIDs; a short or malformed token is not a
// valid CommitID and never matches, so a stale short prose token can no longer
// be promoted to the current head by a prefix collision. Comparison is exact
// and length-aware: a 40-hex head never matches a 64-hex id with the same
// prefix.
func reviewCommitMatchesHead(commit, head string) bool {
	return format.CommitIDsEqual(commit, head)
}
