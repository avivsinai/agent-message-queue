package board

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// A request is a recorded message of a request kind. The board keeps the
// message itself (a fact) and what it observed about later messages (derived
// for each view, never stored).
// RequestWindow is how long a request is Recent, from its recorded creation
// time. Age only partitions the view; it never completes a request.
const RequestWindow = 14 * 24 * time.Hour

// Request age partitions.
const (
	RequestRecent  = "recent"
	RequestOlder   = "older"
	RequestUndated = "undated"
)

func isRequestKind(kind string) bool {
	return kind == "todo" || kind == "question" || kind == "review_request"
}

// Participant is a scoped identity. An empty Project is this project; an
// empty Session is the base root.
type Participant = boardcontract.Participant

// RequestProgress is the latest nonclosing status reply from one scoped
// recipient referencing the request opener directly. It is a progress handback
// only: it never closes the request or changes tracker state.
type RequestProgress struct {
	Deviation bool        `json:"deviation,omitempty"`
	MessageID string      `json:"message_id"`
	Seat      Participant `json:"seat"`
	Created   time.Time   `json:"created,omitzero"`
	Summary   string      `json:"summary,omitempty"`
	Read      *Action     `json:"read,omitempty"`
}

// RequestRecipient is one addressee and what was observed from it. Session
// is meaningful only when Scoped. LaterAssessed is false when the thread,
// the request time, or the recipient scope is missing: later messages were
// not looked for, so their absence says nothing.
type RequestRecipient struct {
	Handle            string           `json:"handle"`
	Session           string           `json:"session,omitempty"`
	Scoped            bool             `json:"scoped"`
	LaterAssessed     bool             `json:"later_assessed"`
	DirectReplies     []string         `json:"direct_replies"`
	LaterMessageCount int              `json:"later_message_count"`
	Verdict           *ReviewVerdict   `json:"verdict,omitempty"`
	LatestProgress    *RequestProgress `json:"latest_progress,omitempty"`
}

func (r RequestRecipient) participant() Participant {
	return Participant{Session: r.Session, Handle: r.Handle}
}

// unreplied reports a scoped recipient with no direct reply observed.
func (r RequestRecipient) unreplied() bool { return r.Scoped && len(r.DirectReplies) == 0 }

// RequestTask is a task the owner bound to the request: an owner attachment
// or an adopted suggestion. Its state is the tracker's, not the request's.
type RequestTask struct {
	TaskID    string `json:"task_id"`
	Title     string `json:"title"`
	State     State  `json:"recorded_state,omitempty"`
	Cancelled bool   `json:"owner_cancelled,omitempty"`
	Binding   string `json:"binding"`
}

const (
	ObligationOpen    = "open"
	ObligationClosed  = "closed"
	ObligationExpired = "expired"
	ObligationUnknown = "unknown"
)

// RequestRef identifies the successor request and its local read command.
type RequestRef struct {
	ID      string  `json:"id"`
	Subject string  `json:"subject"`
	Read    *Action `json:"read,omitempty"`
}

// Request is one request message and its observed replies.
type Request struct {
	ReplacedBy *RequestRef        `json:"replaced_by,omitempty"`
	Message    Message            `json:"message"`
	Summary    string             `json:"summary,omitempty"`
	Age        string             `json:"age"`
	Sender     *Participant       `json:"sender,omitempty"`
	Recipients []RequestRecipient `json:"recipients"`
	// NoDirectReply is set when some scoped recipient sent no direct reply.
	// It does not mean the request is unfinished.
	NoDirectReply   bool      `json:"no_direct_reply"`
	ReplyBy         time.Time `json:"reply_by,omitzero"`
	Open            bool      `json:"open"`
	ObligationState string    `json:"obligation_state,omitempty"`
	// StaleResolved is an exact tracker-observed fact, not prose inference.
	// SettleBy identifies every recipient whose obligation remains open.
	StaleResolved  bool          `json:"stale_resolved,omitempty"`
	SettleBy       []Participant `json:"settle_by,omitempty"`
	SettleCommand  string        `json:"settle_command,omitempty"`
	SettleReason   string        `json:"settle_reason,omitempty"`
	Settlement     *Settlement   `json:"settlement,omitempty"`
	Ruling         bool          `json:"ruling,omitempty"`
	Tasks          []RequestTask `json:"tasks,omitempty"`
	EvidenceDigest string        `json:"evidence_digest"`
	// read retains the executable private route for HTML after Message is public.
	read *Action
}

// RequestCoverage is the AMQ history coverage the observations rest on.
// Complete and Omitted are structured facts; Detail is their wording and
// is never part of an evidence digest.
type RequestCoverage struct {
	Complete bool   `json:"complete"`
	Omitted  int    `json:"omitted"`
	Detail   string `json:"detail,omitempty"`
}

// RequestView is every request outside owner dismissal and cancellation,
// partitioned by age. NoDirectReply is the Recent headline; a request
// whose recipient scope is unknown is counted in UnknownScope instead.
type RequestView struct {
	Recent        []Request       `json:"recent"`
	Older         []Request       `json:"older"`
	Undated       []Request       `json:"undated"`
	NoDirectReply int             `json:"recent_no_direct_reply"`
	UnknownScope  int             `json:"recent_unknown_scope"`
	Coverage      RequestCoverage `json:"coverage"`
}

// requestIndex holds the lookups every request projection needs.
type requestIndex struct {
	s         Snapshot
	project   string
	coverage  RequestCoverage
	byID      map[string][]string // namespace#id -> keys
	byThread  map[string][]string // namespace#thread -> keys
	lastRef   map[string][]string // namespace#id -> keys whose last ref is id
	envelopes map[string]Message  // retained, immutable evidence for notice joins
	referrer  map[string][]string // namespace#id -> keys that ref id
	tasks     map[string][]RequestTask
	// These maps belong to a single projection, including when the request index is shared.
	threads map[string]*requestThread
	encoded map[string][]byte
	// Memos of per-message derivations; an index is used by one goroutine.
	senders        map[string]senderMemo
	times          map[string]timeMemo
	memo           *RequestMemo
	identities     projectIdentityCache
	cacheEnvelopes bool
}

type senderMemo struct {
	p  Participant
	ok bool
}

type timeMemo struct {
	t  time.Time
	ok bool
}

func (x requestIndex) senderOfKey(key string) (Participant, bool) {
	if r, hit := x.senders[key]; hit {
		return r.p, r.ok
	}
	p, ok := x.senderOf(x.s.Messages[key])
	x.senders[key] = senderMemo{p, ok}
	return p, ok
}

func (x requestIndex) timeOfKey(key string) (time.Time, bool) {
	if r, hit := x.times[key]; hit {
		return r.t, r.ok
	}
	t, ok := messageTime(x.s.Messages[key])
	x.times[key] = timeMemo{t, ok}
	return t, ok
}

func newNoticeRequestIndex(s Snapshot) requestIndex {
	x := requestIndex{s: s, project: s.configuredProject(), lastRef: map[string][]string{}, senders: map[string]senderMemo{}, times: map[string]timeMemo{}}
	for key, m := range s.Messages {
		if n := len(m.Refs); n > 0 && m.Refs[n-1] != "" {
			x.lastRef[m.Namespace+"#"+m.Refs[n-1]] = append(x.lastRef[m.Namespace+"#"+m.Refs[n-1]], key)
		}
	}
	return x
}

func bindingOrder(binding string) int {
	switch binding {
	case "owner attachment":
		return 0
	case "owner-adopted suggestion":
		return 1
	default:
		return 2
	}
}

func newRequestIndex(s Snapshot) requestIndex {
	x := requestIndex{s: s, byID: map[string][]string{}, byThread: map[string][]string{}, lastRef: map[string][]string{}, referrer: map[string][]string{}, tasks: map[string][]RequestTask{}, senders: map[string]senderMemo{}, times: map[string]timeMemo{}}
	bind := func(id, key, binding string) {
		task := s.Tasks[id]
		for _, t := range x.tasks[key] {
			if t.TaskID == id && t.Binding == binding {
				return
			}
		}
		x.tasks[key] = append(x.tasks[key], RequestTask{TaskID: id, Title: task.Title, State: task.Fact.State, Cancelled: task.Cancelled, Binding: binding})
	}
	for _, nr := range s.Input.Results {
		if nr.Name == "amq" && nr.Result.AMQ != nil {
			x.project = nr.Result.AMQ.Project
		}
		if nr.Name == "amq-history" {
			c := nr.Result.Coverage
			x.coverage = RequestCoverage{Complete: nr.Result.Status == StatusOK && !c.Partial(), Omitted: c.Truncated + c.Skipped + c.Unresolved, Detail: c.Detail}
			if nr.Result.Status != StatusOK && x.coverage.Detail == "" {
				x.coverage.Detail = "AMQ history " + string(nr.Result.Status)
			}
		}
	}
	keys := make([]string, 0, len(s.Messages))
	for key := range s.Messages {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	x.envelopes = make(map[string]Message, len(s.Messages))
	for _, key := range keys {
		m := x.envelope(key)
		x.byID[m.Namespace+"#"+m.ID] = append(x.byID[m.Namespace+"#"+m.ID], key)
		if m.Thread != "" {
			x.byThread[m.Namespace+"#"+m.Thread] = append(x.byThread[m.Namespace+"#"+m.Thread], key)
		}
		seen := map[string]bool{}
		for _, ref := range m.Refs {
			if ref != "" && !seen[ref] {
				seen[ref] = true
				x.referrer[m.Namespace+"#"+ref] = append(x.referrer[m.Namespace+"#"+ref], key)
			}
		}
		if n := len(m.Refs); n > 0 && m.Refs[n-1] != "" {
			x.lastRef[m.Namespace+"#"+m.Refs[n-1]] = append(x.lastRef[m.Namespace+"#"+m.Refs[n-1]], key)
		}
	}
	ids := make([]string, 0, len(s.Tasks))
	tasksByRef := make(map[string][]string)
	// bareBeadRefs maps a bare bead item id to local tasks. AMQ handoffs and
	// dispatches carry the bare item id (for example agent-message-queue-t6og)
	// as context.task_ref, while the task's alias is the fully-qualified
	// beads:<namespace>:<item-id>. A bare ref names a task in the sender's own
	// project, so it is consulted only for local requests; a foreign request
	// must never bind a local task through it. Two active local beads stores
	// holding the same item id both map here, which keeps the bare ref ambiguous
	// rather than picking the wrong task. Retirement is per-alias, not per-task:
	// a task can hold a current authority and a retired secondary bead, or a
	// retired authority and a current secondary bead, so the Missing flag of the
	// specific alias's fact (s.Facts[alias].Missing) decides whether that alias
	// actively holds the item id. An active alias must not be made ambiguous by
	// a retired alias for the same item id; but a bare id held only by retired
	// aliases is still historical evidence, so it resolves to them (one binds,
	// several stay ambiguous). Active aliases win over retired ones.
	bareBeadRefs := make(map[string][]string)
	retiredBeadRefs := make(map[string][]string)
	for id, task := range s.Tasks {
		if task.RedirectTo == "" {
			ids = append(ids, id)
			tasksByRef[id] = append(tasksByRef[id], id)
			tasksByRef[task.Authority] = append(tasksByRef[task.Authority], id)
			for _, alias := range task.Aliases {
				tasksByRef[alias] = append(tasksByRef[alias], id)
				if bare, ok := bareBeadItemID(alias); ok {
					if s.Facts[alias].Missing {
						retiredBeadRefs[bare] = append(retiredBeadRefs[bare], id)
					} else {
						bareBeadRefs[bare] = append(bareBeadRefs[bare], id)
					}
				}
			}
		}
	}
	sort.Strings(ids)
	contextRefs := make(map[string][]string)
	for key, m := range s.Messages {
		ref, ok, _ := format.ParseTaskRef(m.Context)
		if !ok {
			continue
		}
		bound := tasksByRef[ref]
		if m.FromProject == "" && m.ReplyProject == "" {
			active := bareBeadRefs[ref]
			if len(active) == 0 {
				// No active task holds this bare id; fall back to retired
				// (historical) tasks so a lone historical task still binds.
				active = retiredBeadRefs[ref]
			}
			bound = append(bound, active...)
		}
		contextRefs[key] = bound
	}
	for _, id := range ids {
		task := s.Tasks[id]
		for _, key := range task.Attachments {
			bind(id, key, "owner attachment")
		}
		for _, b := range task.ModelAttachments {
			bind(id, b.Unit.MessageKey, "owner-adopted suggestion")
		}
	}
	for key, taskIDs := range contextRefs {
		for _, id := range taskIDs {
			bind(id, key, "context.task_ref")
		}
	}
	for key := range x.tasks {
		sort.SliceStable(x.tasks[key], func(i, j int) bool {
			a, b := x.tasks[key][i], x.tasks[key][j]
			if a.TaskID != b.TaskID {
				return a.TaskID < b.TaskID
			}
			return bindingOrder(a.Binding) < bindingOrder(b.Binding)
		})
	}
	return x
}

// rootOf scopes handle to the one copy root of m whose recorded agents name
// it, skipping the session in skip when set. No match or several matches is
// unknown: a copy location alone never proves where a party lives.
func rootOf(m Message, handle string, skip *string) (string, bool) {
	session, found := "", 0
	seen := map[string]bool{}
	for _, c := range m.Copies {
		if seen[c.Session] || skip != nil && c.Session == *skip || !slices.Contains(c.Agents, handle) {
			continue
		}
		seen[c.Session] = true
		session, found = c.Session, found+1
	}
	return session, found == 1
}

// MessageSender returns the sender scope using the same routing evidence as
// request attribution. A recipient copy's session is not sender evidence.
func (s Snapshot) MessageSender(m Message) (Participant, bool) {
	return requestIndex{s: s, project: s.configuredProject()}.senderOf(m)
}

// senderOf is the sender's scope. AMQ stamps reply_to (handle@session) on a
// send from a session to another root and reply_project on a cross-project
// send; otherwise the sender is the agent of the one copy root that names it.
func (x requestIndex) senderOf(m Message) (Participant, bool) {
	if m.From == "" {
		return Participant{}, false
	}
	_, session, routed := strings.Cut(m.ReplyTo, "@")
	if m.ReplyProject != "" {
		if x.project == "" {
			return Participant{}, false
		}
		if m.ReplyProject != x.project {
			return Participant{Project: m.ReplyProject, Session: session, Handle: m.From}, true
		}
	}
	if routed {
		return Participant{Session: session, Handle: m.From}, true
	}
	if session, ok := rootOf(m, m.From, nil); ok {
		return Participant{Session: session, Handle: m.From}, true
	}
	return Participant{}, false
}

// recipientOf scopes one addressee of m to the copy root that names it,
// outside the sender's routed session. An addressee in another project is
// unknown.
func (x requestIndex) recipientOf(m Message, handle string) (string, bool) {
	if m.ReplyProject != "" && (x.project == "" || m.ReplyProject == x.project) {
		return "", false
	}
	var skip *string
	if _, session, routed := strings.Cut(m.ReplyTo, "@"); routed && m.ReplyProject == "" {
		skip = &session
	}
	return rootOf(m, handle, skip)
}

func messageTime(m Message) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339Nano, m.Created)
	return t, err == nil
}

// request derives one request's observations, evidence digest and current
// opinions.
func (x requestIndex) request(key string, now time.Time) Request {
	m := x.s.messageEnvelope(key)
	summary := x.s.messageSummary(key)
	m.Derived = nil
	r := Request{Message: m, Summary: summary, Age: RequestUndated, Recipients: []RequestRecipient{}, Tasks: x.tasks[key], Ruling: slices.Contains(m.Labels, "ruling")}
	r.ReplyBy = replyTime(m)
	created, dated := messageTime(m)
	if dated && !created.After(now) {
		r.Age = RequestOlder
		if !created.Before(now.Add(-RequestWindow)) {
			r.Age = RequestRecent
		}
	}
	if sender, ok := x.senderOf(m); ok {
		r.Sender = &sender
	}
	seen := map[string]bool{}
	for _, handle := range m.To {
		if handle == "" || seen[handle] {
			continue
		}
		seen[handle] = true
		session, scoped := x.recipientOf(m, handle)
		rec := RequestRecipient{Handle: handle, Scoped: scoped, DirectReplies: []string{}}
		if scoped {
			rec.Session = session
			rec.DirectReplies = x.directReplies(m, rec.participant())
			rec.Verdict = x.resolveRecipientVerdict(m, r.Sender, rec)
			rec.LatestProgress = x.resolveRecipientProgress(m, rec)
		}
		rec.LaterAssessed = scoped && dated && m.Thread != ""
		if rec.LaterAssessed {
			thread := x.thread(m)
			rec.LaterMessageCount = thread.laterMessageCount(rec.participant(), created)
		}
		r.NoDirectReply = r.NoDirectReply || rec.unreplied()
		r.Recipients = append(r.Recipients, rec)
	}
	return r
}

// Keys in a thread are in evidence-digest order. Most histories also put
// creation times in order. Imported, undated and out-of-order mail retains
// key order and uses individual time comparisons.
type requestThread struct {
	rows     []timedKey
	ordered  bool
	bySender map[Participant][]timedKey
}

type timedKey struct {
	key   string
	time  time.Time
	dated bool
}

func (x requestIndex) thread(m Message) *requestThread {
	id := m.Namespace + "#" + m.Thread
	if t := x.threads[id]; t != nil {
		return t
	}
	t := &requestThread{ordered: true, bySender: map[Participant][]timedKey{}}
	for _, key := range x.byThread[id] {
		at, ok := x.timeOfKey(key)
		if !ok || len(t.rows) > 0 && at.Before(t.rows[len(t.rows)-1].time) {
			t.ordered = false
		}
		row := timedKey{key, at, ok}
		t.rows = append(t.rows, row)
		if sender, scoped := x.senderOfKey(key); scoped && ok {
			t.bySender[sender] = append(t.bySender[sender], row)
		}
	}
	x.threads[id] = t
	return t
}

// laterMessageCount counts the participant's messages in this thread after
// the given time. A count needs no per-recipient list of keys.
func (t *requestThread) laterMessageCount(sender Participant, after time.Time) int {
	rows := t.bySender[sender]
	if t.ordered {
		return len(rows) - sort.Search(len(rows), func(i int) bool { return rows[i].time.After(after) })
	}
	count := 0
	for _, row := range rows {
		if row.time.After(after) {
			count++
		}
	}
	return count
}

// encodedEvidence is the canonical v1 JSON for one message plus its array separator.
func (x requestIndex) encodedEvidence(key string) []byte {
	if data := x.encoded[key]; data != nil {
		return data
	}
	sender, ok := x.senderOfKey(key)
	data, _ := json.Marshal(struct {
		Key, Hash string
		Sender    Participant
		Scoped    bool
	}{key, x.s.Messages[key].EvidenceHash, sender, ok})
	data = append(data, ',')
	x.encoded[key] = data
	return data
}

// digest merges the request, its parent and referrers with the eligible
// thread suffix. Both inputs are in key order, as required by the v1 digest.
func (x requestIndex) digest(r Request) string {
	m := r.Message
	extra := []string{m.Key}
	if r.ReplacedBy != nil {
		extra = append(extra, x.byID[m.Namespace+"#"+r.ReplacedBy.ID]...)
	}
	if n := len(m.Refs); n > 0 {
		extra = append(extra, x.byID[m.Namespace+"#"+m.Refs[n-1]]...)
	}
	// Direct replies already appear in the referrer index.
	extra = append(extra, x.referrer[m.Namespace+"#"+m.ID]...)
	slices.Sort(extra)
	extra = slices.Compact(extra)
	h := sha256.New()
	h.Write([]byte(`{"Schema":"amq/board-request-evidence/v1","Messages":[`))
	// Delay the last row to omit its trailing comma.
	var previous []byte
	write := func(key string) {
		if previous != nil {
			h.Write(previous)
		}
		previous = x.encodedEvidence(key)
	}
	if m.Thread != "" {
		t := x.thread(m)
		rows := t.rows
		at, dated := x.timeOfKey(m.Key)
		if dated && t.ordered {
			rows = rows[sort.Search(len(rows), func(i int) bool { return !rows[i].time.Before(at) }):]
		}
		for _, row := range rows {
			if !t.ordered && dated && row.dated && row.time.Before(at) {
				continue
			}
			for len(extra) > 0 && extra[0] < row.key {
				write(extra[0])
				extra = extra[1:]
			}
			if len(extra) > 0 && extra[0] == row.key {
				extra = extra[1:]
			}
			write(row.key)
		}
	}
	for _, key := range extra {
		write(key)
	}
	h.Write(previous[:len(previous)-1])
	h.Write([]byte("],"))
	type scope struct {
		Handle, Session string
		Scoped          bool
	}
	var recipients []scope
	for _, rec := range r.Recipients {
		recipients = append(recipients, scope{rec.Handle, rec.Session, rec.Scoped})
	}
	type task struct {
		ID, Binding string
		State       State
		Cancelled   bool
	}
	var tasks []task
	for _, t := range r.Tasks {
		tasks = append(tasks, task{t.TaskID, t.Binding, t.State, t.Cancelled})
	}
	tail, _ := json.Marshal(struct {
		Recipients []scope
		Tasks      []task
		Dismissed  bool
		Cancelled  bool
		Complete   bool
		Omitted    int
	}{recipients, tasks, x.s.Dismissed[m.Key], x.s.ActionCancelled[m.Key], x.coverage.Complete, x.coverage.Omitted})
	h.Write(tail[1:])
	rawDigest := hex.EncodeToString(h.Sum(nil))
	for key, message := range x.s.Messages {
		if filepath.IsAbs(key) || filepath.IsAbs(message.Namespace) || filepath.IsAbs(message.Root) {
			return publicRequestEvidenceDigest(x.s.labelKey, rawDigest)
		}
	}
	return rawDigest
}

// Bare task references belong to the sender's project. Only a local request
// can use this snapshot's verified Beads status as evidence of closure.
// A request also links a bead when its subject, labels, or thread name
// mention one: handoffs written before context.task_ref existed (and manual
// dispatches) carry only that mention, and an unsettled thread otherwise
// nags its seat forever after the bead closed.
func (s Snapshot) closedRequestBead(m Message) string {
	if m.FromProject != "" || m.ReplyProject != "" || m.ContextError != "" {
		return ""
	}
	var statuses map[string]string
	for _, nr := range s.Input.Results {
		if nr.Name == "beads" && nr.Result.Status == StatusOK && !nr.Result.Coverage.Partial() {
			statuses = nr.Result.BeadIDs
		}
	}
	// An explicit task_ref is authoritative: malformed or open work must not
	// borrow a closed state from incidental subject, thread, or label text.
	if ref, present, err := format.ParseTaskRef(m.Context); present {
		if err == nil && statuses[ref] == "closed" {
			return ref
		}
		return ""
	}
	texts := append([]string{m.Subject, m.Thread}, m.Labels...)
	var closed string
	for _, text := range texts {
		for _, tok := range BeadTokens(text) {
			for _, cand := range BeadCandidates(tok) {
				status, known := statuses[cand]
				if !known {
					continue
				}
				// The longest candidate owns the mention: a closed parent
				// cannot hide its open child. Exactly one distinct closed bead
				// may suppress silence; multiple beads require a human ruling.
				if status != "closed" || (closed != "" && closed != cand) {
					return ""
				}
				closed = cand
				break
			}
		}
	}
	return closed
}

func settledRequestReason(x requestIndex, r Request, mergedIdx mergedReviewIndex) (string, bool) {
	if mergedPR, headBound, matched := mergedIdx.match(r.Message); matched {
		return formatMergedReviewReason(mergedPR), true
	} else if headBound {
		return "", false
	}
	for _, binding := range r.Tasks {
		if binding.State != StateDone {
			continue
		}
		title := binding.Title
		if title == "" {
			title = binding.TaskID
		}
		return title + " done", false
	}
	for _, binding := range r.Tasks {
		task, ok := x.s.Tasks[binding.TaskID]
		if !ok {
			continue
		}
		for _, alias := range append([]string{task.Authority}, task.Aliases...) {
			if fact, ok := x.s.Facts[alias]; ok && fact.Fact.State == StateDone {
				return alias + " done or merged", false
			}
		}
	}
	if bead := x.s.closedRequestBead(r.Message); bead != "" {
		return bead + " closed", false
	}
	return "", false
}

func settledParticipants(rows []*thread.Obligation) []Participant {
	var result []Participant
	for _, ob := range rows {
		if unresolvedObligation(ob) {
			result = append(result, Participant{Project: ob.Owner.Project, Session: ob.Owner.Session, Handle: ob.Owner.Handle})
		}
	}
	return result
}

// Settlement is the precise reply that closes only this resolved request.
// The board selects it; the AMQ CLI executes the same reply reducer as the
// printed command, rather than settling unrelated requests on its thread.
type Settlement = boardcontract.Settlement

// SettledReplyBody is the body carried by the board's exact settlement reply.
func SettledReplyBody() string { return boardcontract.SettledReplyBody() }

var settledRequestBody = boardcontract.SettledReplyBody()

// settleCommand emits one exact passive reply, never thread settle: the
// latter would close every unrelated still-active todo on the same thread.
// Every unresolved recipient is identified; the command exists only for one.
func settleCommand(obligations []*thread.Obligation, m Message, mergedReview bool) (string, *Settlement) {
	if len(settledParticipants(obligations)) != 1 || len(m.Copies) != 1 || m.Copies[0].Root == "" {
		return "", nil
	}
	copy := m.Copies[0]
	for _, ob := range obligations {
		if !unresolvedObligation(ob) || ob.Opener.ID != m.ID ||
			ob.Requester.Project != ob.Owner.Project ||
			ob.Requester.Session != ob.Owner.Session ||
			copy.Session != ob.Requester.Session ||
			!slices.Contains(copy.Agents, ob.Requester.Handle) ||
			!slices.Contains(copy.Agents, ob.Owner.Handle) {
			continue
		}
		requester := ""
		if mergedReview {
			if _, ok := mergedReviewRequesterRoot(m, Participant(ob.Requester), Participant(ob.Owner)); ok {
				requester = ob.Requester.Handle
			}
		}
		argv := []string{"amq", "reply", "--id", ob.Opener.ID, "--me", ob.Owner.Handle, "--kind", "status", "--labels", "done", "--notify", "passive", "--body", settledRequestBody}
		return projectCommand(copy.Root, copy.Session, ob.Owner.Handle, argv), &Settlement{RequestID: ob.Opener.ID, Root: copy.Root, Session: copy.Session, OwedBy: ob.Owner.Handle, Requester: requester}
	}
	return "", nil
}

func (s Snapshot) RequestView(now time.Time) RequestView {
	return s.RequestViewWithConfig(DefaultConfig(), now)
}

// RequestViewWithConfig projects requests with the caller's freshness and
// obligation-age configuration.
func (s Snapshot) RequestViewWithConfig(cfg Config, now time.Time) RequestView {
	open, _, _, obligations := s.projectAsks(cfg.obligationCutoff(now))
	return s.requestViewWithMemoConfig(cfg, now, open, nil, true, obligations, newProjectIdentityCache())
}

// RequestViewCached projects ages on a reader's shared evidence memo.
func (s Snapshot) RequestViewCached(now time.Time, memo *RequestMemo) RequestView {
	cfg := DefaultConfig()
	open, _, _, obligations := s.projectAsks(cfg.obligationCutoff(now))
	return s.requestViewWithMemoConfig(cfg, now, open, memo, true, obligations, newProjectIdentityCache())
}

func (s Snapshot) requestViewWithMemo(now time.Time, open map[string]bool, memo *RequestMemo, digests bool, obligations map[string][]*thread.Obligation) RequestView {
	return s.requestViewWithMemoConfig(DefaultConfig(), now, open, memo, digests, obligations, projectIdentityCache{})
}

func (s Snapshot) requestViewWithMemoConfig(cfg Config, now time.Time, open map[string]bool, memo *RequestMemo, digests bool, obligations map[string][]*thread.Obligation, identities projectIdentityCache) RequestView {
	x := s.requestIndexFor(memo)
	x.identities = identities
	x.threads = map[string]*requestThread{}
	x.encoded = map[string][]byte{}
	mergedIdx := s.mergedReviewIndex(cfg, now)
	v := RequestView{Recent: []Request{}, Older: []Request{}, Undated: []Request{}, Coverage: x.coverage}
	for _, key := range x.candidates() {
		r := memo.request(x, key, now)
		r.read = progressReadAction(r.Message, x.identities)
		r.ReplacedBy = x.replacement(r, obligations[key])
		if digests {
			r.EvidenceDigest = memo.digest(s, key, func() string { return x.digest(r) })
		}
		r.Open = open[key]
		r.ObligationState = requestObligationState(r, obligations[key])
		if r.Message.Kind == format.KindQuestion && !r.Ruling {
			ownerIsOnlyOpenRecipient := false
			for _, obligation := range obligations[key] {
				if !obligation.Open() {
					continue
				}
				if obligation.Owner.Handle != reservedHuman {
					ownerIsOnlyOpenRecipient = false
					break
				}
				ownerIsOnlyOpenRecipient = true
			}
			if ownerIsOnlyOpenRecipient {
				if created, dated := messageTime(r.Message); dated {
					r.ReplyBy = pausedDeadline(created, r.ReplyBy, x.s.AwayPeriods)
				}
			}
		}
		var mergedReview bool
		r.SettleReason, mergedReview = settledRequestReason(x, r, mergedIdx)
		unresolved := olderRequestUnresolved(obligations[key])
		if (r.Open || unresolved) && r.SettleReason != "" {
			r.StaleResolved = true
			r.SettleBy = settledParticipants(obligations[key])
			r.SettleCommand, r.Settlement = settleCommand(obligations[key], r.Message, mergedReview)
			if r.Settlement != nil {
				r.Settlement.Reason = r.SettleReason
			}
		}
		r.Age = requestAge(r.Message, now)
		switch r.Age {
		case RequestRecent:
			v.Recent = append(v.Recent, r)
			scoped := false
			for _, rec := range r.Recipients {
				scoped = scoped || rec.Scoped
			}
			switch {
			case !scoped:
				v.UnknownScope++
			case r.NoDirectReply:
				v.NoDirectReply++
			}
		case RequestOlder:
			v.Older = append(v.Older, r)
		default:
			v.Undated = append(v.Undated, r)
		}
	}
	sort.SliceStable(v.Recent, func(i, j int) bool {
		if a, b := v.Recent[i].NoDirectReply, v.Recent[j].NoDirectReply; a != b {
			return a
		}
		return askNewer(v.Recent[i].Message, v.Recent[j].Message)
	})
	for _, list := range [][]Request{v.Older, v.Undated} {
		sort.SliceStable(list, func(i, j int) bool { return askNewer(list[i].Message, list[j].Message) })
	}
	return v
}

func (s *Snapshot) requestCandidate(key, kind string) bool {
	return isRequestKind(kind) && !s.Dismissed[key] && !s.ActionCancelled[key]
}

// candidates are the request messages outside owner dismissal and action
// cancellation, in key order. Attachment to a task does not remove one.
func (x requestIndex) candidates() []string {
	var keys []string
	for key, m := range x.s.Messages {
		if x.s.requestCandidate(key, m.Kind) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}

// RequestGroup is the Recent requests of one addressee.
type RequestGroup struct {
	Addressee string
	Requests  []Request
}

// RecentGroups groups Recent requests by scoped addressee: groups with more
// requests that have no direct reply from that addressee first, then by
// name. A request with several recipients appears under each; one whose
// recipient scope is unknown is grouped under its bare handles.
func (v RequestView) RecentGroups() []RequestGroup {
	index := map[string]int{}
	var out []RequestGroup
	for _, r := range v.Recent {
		names := map[string]bool{}
		for _, rec := range r.Recipients {
			name := rec.Handle + " · scope unknown"
			if rec.Scoped {
				name = participantLabel(rec.participant())
			}
			if names[name] {
				continue
			}
			names[name] = true
			i, ok := index[name]
			if !ok {
				i = len(out)
				index[name] = i
				out = append(out, RequestGroup{Addressee: name})
			}
			out[i].Requests = append(out[i].Requests, r)
		}
	}
	for i := range out {
		g := out[i]
		unreplied := func(r Request) bool {
			for _, rec := range r.Recipients {
				name := rec.Handle + " · scope unknown"
				if rec.Scoped {
					name = participantLabel(rec.participant())
				}
				if name == g.Addressee {
					return rec.unreplied()
				}
			}
			return false
		}
		sort.SliceStable(g.Requests, func(a, b int) bool {
			if sa, sb := unreplied(g.Requests[a]), unreplied(g.Requests[b]); sa != sb {
				return sa
			}
			return askNewer(g.Requests[a].Message, g.Requests[b].Message)
		})
	}
	unrepliedCount := func(g RequestGroup) int {
		n := 0
		for _, r := range g.Requests {
			for _, rec := range r.Recipients {
				if rec.unreplied() && rec.Scoped && participantLabel(rec.participant()) == g.Addressee {
					n++
				}
			}
		}
		return n
	}
	sort.SliceStable(out, func(i, j int) bool {
		if a, b := unrepliedCount(out[i]), unrepliedCount(out[j]); a != b {
			return a > b
		}
		return out[i].Addressee < out[j].Addressee
	})
	return out
}

func requestRecipients(r Request) string {
	var to []string
	for _, rec := range r.Recipients {
		if rec.Scoped {
			to = append(to, participantLabel(rec.participant()))
		} else {
			to = append(to, rec.Handle+" (scope unknown)")
		}
	}
	return strings.Join(to, ", ")
}

func participantLabel(p Participant) string {
	s := p.Handle + " in "
	if p.Session == "" {
		s += "base root"
	} else {
		s += p.Session
	}
	if p.Project != "" {
		s += " of " + p.Project
	}
	return s
}

// requestHeadline counts what waits on the owner by the Inbox rule, so the
// Requests view and Needs you never disagree; where names the place that
// lists the items. The refs-based observations below it are never a count of
// unfinished work.
func requestHeadline(inbox Inbox, where string) string {
	switch n := len(inbox.Items); n {
	case 0:
		return "Nothing waits on you"
	case 1:
		return "1 item waits on you " + where
	default:
		return strconv.Itoa(n) + " items wait on you " + where
	}
}

// requestBookkeeping is the Requests section's account of requests to
// agents, with its coverage notes. Agents often answer with a new message
// instead of a reply, so the count is their bookkeeping, not owner work.
func requestBookkeeping(v RequestView) []string {
	agents := agentRequests(v)
	notes := []string{pluralize(agents, "recent request") + " to agents " + map[bool]string{true: "has", false: "have"}[agents == 1] + " no direct reply observed. Agents often answer with a new message instead of a reply, so this is their bookkeeping, not work for you."}
	if !v.Coverage.Complete {
		notes = append(notes, "History coverage incomplete; see Sources")
	}
	if v.UnknownScope > 0 {
		notes = append(notes, pluralize(v.UnknownScope, "recent request")+" with unknown recipient scope not assessed")
	}
	return notes
}

// agentRequests counts the Recent requests that some agent recipient has
// not answered directly. A request addressed to the owner handle is the
// owner's, never the agents' bookkeeping.
func agentRequests(v RequestView) int {
	agents := 0
	for _, r := range v.Recent {
		toOwner := false
		for _, rec := range r.Recipients {
			toOwner = toOwner || rec.Handle == reservedHuman && len(rec.DirectReplies) == 0
		}
		if !toOwner && r.NoDirectReply {
			agents++
		}
	}
	return agents
}

// requestFact is one recipient's observations in words. State is unreplied
// (no direct reply), replied, or unknown (scope unknown, not assessed).
type requestFact struct{ State, Text string }

// requestFacts are a request's observations, one per recipient: the direct
// reply first, then later activity in the thread as a secondary fact.
func requestFacts(r Request) []requestFact {
	var out []requestFact
	for _, rec := range r.Recipients {
		if !rec.Scoped {
			out = append(out, requestFact{"unknown", rec.Handle + ": recipient scope unknown; not assessed"})
			continue
		}
		f := requestFact{State: "unreplied", Text: "no direct reply observed"}
		switch n := len(rec.DirectReplies); {
		case n > 0 && r.Message.Kind == format.KindReviewRequest:
			f.State = "replied"
			f.Text = formatRequestVerdictFact(rec.Verdict)
		case n == 1:
			f.State, f.Text = "replied", "1 direct reply"
		case n > 1:
			f.State, f.Text = "replied", strconv.Itoa(n)+" direct replies"
		}
		switch {
		case !rec.LaterAssessed && r.Message.Thread == "":
			f.Text += "; no thread"
		case !rec.LaterAssessed:
			f.Text += "; request time unknown"
		case rec.LaterMessageCount == 0:
			f.Text += "; no later message in this thread"
		default:
			f.Text += "; " + pluralize(rec.LaterMessageCount, "later message") + " in this thread"
		}
		f.Text = participantLabel(rec.participant()) + ": " + f.Text
		out = append(out, f)
	}
	if len(out) == 0 {
		out = append(out, requestFact{"unknown", "no recipient recorded"})
	}
	return out
}

func (x requestIndex) envelope(key string) Message {
	if m, ok := x.envelopes[key]; ok {
		return m
	}
	if x.cacheEnvelopes && x.memo != nil {
		return x.memo.messageEnvelope(x.s, key)
	}
	return x.s.messageEnvelope(key)
}

func (x requestIndex) directReplies(opener Message, sender Participant) []string {
	keys := []string{}
	for _, key := range x.lastRef[opener.Namespace+"#"+opener.ID] {
		if p, ok := x.senderOfKey(key); ok && p == sender {
			keys = append(keys, key)
		}
	}
	return keys
}

// resolveRecipientProgress selects the latest nonclosing status reply from rec
// directly referencing opener. Older updates, closing statuses, non-status
// replies, and other seats' messages are ignored.
func (x requestIndex) resolveRecipientProgress(opener Message, rec RequestRecipient) *RequestProgress {
	if !rec.Scoped || len(rec.DirectReplies) == 0 {
		return nil
	}
	var best *RequestProgress
	var bestDated bool
	for _, replyKey := range rec.DirectReplies {
		rm := x.envelope(replyKey)
		if rm.Kind != format.KindStatus {
			continue
		}
		if thread.OwnerCloses(opener.Kind, rm.Kind, rm.Labels) {
			continue
		}
		rt, dated := messageTime(rm)
		cand := RequestProgress{
			MessageID: rm.ID,
			Seat:      rec.participant(),
			Deviation: slices.Contains(rm.Labels, "deviation"),
			Read:      progressReadAction(rm, x.identities),
		}
		if cand.Deviation {
			cand.Summary = rm.Subject
		} else if rm.Derived != nil {
			cand.Summary = rm.Derived.Summary
		} else {
			cand.Summary = derivedFromEntry(thread.Entry{Subject: rm.Subject, Body: rm.Body, Refs: rm.Refs}).Summary
		}
		if dated {
			cand.Created = rt
		}
		if best == nil || progressNewer(cand, dated, *best, bestDated) {
			cp := cand
			best = &cp
			bestDated = dated
		}
	}
	return best
}

func progressNewer(a RequestProgress, aDated bool, b RequestProgress, bDated bool) bool {
	if aDated != bDated {
		return aDated
	}
	if aDated && !a.Created.Equal(b.Created) {
		return a.Created.After(b.Created)
	}
	return a.MessageID > b.MessageID
}

func progressReadAction(rm Message, identities projectIdentityCache) *Action {
	if rm.Root == "" && len(rm.Copies) == 1 {
		rm.Root = rm.Copies[0].Root
	}
	if rm.Root == "" || hasControl(rm.Root) {
		return nil
	}
	if actions := messageActionsCached(rm, identities); len(actions) > 0 {
		act := actions[0]
		return &act
	}
	return nil
}

func (x requestIndex) replacement(r Request, rows []*thread.Obligation) *RequestRef {
	if r.Sender == nil {
		return nil
	}
	var result *RequestRef
	for _, ob := range rows {
		id, _ := thread.ReplacementID(ob.Opener, ob.ClosedBy)
		if id == "" {
			continue
		}
		keys := x.byID[r.Message.Namespace+"#"+id]
		if len(keys) != 1 {
			continue
		}
		sender, known := x.senderOfKey(keys[0])
		if !known {
			continue
		}
		sameSender := sender == *r.Sender
		ownerSuccessor := sender.Project == "" && r.Sender.Project == "" && sender.Session == r.Sender.Session && sender.Handle == thread.HumanHandle
		if !sameSender && !ownerSuccessor {
			continue
		}
		next := x.s.messageEnvelope(keys[0])
		entry := obligationEntry(next, x.project)
		if !thread.ValidSuccessor(ob.Opener, &entry) {
			continue
		}
		if result != nil && result.ID != id {
			return nil
		}
		result = &RequestRef{ID: id, Subject: next.Subject, Read: progressReadAction(next, x.identities)}
	}
	return result
}

func requestObligationState(r Request, reduced []*thread.Obligation) string {
	if r.Open {
		return ObligationOpen
	}
	if len(reduced) == 0 {
		return ObligationUnknown
	}
	hasExpired := false
	allClosed := true
	for _, ob := range reduced {
		if ob.Open() {
			return ObligationOpen
		}
		if !ob.Closed {
			allClosed = false
			if ob.Expired {
				hasExpired = true
			}
		}
	}
	if hasExpired {
		return ObligationExpired
	}
	if allClosed {
		if len(r.Recipients) == 0 {
			return ObligationUnknown
		}
		for _, rec := range r.Recipients {
			if !rec.Scoped {
				return ObligationUnknown
			}
		}
		return ObligationClosed
	}
	return ObligationUnknown
}

func formatObligationState(r Request) string {
	state := r.ObligationState
	if state == "" && r.Open {
		state = ObligationOpen
	}
	switch state {
	case ObligationOpen:
		return "obligation open"
	case ObligationClosed:
		return "obligation closed"
	case ObligationExpired:
		return "open before the obligation window"
	default:
		return "obligation unknown"
	}
}

func formatRequestTaskState(t RequestTask) string {
	if t.Cancelled {
		return "owner-cancelled"
	}
	if t.State == "" {
		return "recorded unknown"
	}
	return "recorded " + string(t.State)
}
