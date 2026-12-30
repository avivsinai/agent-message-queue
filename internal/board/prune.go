package board

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// prunedIDHorizon bounds how long a pruned id is remembered. ReadHistory has
// no read window of its own, so a late delivery is assumed to arrive within
// 30 days of its creation; a message older than that which appears for the
// first time after a prune is not taken.
const prunedIDHorizon = 30 * 24 * time.Hour

// Pruned reports whether acquisition must not take the message with this id
// again: the id was pruned, or the creation stamp that starts it is below
// the pruned floor.
func (s *Snapshot) Pruned(id string) bool {
	if _, ok := s.PrunedIDs[id]; ok {
		return true
	}
	at, ok := format.IDTime(id)
	return ok && s.belowPrunedFloor(at)
}

// belowPrunedFloor reports whether an id stamp lies a whole millisecond
// before PrunedBefore. Stamps have millisecond precision, so a stamp within
// the floor's millisecond is not below it.
func (s *Snapshot) belowPrunedFloor(at time.Time) bool {
	return !s.PrunedBefore.IsZero() && at.Add(time.Millisecond).Before(s.PrunedBefore)
}

// pruneHistory removes the oldest messages that heldMessages does not hold,
// by the stamp that starts their ids, until about excess bytes are gone, with their
// observations, dismissals, cancellations and request labels. It records
// their ids in PrunedIDs, so acquisition does not bring them back, and
// retires their evidence under the current generation. It reports whether it
// removed anything. cost is the bytes a message frees; nil counts its
// encoding in the snapshot.
func (s *Snapshot) pruneHistory(excess int, cost func(Message) int) bool {
	if excess <= 0 {
		return false
	}
	held := s.heldMessages()
	type candidate struct {
		key     string
		created time.Time
	}
	var candidates []candidate
	for key, m := range s.Messages {
		created, ok := format.IDTime(m.ID)
		if !ok || held[key] {
			continue
		}
		candidates = append(candidates, candidate{key, created})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].created.Equal(candidates[j].created) {
			return candidates[i].created.Before(candidates[j].created)
		}
		return candidates[i].key < candidates[j].key
	})
	labels := map[string][]string{}
	for key, label := range s.RequestLabels {
		labels[label.MessageKey] = append(labels[label.MessageKey], key)
	}
	if s.PrunedIDs == nil {
		s.PrunedIDs = map[string]time.Time{}
	}
	var retired []string
	freed := 0
	for _, c := range candidates {
		if freed >= excess {
			break
		}
		m := s.Messages[c.key]
		if cost != nil {
			freed += cost(m)
		} else {
			m.Body = ""
			b, _ := json.Marshal(m)
			o, _ := json.Marshal(s.Observations[c.key])
			freed += len(b) + len(o) + 2*len(c.key) - len(m.ID)
		}
		for _, label := range labels[c.key] {
			if cost == nil {
				l, _ := json.Marshal(s.RequestLabels[label])
				freed += len(l) + len(label)
			}
			delete(s.RequestLabels, label)
		}
		s.dropWatchMessage(c.key)
		delete(s.Dismissed, c.key)
		delete(s.ActionCancelled, c.key)
		s.PrunedIDs[m.ID] = c.created
		retired = append(retired, m.EvidenceHash)
	}
	if len(retired) == 0 {
		return false
	}
	// Pruned ids older than the horizon give way to one time bound, so the
	// set stays as small as the horizon's history.
	if horizon := s.PublishedAt.Add(-prunedIDHorizon); horizon.After(s.PrunedBefore) {
		s.PrunedBefore = horizon
	}
	for id, created := range s.PrunedIDs {
		if s.belowPrunedFloor(created) {
			delete(s.PrunedIDs, id)
		}
	}
	s.retireEvidence(retired)
	return true
}

// retireEvidence marks each hash that no kept message names for removal.
// The publication that carries the mark stamps it with its generation.
func (s *Snapshot) retireEvidence(hashes []string) {
	if len(hashes) == 0 {
		return
	}
	kept := map[string]bool{}
	for _, m := range s.Messages {
		kept[m.EvidenceHash] = true
	}
	if s.RetiredEvidence == nil {
		s.RetiredEvidence = map[string]uint64{}
	}
	for _, hash := range hashes {
		if !kept[hash] && hash != "" {
			s.RetiredEvidence[hash] = 0
		}
	}
}

// heldMessages are the message keys pruning keeps: those a task,
// suggestion or withdrawal names, and the opener of every open obligation
// with every message whose refs name it. An opener whose id stamp lies
// before the pruned-id horizon is not held, nor are its referrers, so the
// held set does not only grow.
func (s *Snapshot) heldMessages() map[string]bool {
	held := map[string]bool{}
	for _, order := range s.standingOrders() {
		held[order.Key] = true
	}
	// A retained order must not reappear when its withdrawal ages out.
	for key, message := range s.Messages {
		// Imported orders stay on the board after a withdrawal or replacement.
		// A replay does not need this: an import reads the mailbox.
		if _, imported := message.Context[instruction.StandingOrderImportContext]; imported && ownerDecision(message) {
			held[key] = true
		}
		if hasInstructionLifecycle(message) {
			held[key] = true
		}
		if ownerDecision(message) && slices.Contains(message.Labels, WithdrawOrderLabel) {
			for _, ref := range message.Refs {
				if validMessageID(ref) && !s.Pruned(ref) {
					held[key] = true
					break
				}
			}
		}
	}
	for _, task := range s.Tasks {
		for _, key := range task.Attachments {
			held[key] = true
		}
		for _, b := range task.ModelAttachments {
			held[b.Unit.MessageKey] = true
		}
	}
	for _, u := range s.Suggestions.Units {
		held[u.MessageKey] = true
	}
	for _, p := range s.Suggestions.Proposals {
		held[p.Unit.MessageKey] = true
	}
	for key, withdrawal := range s.Withdrawals {
		held[key] = true
		held[withdrawal] = true
	}
	horizon := s.PublishedAt.Add(-prunedIDHorizon)
	open := map[string]bool{}
	for key := range s.openRequests() {
		m := s.Messages[key]
		if at, ok := format.IDTime(m.ID); !ok || !at.Before(horizon) {
			held[key] = true
			open[m.Namespace+"#"+m.ID] = true
		}
	}
	for key, m := range s.Messages {
		if slices.ContainsFunc(m.Refs, func(ref string) bool { return open[m.Namespace+"#"+ref] }) {
			held[key] = true
		}
	}
	// An answered two-way decision can still be overruled while an away period
	// pauses its deadline. Keep that decision and its direct owner replies;
	// unrelated replies continue to age out.
	now := time.Now().UTC()
	ownerReplies := ownerReplyIndex(s.Messages)
	for _, m := range s.Messages {
		if !s.awayPausedDecision(s.messageEnvelope(m.Key), now) {
			continue
		}
		held[m.Key] = true
		for _, reply := range ownerReplies[m.ID] {
			held[reply.Key] = true
		}
	}
	return held
}

type requestNamespace struct {
	entries []thread.Entry
	keys    map[string]string
}

// requestNamespaces groups entries by the base root in which their ids resolve.
func (s Snapshot) requestNamespaces() map[string]*requestNamespace {
	project := ""
	for _, nr := range s.Input.Results {
		if nr.Name == "amq" && nr.Result.AMQ != nil {
			project = nr.Result.AMQ.Project
		}
	}
	counts := make(map[string]int, 2)
	for _, m := range s.Messages {
		counts[m.Namespace]++
	}
	namespaces := make(map[string]*requestNamespace, len(counts))
	for nsName, n := range counts {
		namespaces[nsName] = &requestNamespace{
			entries: make([]thread.Entry, 0, n),
			keys:    make(map[string]string, n),
		}
	}
	for key, m := range s.Messages {
		ns := namespaces[m.Namespace]
		ns.entries = append(ns.entries, obligationEntry(m, project))
		ns.keys[m.ID] = key
	}
	return namespaces
}

func (ns *requestNamespace) obligations(s Snapshot, cutoff time.Time) []*thread.Obligation {
	// No roots: the reduction judges the snapshot and reads no mailbox.
	return thread.ReduceObligations(nil, ns.entries, cutoff, s.Pruned).Obligations
}

// openRequests are the keys of the messages that open an obligation the
// thread reduction, the one that amq thread open uses, holds open. A ref to
// a pruned message counts as a settled root, as thread open reads that
// message from its mailbox.
func (s Snapshot) openRequests() map[string]bool {
	open := map[string]bool{}
	for key := range s.openObligations(time.Time{}) {
		open[key] = true
	}
	return open
}

// openObligations yields the message key and the debt of each remaining owner.
func (s Snapshot) openObligations(cutoff time.Time) iter.Seq2[string, *thread.Obligation] {
	return func(yield func(string, *thread.Obligation) bool) {
		for key, ob := range s.allObligations(cutoff) {
			if ob.Open() && !yield(key, ob) {
				return
			}
		}
	}
}

// allObligations yields the message key and reduced obligation (open, closed,
// or expired) of every opener across request namespaces.
func (s Snapshot) allObligations(cutoff time.Time) iter.Seq2[string, *thread.Obligation] {
	return func(yield func(string, *thread.Obligation) bool) {
		for _, ns := range s.requestNamespaces() {
			obligations := ns.obligations(s, cutoff)
			// The reducer checks for news from the owner only for entries with
			// a news timer. Restore an evidence-only timer on an open legacy
			// entry before using the reducer's recipient and routing rules.
			if s.evidence != nil {
				recoveredNews := false
				for _, ob := range obligations {
					if !ob.Open() || ob.Opener.NewsBy != "" {
						continue
					}
					if news := s.messageEnvelope(ns.keys[ob.Opener.ID]).NewsBy; news != "" {
						ob.Opener.NewsBy = news
						recoveredNews = true
					}
				}
				if recoveredNews {
					obligations = ns.obligations(s, cutoff)
				}
			}
			for _, ob := range obligations {
				if !yield(ns.keys[ob.Opener.ID], ob) {
					return
				}
			}
		}
	}
}

// obligationEntry is the obligation reduction's view of m on a board of
// project. A copy names the agents of its root that hold the thread, not the
// mailbox that holds m, so a sender in project reads as an outbox copy in its
// reply_to session or else the one session whose agents name it, and each
// recipient outside project's outbound routes reads as an inbox copy in the
// one session, outside the sender's routed session, whose agents name it.
// Anything else is left to the routing fields and the local fallback.
func obligationEntry(m Message, project string) thread.Entry {
	e := thread.Entry{
		ID: m.ID, From: m.From, To: m.To, Thread: m.Thread, Created: m.Created,
		Kind: m.Kind, Labels: m.Labels, Refs: m.Refs, NewsBy: m.NewsBy,
		ReplyTo: m.ReplyTo, ReplyProject: m.ReplyProject, FromProject: m.FromProject,
		Context: m.Context, ContextError: m.ContextError,
		Occurrences: make([]thread.Occurrence, 0, 1+len(m.To)),
	}
	if at, ok := messageTime(m); ok {
		e.RawTime = at
	}
	_, routedSession, routed := strings.Cut(m.ReplyTo, "@")
	if m.ReplyProject == "" || project != "" && m.ReplyProject == project {
		if routed {
			e.Occurrences = append(e.Occurrences, thread.Occurrence{Session: routedSession, Agent: m.From, Dir: fsq.MailboxOutboxSent})
		} else if session, ok := rootOf(m, m.From, nil); ok {
			e.Occurrences = append(e.Occurrences, thread.Occurrence{Session: session, Agent: m.From, Dir: fsq.MailboxOutboxSent})
		}
	}
	if m.ReplyProject == "" || project != "" && m.ReplyProject != project {
		var skip *string
		if routed && m.ReplyProject == "" {
			skip = &routedSession
		}
		for _, handle := range m.To {
			if session, ok := rootOf(m, handle, skip); ok {
				e.Occurrences = append(e.Occurrences, thread.Occurrence{Session: session, Agent: handle, Dir: fsq.MailboxInboxCur})
			}
		}
	}
	if len(e.Occurrences) == 0 {
		e.Occurrences = []thread.Occurrence{{Session: m.Session}}
	}
	return e
}

// HistoryReader exposes bounded, verified access to a snapshot's message
// history without requiring a materialized map[string]Message.
type HistoryReader interface {
	HistoryMeta(key string) (Message, bool)
	HistoryRange(yield func(Message) bool)
	HistoryLoad(ctx context.Context, key string) (Message, error)
	HistoryThreads(yield func(string) bool)
	HistoryThread(thread string, yield func(Message) bool)
}

// historyEnvelopeReader is an optional fast path on HistoryReader that returns
// verified immutable envelope fields without computing Body or Derived.
type historyEnvelopeReader interface {
	HistoryEnvelope(ctx context.Context, key string) (Message, error)
}

func loadHistoryEnvelope(ctx context.Context, hr HistoryReader, key string) (Message, error) {
	if er, ok := hr.(historyEnvelopeReader); ok {
		return er.HistoryEnvelope(ctx, key)
	}
	m, err := hr.HistoryLoad(ctx, key)
	if err != nil {
		return Message{}, err
	}
	m.Body = ""
	m.Derived = nil
	return m, nil
}

type threadKey struct {
	namespace string
	thread    string
}

type threadFingerprint struct {
	count int
	sum   uint64
	xor   uint64
}

type directPair struct {
	namespace string
	sender    thread.Participant
	recipient thread.Participant
}

type cachedOpenOb struct {
	key                     string
	obligationKey           string
	id                      string
	namespace               string
	kind                    string
	ruling                  bool
	subject                 string
	thread                  string
	ownerRoot               string
	requesterRoot           string
	requesterSettleEligible bool
	fromProject             string
	replyProject            string
	contextError            string
	taskRefContext          map[string]any
	handoffContext          map[string]any
	from                    Participant
	owner                   Participant
	human                   bool
	ownerReplied            bool
	opened                  time.Time
	replyBy                 time.Time
	newsBy                  time.Time
	hasNewsBy               bool
	blocked                 bool
	progressKey             string
	answer                  *ObligationFacts
	question                *Message
}

type directPairTime struct {
	pair directPair
	at   time.Time
}

// HistoryThread supplies the indexed fields again on every dirty pass.
// Retain only the envelope remainder and the proof needed to reuse it.
type reductionMessage struct {
	Key                                string
	metaHash                           uint64
	To, Labels, Refs                   []string
	Subject, Priority, ReplyBy, NewsBy string
	ReplyTo, ReplyProject, FromProject string
	Notify, ContextError               string
	context                            *reductionFields
}

type reductionFields struct {
	HandoffJSON, DecisionJSON, LifecycleJSON        []byte
	TaskRef, DispatchFinish, DispatchPR, SettledFor string
	HasDecision                                     bool
}

func reductionContext(context map[string]any) map[string]any {
	if len(context) == 0 {
		return nil
	}
	reduced := make(map[string]any, 6)
	for _, key := range []string{boardcontract.HandoffKey, format.TaskRefKey, format.DispatchFinish, boardcontract.DispatchPullRequest, thread.SettledForContextKey, "decision", instruction.LifecycleContext} {
		if value, ok := context[key]; ok {
			reduced[key] = value
		}
	}
	if len(reduced) == 0 {
		return nil
	}
	return reduced
}

func newReductionMessage(m Message) reductionMessage {
	cached := reductionMessage{
		Key: m.Key, metaHash: hashMessageMeta(m), To: m.To, Labels: m.Labels, Refs: m.Refs,
		Subject: m.Subject, Priority: m.Priority, ReplyBy: m.ReplyBy, NewsBy: m.NewsBy,
		ReplyTo: m.ReplyTo, ReplyProject: m.ReplyProject, FromProject: m.FromProject,
		Notify: m.Notify, ContextError: m.ContextError,
	}
	if len(m.Context) == 0 {
		return cached
	}
	r := &reductionFields{}
	cached.context = r
	if raw, ok := m.Context[boardcontract.HandoffKey]; ok {
		r.HandoffJSON, _ = json.Marshal(raw)
	}
	r.TaskRef, _ = m.Context[format.TaskRefKey].(string)
	r.DispatchFinish, _ = m.Context[format.DispatchFinish].(string)
	r.DispatchPR, _ = m.Context[boardcontract.DispatchPullRequest].(string)
	r.SettledFor, _ = m.Context[thread.SettledForContextKey].(string)
	if raw, ok := m.Context["decision"]; ok {
		r.DecisionJSON, _ = json.Marshal(raw)
		r.HasDecision = true
	}
	if raw, ok := m.Context[instruction.LifecycleContext]; ok {
		r.LifecycleJSON, _ = json.Marshal(raw)
	}
	return cached
}

func (cached reductionMessage) message(meta Message) Message {
	m := Message{Namespace: meta.Namespace, Copies: meta.Copies, Key: meta.Key, Root: meta.Root,
		Session: meta.Session, ID: meta.ID, Thread: meta.Thread, From: meta.From, To: cached.To,
		Subject: cached.Subject, Kind: meta.Kind, Priority: cached.Priority, ReplyBy: cached.ReplyBy,
		NewsBy: cached.NewsBy, Labels: cached.Labels, Refs: cached.Refs, ReplyTo: cached.ReplyTo,
		ReplyProject: cached.ReplyProject, FromProject: cached.FromProject,
		Notify: cached.Notify, ContextError: cached.ContextError, Created: meta.Created,
		EvidenceHash: meta.EvidenceHash}
	r := cached.context
	if r == nil {
		return m
	}
	if len(r.HandoffJSON) > 0 || r.TaskRef != "" || r.DispatchFinish != "" || r.DispatchPR != "" || r.SettledFor != "" || r.HasDecision || len(r.LifecycleJSON) > 0 {
		m.Context = map[string]any{}
	}
	if len(r.HandoffJSON) > 0 {
		var handoff any
		if json.Unmarshal(r.HandoffJSON, &handoff) == nil {
			m.Context[boardcontract.HandoffKey] = handoff
		}
	}
	if r.TaskRef != "" {
		m.Context[format.TaskRefKey] = r.TaskRef
	}
	if r.DispatchFinish != "" {
		m.Context[format.DispatchFinish] = r.DispatchFinish
	}
	if r.DispatchPR != "" {
		m.Context[boardcontract.DispatchPullRequest] = r.DispatchPR
	}
	if r.SettledFor != "" {
		m.Context[thread.SettledForContextKey] = r.SettledFor
	}
	if r.HasDecision {
		var decision any
		if json.Unmarshal(r.DecisionJSON, &decision) == nil {
			m.Context["decision"] = decision
		}
	}
	if len(r.LifecycleJSON) > 0 {
		var lifecycle any
		if json.Unmarshal(r.LifecycleJSON, &lifecycle) == nil {
			m.Context[instruction.LifecycleContext] = lifecycle
		}
	}
	return m
}

// Only the optional replay data competes for this per-watcher budget.
// Fingerprints, component links and reduced answers survive eviction.
const reductionPrefixBudget = 6 << 20

type threadLoad struct {
	msgs     []Message
	fp       threadFingerprint
	verified *cachedThread
}

// Charge backing storage as well as the headers in the reductionMessage
// array. Count shared strings in full so sharing never buys extra capacity.
func (m reductionMessage) payloadBytes() int64 {
	n := int64(len(m.Key) + len(m.Subject) + len(m.Priority) + len(m.ReplyBy) + len(m.NewsBy) +
		len(m.ReplyTo) + len(m.ReplyProject) + len(m.FromProject) + len(m.Notify) + len(m.ContextError))
	for _, values := range [][]string{m.To, m.Labels, m.Refs} {
		n += int64(cap(values)) * int64(unsafe.Sizeof(""))
		for _, value := range values {
			n += int64(len(value))
		}
	}
	if r := m.context; r != nil {
		n += int64(unsafe.Sizeof(*r)) + int64(cap(r.HandoffJSON)+cap(r.DecisionJSON)) +
			int64(len(r.TaskRef)+len(r.DispatchFinish)+len(r.DispatchPR)+len(r.SettledFor))
	}
	return n
}

type cachedThread struct {
	fp            threadFingerprint
	seenStamp     uint64
	messages      []reductionMessage
	prefixBytes   int64
	reducedAt     uint64
	openObs       []cachedOpenOb
	answeredDoors []string
	withdrawnPRs  []string
	extRefs       []string
	reviewRefs    []string
	prevComponent []threadKey
	directMax     []directPairTime
}

// Reuse only the prefix that matched every ordered key and metadata hash.
// The previous publication still owns its array until this pass commits.
func (l *threadLoad) prefix(budget int64) ([]reductionMessage, int64) {
	var prior []reductionMessage
	var size int64
	if l.verified != nil {
		prior, size = l.verified.messages, l.verified.prefixBytes
	}
	size += int64(len(l.msgs)-len(prior)) * int64(unsafe.Sizeof(reductionMessage{}))
	if size > budget {
		return nil, 0
	}
	if len(l.msgs) == len(prior) {
		return prior, size
	}
	rows := make([]reductionMessage, len(l.msgs))
	copy(rows, prior)
	for i := len(prior); i < len(rows); i++ {
		rows[i] = newReductionMessage(l.msgs[i])
		size += rows[i].payloadBytes()
		if size > budget {
			return nil, 0
		}
	}
	return rows, size
}

// Admit whole threads after reduction, newest use first. On a cold pass
// message IDs (timestamp first) order the candidates across namespaces.
func (o *ObligationState) retainPrefixes(loads map[threadKey]*threadLoad) {
	type candidate struct {
		ct      *cachedThread
		load    *threadLoad
		lastKey string
	}
	candidates := make([]candidate, 0, len(o.threads))
	for tk, ct := range o.threads {
		load := loads[tk]
		var key string
		switch {
		case load != nil && len(load.msgs) > 0:
			key = load.msgs[len(load.msgs)-1].Key
		case len(ct.messages) > 0:
			key = ct.messages[len(ct.messages)-1].Key
		default:
			continue
		}
		candidates = append(candidates, candidate{ct, load, key})
	}
	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.ct.reducedAt != b.ct.reducedAt {
			return a.ct.reducedAt > b.ct.reducedAt
		}
		_, ai := splitWatchKey(a.lastKey)
		_, bi := splitWatchKey(b.lastKey)
		if ai != bi {
			return ai > bi
		}
		return a.lastKey > b.lastKey
	})
	left := int64(reductionPrefixBudget)
	for _, c := range candidates {
		ct := c.ct
		if c.load != nil {
			ct.messages, ct.prefixBytes = c.load.prefix(left)
		} else if ct.prefixBytes > left {
			ct.messages, ct.prefixBytes = nil, 0
		}
		left -= ct.prefixBytes
	}
}

// ObligationState caches per-thread reduced obligations and answered doors
// across watch passes without retaining a HistoryReader or Snapshot.
// Quiet passes evaluate deadlines over only the retained open obligations.
// Dirty passes verify new or changed rows and fully reload evicted threads.
// A failed pass leaves the previous publication and its prefixes intact.
type ObligationState struct {
	initialized      bool
	lastGen          uint64
	lastPub          publicationIdentity
	project          string
	prunedDigest     threadFingerprint
	prunedBefore     time.Time
	maxCutoff        time.Time
	stamp            uint64
	threads          map[threadKey]*cachedThread
	waitingRef       map[string]map[threadKey]struct{}
	reviewRefThreads map[string]map[threadKey]struct{}
	latestDirect     map[directPair]time.Time
	serialLoad       bool
	heldCollector    func(obligations []*thread.Obligation, msgByID map[string]*Message, comp []threadKey, loaded map[threadKey][]Message)
	// readTimeoutSince is the start of the current consecutive snapshot
	// read-timeout streak (zero when the last pass read cleanly). When the
	// streak exceeds Config.StaleAfter the floor reports board_stale
	// (read_timeout); the delivered ledger deduplicates the alert and prunes
	// it on clean recovery, so a stuck store never stays dark.
	readTimeoutSince  time.Time
	readinessRefusals map[string]readinessRefusal
}

const readinessNegativeProbeInterval = time.Minute

type readinessRefusal struct {
	observation string
	at          time.Time
}

// NewObligationState returns an empty incremental obligation state for one
// long-lived watcher or floor notifier.
func NewObligationState() *ObligationState {
	return &ObligationState{
		threads:          map[threadKey]*cachedThread{},
		waitingRef:       map[string]map[threadKey]struct{}{},
		reviewRefThreads: map[string]map[threadKey]struct{}{},
		latestDirect:     map[directPair]time.Time{},
	}
}

func (o *ObligationState) reset() {
	o.initialized = false
	o.lastGen = 0
	o.lastPub = publicationIdentity{}
	o.maxCutoff = time.Time{}
	o.threads = map[threadKey]*cachedThread{}
	o.waitingRef = map[string]map[threadKey]struct{}{}
	o.reviewRefThreads = map[string]map[threadKey]struct{}{}
	o.latestDirect = map[directPair]time.Time{}
	o.readTimeoutSince = time.Time{}
}

func (o *ObligationState) ensureMaps() {
	if o.threads == nil {
		o.threads = map[threadKey]*cachedThread{}
	}
	if o.waitingRef == nil {
		o.waitingRef = map[string]map[threadKey]struct{}{}
	}
	if o.reviewRefThreads == nil {
		o.reviewRefThreads = map[string]map[threadKey]struct{}{}
	}
	if o.latestDirect == nil {
		o.latestDirect = map[directPair]time.Time{}
	}
}

func snapshotHistoryReader(s Snapshot) HistoryReader {
	if w, ok := any(s).(interface{ watchHistoryActive() bool }); ok && !w.watchHistoryActive() {
		return nil
	}
	if hr, ok := any(s).(HistoryReader); ok {
		return hr
	}
	return nil
}

func (o *ObligationState) projectAsksAndDoorsAt(s Snapshot, cfg Config, now, cutoff time.Time) (map[string]bool, []Ask, []openWorkAsk, []mergedReviewAsk, map[string]bool, map[string]bool) {
	ctx := context.Background()
	if s.evidence != nil && s.evidence.ctx != nil {
		ctx = s.evidence.ctx
	}
	open, asks, openWork, mergedReviews, answeredDoors, withdrawnPRs, err := o.projectWithHistoryAt(ctx, s, snapshotHistoryReader(s), cfg, now, cutoff)
	if err != nil {
		if s.evidence != nil && s.evidence.err == nil {
			s.evidence.err = err
		}
		return map[string]bool{}, []Ask{}, []openWorkAsk{}, []mergedReviewAsk{}, map[string]bool{}, map[string]bool{}
	}
	return open, asks, openWork, mergedReviews, answeredDoors, withdrawnPRs
}

func (o *ObligationState) projectWithHistory(ctx context.Context, s Snapshot, hr HistoryReader, cutoff time.Time) (map[string]bool, []Ask, []openWorkAsk, map[string]bool, map[string]bool, error) {
	open, asks, openWork, _, answeredDoors, withdrawnPRs, err := o.projectWithHistoryAt(ctx, s, hr, DefaultConfig(), time.Time{}, cutoff)
	return open, asks, openWork, answeredDoors, withdrawnPRs, err
}

func (o *ObligationState) projectWithHistoryAt(ctx context.Context, s Snapshot, hr HistoryReader, cfg Config, now, cutoff time.Time) (map[string]bool, []Ask, []openWorkAsk, []mergedReviewAsk, map[string]bool, map[string]bool, error) {
	project := s.configuredProject()
	prunedFP := fingerprintPrunedIDs(s.PrunedIDs)
	cutoffWidened := o.initialized && !o.maxCutoff.IsZero() && (cutoff.IsZero() || cutoff.Before(o.maxCutoff))
	warm := o.initialized && !cutoffWidened && project == o.project &&
		s.PrunedBefore.Equal(o.prunedBefore) && prunedFP == o.prunedDigest
	// Reloading after another writer publishes builds a fresh index. A warm
	// reducer discovers links on dirty threads and never needs its cold map.
	if warm && s.watch != nil {
		s.watch.cold.take()
	}
	if warm && s.Generation != 0 && s.Generation == o.lastGen &&
		s.publication != (publicationIdentity{}) && s.publication == o.lastPub {
		open, asks, openWork, mergedReviews, answered, withdrawn := o.emit(s, cfg, now, cutoff)
		return open, asks, openWork, mergedReviews, answered, withdrawn, nil
	}
	staged := *o
	staged.threads = make(map[threadKey]*cachedThread, len(o.threads))
	for tk, ct := range o.threads {
		copyThread := *ct
		staged.threads[tk] = &copyThread
	}
	staged.waitingRef = cloneThreadSets(o.waitingRef)
	staged.reviewRefThreads = cloneThreadSets(o.reviewRefThreads)
	staged.latestDirect = maps.Clone(o.latestDirect)
	open, asks, openWork, mergedReviews, answered, withdrawn, err := staged.projectWithHistoryStaged(ctx, s, hr, cfg, now, cutoff)
	if err != nil {
		return nil, nil, nil, nil, nil, nil, err
	}
	*o = staged
	return open, asks, openWork, mergedReviews, answered, withdrawn, nil
}

func (o *ObligationState) projectWithHistoryStaged(ctx context.Context, s Snapshot, hr HistoryReader, cfg Config, now, cutoff time.Time) (map[string]bool, []Ask, []openWorkAsk, []mergedReviewAsk, map[string]bool, map[string]bool, error) {
	o.ensureMaps()
	project := s.configuredProject()
	prunedFP := fingerprintPrunedIDs(s.PrunedIDs)
	cutoffWidened := o.initialized && !o.maxCutoff.IsZero() &&
		(cutoff.IsZero() || cutoff.Before(o.maxCutoff))

	if !o.initialized || project != o.project || !s.PrunedBefore.Equal(o.prunedBefore) || prunedFP != o.prunedDigest || cutoffWidened {
		o.reset()
	}

	o.stamp++
	dirtyFP := map[threadKey]threadFingerprint{}
	var byThreadKeys map[threadKey][]string
	var nonCanonicalIDs map[string]string

	if hr != nil {
		hr.HistoryThreads(func(th string) bool {
			var singleNS string
			var singleFP threadFingerprint
			var multi map[string]threadFingerprint
			hr.HistoryThread(th, func(m Message) bool {
				h := hashMessageMeta(m)
				if multi == nil {
					if singleFP.count == 0 {
						singleNS = m.Namespace
						singleFP.add(h)
						return true
					}
					if m.Namespace == singleNS {
						singleFP.add(h)
						return true
					}
					multi = map[string]threadFingerprint{singleNS: singleFP}
				}
				fp := multi[m.Namespace]
				fp.add(h)
				multi[m.Namespace] = fp
				return true
			})
			if multi == nil {
				if singleFP.count > 0 {
					tk := threadKey{namespace: singleNS, thread: th}
					if ct := o.threads[tk]; ct != nil {
						ct.seenStamp = o.stamp
						if ct.fp != singleFP {
							dirtyFP[tk] = singleFP
						}
					} else {
						dirtyFP[tk] = singleFP
					}
				}
				return true
			}
			for ns, fp := range multi {
				tk := threadKey{namespace: ns, thread: th}
				if ct := o.threads[tk]; ct != nil {
					ct.seenStamp = o.stamp
					if ct.fp != fp {
						dirtyFP[tk] = fp
					}
				} else {
					dirtyFP[tk] = fp
				}
			}
			return true
		})
	} else {
		byThreadKeys = make(map[threadKey][]string)
		curFPs := make(map[threadKey]threadFingerprint)
		for key, m := range s.Messages {
			tk := threadKey{namespace: m.Namespace, thread: m.Thread}
			byThreadKeys[tk] = append(byThreadKeys[tk], key)
			fp := curFPs[tk]
			fp.add(hashMessageMeta(m))
			curFPs[tk] = fp
			if key != m.Namespace+"#"+m.ID {
				if nonCanonicalIDs == nil {
					nonCanonicalIDs = map[string]string{}
				}
				nonCanonicalIDs[m.Namespace+"#"+m.ID] = key
			}
		}
		for tk, fp := range curFPs {
			if ct := o.threads[tk]; ct != nil {
				ct.seenStamp = o.stamp
				if ct.fp != fp {
					dirtyFP[tk] = fp
				}
			} else {
				dirtyFP[tk] = fp
			}
		}
	}

	var deleted map[threadKey]bool
	for tk, ct := range o.threads {
		if ct.seenStamp != o.stamp {
			if deleted == nil {
				deleted = map[threadKey]bool{}
			}
			deleted[tk] = true
		}
	}

	if len(dirtyFP) == 0 && len(deleted) == 0 {
		o.recordMeta(s, project, prunedFP, cutoff)
		open, asks, openWork, mergedReviews, answered, withdrawn := o.emit(s, cfg, now, cutoff)
		return open, asks, openWork, mergedReviews, answered, withdrawn, nil
	}

	lookupTargetThread := func(ns, refID string) (threadKey, bool) {
		fullKey := ns + "#" + refID
		if hr != nil {
			meta, ok := hr.HistoryMeta(fullKey)
			if !ok || meta.Namespace != ns {
				return threadKey{}, false
			}
			return threadKey{namespace: meta.Namespace, thread: meta.Thread}, true
		}
		if meta, ok := s.Messages[fullKey]; ok && meta.Namespace == ns {
			return threadKey{namespace: meta.Namespace, thread: meta.Thread}, true
		}
		if nonCanonicalIDs != nil {
			if k, ok := nonCanonicalIDs[fullKey]; ok {
				meta := s.Messages[k]
				return threadKey{namespace: meta.Namespace, thread: meta.Thread}, true
			}
		}
		return threadKey{}, false
	}

	loads := map[threadKey]*threadLoad{}
	loadThread := func(tk threadKey) ([]Message, threadFingerprint, error) {
		if loaded := loads[tk]; loaded != nil {
			return loaded.msgs, loaded.fp, nil
		}
		if hr != nil {
			var keys []string
			var fp threadFingerprint
			var prefix []reductionMessage
			if ct := o.threads[tk]; ct != nil {
				prefix = ct.messages
			}
			loaded := &threadLoad{}
			if len(prefix) > 0 {
				// Both sequences are in key order. A late insertion or removal
				// must not invalidate the verified rows that follow it.
				loaded.msgs = make([]Message, 0, max(len(prefix), dirtyFP[tk].count))
			}
			var loadErr error
			next, matchedPrefix := 0, 0
			hr.HistoryThread(tk.thread, func(m Message) bool {
				if m.Namespace != tk.namespace {
					return true
				}
				hash := hashMessageMeta(m)
				fp.add(hash)
				if len(prefix) == 0 {
					keys = append(keys, m.Key)
					return true
				}
				for next < len(prefix) && prefix[next].Key < m.Key {
					next++
				}
				if next < len(prefix) && prefix[next].Key == m.Key && prefix[next].metaHash == hash {
					if next == matchedPrefix && next == len(loaded.msgs) {
						matchedPrefix++
					}
					loaded.msgs = append(loaded.msgs, prefix[next].message(m))
					next++
					return true
				}
				m, loadErr = loadHistoryEnvelope(ctx, hr, m.Key)
				if loadErr != nil {
					return false
				}
				m.Body, m.Derived, m.Context = "", nil, reductionContext(m.Context)
				loaded.msgs = append(loaded.msgs, m)
				return true
			})
			if loadErr != nil {
				return nil, threadFingerprint{}, loadErr
			}
			loaded.fp = fp
			loads[tk] = loaded
			if len(prefix) > 0 {
				// Share the compact array only for an unchanged leading run.
				if matchedPrefix == len(prefix) {
					loaded.verified = o.threads[tk]
				}
				return loaded.msgs, fp, nil
			}
			msgs := make([]Message, len(keys))
			if o.serialLoad || len(keys) < 16 {
				for i, key := range keys {
					m, err := loadHistoryEnvelope(ctx, hr, key)
					if err != nil {
						return nil, threadFingerprint{}, err
					}
					// Neither obligation reduction, answered-door detection, nor
					// blocked-status resolution reads Body or Derived.
					m.Body, m.Derived, m.Context = "", nil, reductionContext(m.Context)
					msgs[i] = m
				}
				loaded.msgs = msgs
				return msgs, fp, nil
			}
			const loadWorkers = 4
			loadCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			var nextIdx atomic.Int64
			var firstErr error
			var errOnce sync.Once
			var wg sync.WaitGroup
			for range loadWorkers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for {
						i := int(nextIdx.Add(1) - 1)
						if i >= len(keys) || loadCtx.Err() != nil {
							return
						}
						m, err := loadHistoryEnvelope(loadCtx, hr, keys[i])
						if err != nil {
							errOnce.Do(func() {
								firstErr = err
								cancel()
							})
							return
						}
						m.Body, m.Derived, m.Context = "", nil, reductionContext(m.Context)
						msgs[i] = m
					}
				}()
			}
			wg.Wait()
			if firstErr != nil {
				return nil, threadFingerprint{}, firstErr
			}
			if err := ctx.Err(); err != nil {
				return nil, threadFingerprint{}, err
			}
			loaded.msgs = msgs
			return msgs, fp, nil
		}
		keys := byThreadKeys[tk]
		msgs := make([]Message, 0, len(keys))
		var fp threadFingerprint
		for _, key := range keys {
			m := s.Messages[key]
			m.Body, m.Derived, m.Context = "", nil, reductionContext(m.Context)
			msgs = append(msgs, m)
			fp.add(hashMessageMeta(m))
		}
		loads[tk] = &threadLoad{msgs: msgs, fp: fp}
		return msgs, fp, nil
	}

	// Process deletions first, queueing their surviving component/review siblings
	// as dirty so no cross-thread dependency is dropped.
	recomputeDirect := map[directPair]bool{}
	recomputeLatestDirect := func() {
		for pair := range recomputeDirect {
			var maxTime time.Time
			for _, ct := range o.threads {
				for _, dm := range ct.directMax {
					if dm.pair == pair && dm.at.After(maxTime) {
						maxTime = dm.at
					}
				}
			}
			if maxTime.IsZero() {
				delete(o.latestDirect, pair)
			} else {
				o.latestDirect[pair] = maxTime
			}
		}
	}
	pendingDirty := make(map[threadKey]bool, len(dirtyFP))
	for tk := range dirtyFP {
		pendingDirty[tk] = true
	}
	for tk := range deleted {
		if ct := o.threads[tk]; ct != nil {
			for _, sib := range ct.prevComponent {
				if !deleted[sib] {
					pendingDirty[sib] = true
				}
			}
			for _, revKey := range ct.reviewRefs {
				for sib := range o.reviewRefThreads[revKey] {
					if !deleted[sib] {
						pendingDirty[sib] = true
					}
				}
			}
			o.unregisterThread(tk, ct, recomputeDirect)
			delete(o.threads, tk)
		}
	}

	// Phase 1: visit every dirty thread once. Isolated threads (zero
	// cross-thread refs, review refs, or prior component siblings) are reduced
	// immediately and discarded. Threads with any cross-thread edge are
	// deferred into coupledEdges so each multi-thread component is loaded and
	// reduced once instead of once per referencing thread.
	type threadEdge struct{ a, b threadKey }
	var coupledEdges []threadEdge
	coupledSet := map[threadKey]bool{}
	seenReviewRefs := map[string]threadKey{}
	addCoupled := func(a, b threadKey) {
		if deleted[a] || deleted[b] {
			return
		}
		coupledSet[a] = true
		coupledSet[b] = true
		if a != b {
			coupledEdges = append(coupledEdges, threadEdge{a: a, b: b})
		}
	}

	seeds := make([]threadKey, 0, len(pendingDirty))
	// On a cold watch every thread is dirty. Group the verified links first
	// so the component pass reads each envelope exactly once, including for
	// threads reached through another thread's refs or a shared review task.
	snapshot, _ := hr.(Snapshot)
	var links map[string]watchLink
	if snapshot.watch != nil && !o.initialized {
		links = snapshot.watch.cold.take()
	}
	if links != nil {
		snapshot.HistoryRange(func(m Message) bool {
			tk := threadKey{namespace: m.Namespace, thread: m.Thread}
			coupledSet[tk] = true
			refs, review := m.Refs, watchReviewTask(m)
			if _, changed := snapshot.Messages[m.Key]; !changed {
				row := links[m.Key]
				refs, review = row.refs, row.reviewTask
			}
			for _, ref := range refs {
				if ref != "" {
					if other, ok := lookupTargetThread(m.Namespace, ref); ok && other != tk {
						addCoupled(tk, other)
					}
				}
			}
			if review != "" {
				key := m.Namespace + "#" + review
				if other, ok := seenReviewRefs[key]; ok {
					addCoupled(tk, other)
				} else {
					seenReviewRefs[key] = tk
				}
			}
			return true
		})
	} else {
		for tk := range pendingDirty {
			seeds = append(seeds, tk)
		}
	}
	for _, tk := range seeds {
		msgs, fp, err := loadThread(tk)
		if err != nil {
			return nil, nil, nil, nil, nil, nil, err
		}
		if len(msgs) == 0 {
			continue
		}
		localIDs := make(map[string]struct{}, len(msgs))
		for i := range msgs {
			localIDs[msgs[i].ID] = struct{}{}
		}
		hasCoupling := false
		if ct := o.threads[tk]; ct != nil {
			for _, sib := range ct.prevComponent {
				if sib != tk && !deleted[sib] {
					addCoupled(tk, sib)
					hasCoupling = true
				}
			}
			for _, revKey := range ct.reviewRefs {
				for sib := range o.reviewRefThreads[revKey] {
					if sib != tk && !deleted[sib] {
						addCoupled(tk, sib)
						hasCoupling = true
					}
				}
			}
		}
		for i := range msgs {
			m := &msgs[i]
			if waiters := o.waitingRef[m.Namespace+"#"+m.ID]; len(waiters) > 0 {
				for wt := range waiters {
					if wt != tk && !deleted[wt] {
						addCoupled(tk, wt)
						hasCoupling = true
					}
				}
			}
			for _, ref := range m.Refs {
				if ref == "" {
					continue
				}
				if _, local := localIDs[ref]; local {
					continue
				}
				if target, ok := lookupTargetThread(m.Namespace, ref); ok && target != tk && !deleted[target] {
					addCoupled(tk, target)
					hasCoupling = true
				}
			}
			if m.Kind == format.KindReviewRequest {
				e := thread.Entry{Context: m.Context}
				if revRef, ok := thread.ReviewTaskRef(&e); ok {
					rk := m.Namespace + "#" + revRef
					for rt := range o.reviewRefThreads[rk] {
						if rt != tk && !deleted[rt] {
							addCoupled(tk, rt)
							hasCoupling = true
						}
					}
					if prev, exists := seenReviewRefs[rk]; exists && prev != tk && !deleted[prev] {
						addCoupled(tk, prev)
						hasCoupling = true
					} else if !exists {
						seenReviewRefs[rk] = tk
					}
				}
			}
		}
		if !hasCoupling {
			singleLoaded := map[threadKey][]Message{tk: msgs}
			singleFP := map[threadKey]threadFingerprint{tk: fp}
			o.reduceComponent(s, hr, project, cutoff, []threadKey{tk}, singleLoaded, singleFP, recomputeDirect)
		}
	}

	// Phase 2: expand any transitive links on clean targets not visited in
	// Phase 1, then reduce each coupled connected component once.
	if len(coupledSet) > 0 {
		coupledQueue := make([]threadKey, 0, len(coupledSet))
		for tk := range coupledSet {
			coupledQueue = append(coupledQueue, tk)
		}
		for qi := 0; qi < len(coupledQueue); qi++ {
			tk := coupledQueue[qi]
			if ct := o.threads[tk]; ct != nil {
				for _, sib := range ct.prevComponent {
					if !deleted[sib] && !coupledSet[sib] {
						addCoupled(tk, sib)
						coupledQueue = append(coupledQueue, sib)
					}
				}
				for _, revKey := range ct.reviewRefs {
					for sib := range o.reviewRefThreads[revKey] {
						if !deleted[sib] && !coupledSet[sib] {
							addCoupled(tk, sib)
							coupledQueue = append(coupledQueue, sib)
						}
					}
				}
			}
			if !pendingDirty[tk] {
				msgs, _, err := loadThread(tk)
				if err != nil {
					return nil, nil, nil, nil, nil, nil, err
				}
				localIDs := make(map[string]struct{}, len(msgs))
				for i := range msgs {
					localIDs[msgs[i].ID] = struct{}{}
				}
				for i := range msgs {
					m := &msgs[i]
					for wt := range o.waitingRef[m.Namespace+"#"+m.ID] {
						if !deleted[wt] && !coupledSet[wt] {
							addCoupled(tk, wt)
							coupledQueue = append(coupledQueue, wt)
						}
					}
					for _, ref := range m.Refs {
						if ref == "" {
							continue
						}
						if _, local := localIDs[ref]; local {
							continue
						}
						if target, ok := lookupTargetThread(m.Namespace, ref); ok && !deleted[target] && !coupledSet[target] {
							addCoupled(tk, target)
							coupledQueue = append(coupledQueue, target)
						}
					}
					if m.Kind == format.KindReviewRequest {
						e := thread.Entry{Context: m.Context}
						if revRef, ok := thread.ReviewTaskRef(&e); ok {
							rk := m.Namespace + "#" + revRef
							for rt := range o.reviewRefThreads[rk] {
								if !deleted[rt] && !coupledSet[rt] {
									addCoupled(tk, rt)
									coupledQueue = append(coupledQueue, rt)
								}
							}
							if prev, exists := seenReviewRefs[rk]; exists && !deleted[prev] && !coupledSet[prev] {
								addCoupled(tk, prev)
								coupledQueue = append(coupledQueue, prev)
							}
						}
					}
				}
			}
		}

		coupledKeys := make([]threadKey, 0, len(coupledSet))
		idxOf := make(map[threadKey]int, len(coupledSet))
		for tk := range coupledSet {
			idxOf[tk] = len(coupledKeys)
			coupledKeys = append(coupledKeys, tk)
		}
		parent := make([]int, len(coupledKeys))
		for i := range parent {
			parent[i] = i
		}
		find := func(x int) int {
			for parent[x] != x {
				parent[x] = parent[parent[x]]
				x = parent[x]
			}
			return x
		}
		for _, e := range coupledEdges {
			ra, rb := find(idxOf[e.a]), find(idxOf[e.b])
			if ra != rb {
				parent[rb] = ra
			}
		}
		comps := map[int][]threadKey{}
		for i, tk := range coupledKeys {
			r := find(i)
			comps[r] = append(comps[r], tk)
		}
		for _, comp := range comps {
			compLoaded := make(map[threadKey][]Message, len(comp))
			compFP := make(map[threadKey]threadFingerprint, len(comp))
			for _, tk := range comp {
				msgs, fp, err := loadThread(tk)
				if err != nil {
					return nil, nil, nil, nil, nil, nil, err
				}
				if len(msgs) > 0 {
					compLoaded[tk] = msgs
					compFP[tk] = fp
				}
			}
			for _, sub := range groupLoadedComponents(compLoaded) {
				o.reduceComponent(s, hr, project, cutoff, sub, compLoaded, compFP, recomputeDirect)
			}
		}
	}

	recomputeLatestDirect()
	if hr != nil && o.heldCollector == nil {
		o.retainPrefixes(loads)
	}

	o.recordMeta(s, project, prunedFP, cutoff)
	open, asks, openWork, mergedReviews, answered, withdrawn := o.emit(s, cfg, now, cutoff)
	return open, asks, openWork, mergedReviews, answered, withdrawn, nil
}

func cloneThreadSets(in map[string]map[threadKey]struct{}) map[string]map[threadKey]struct{} {
	out := make(map[string]map[threadKey]struct{}, len(in))
	for key, set := range in {
		out[key] = maps.Clone(set)
	}
	return out
}

func (o *ObligationState) recordMeta(s Snapshot, project string, prunedFP threadFingerprint, cutoff time.Time) {
	o.initialized = true
	o.lastGen = s.Generation
	o.lastPub = s.publication
	o.project = project
	o.prunedBefore = s.PrunedBefore
	o.prunedDigest = prunedFP
	if !cutoff.IsZero() && cutoff.After(o.maxCutoff) {
		o.maxCutoff = cutoff
	}
}

func (o *ObligationState) unregisterThread(tk threadKey, ct *cachedThread, recomputeDirect map[directPair]bool) {
	for _, refKey := range ct.extRefs {
		if set := o.waitingRef[refKey]; set != nil {
			delete(set, tk)
			if len(set) == 0 {
				delete(o.waitingRef, refKey)
			}
		}
	}
	for _, revKey := range ct.reviewRefs {
		if set := o.reviewRefThreads[revKey]; set != nil {
			delete(set, tk)
			if len(set) == 0 {
				delete(o.reviewRefThreads, revKey)
			}
		}
	}
	for _, dm := range ct.directMax {
		if cur, ok := o.latestDirect[dm.pair]; ok && !dm.at.Before(cur) {
			recomputeDirect[dm.pair] = true
		}
	}
}

func groupLoadedComponents(loaded map[threadKey][]Message) [][]threadKey {
	if len(loaded) == 0 {
		return nil
	}
	if len(loaded) == 1 {
		for tk := range loaded {
			return [][]threadKey{{tk}}
		}
	}
	keys := make([]threadKey, 0, len(loaded))
	indexOf := make(map[threadKey]int, len(loaded))
	for tk := range loaded {
		indexOf[tk] = len(keys)
		keys = append(keys, tk)
	}
	parent := make([]int, len(keys))
	for i := range parent {
		parent[i] = i
	}
	find := func(x int) int {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	union := func(a, b int) {
		ra, rb := find(a), find(b)
		if ra != rb {
			parent[rb] = ra
		}
	}

	ownerOfID := map[string]int{}
	ownerOfReview := map[string]int{}
	for idx, tk := range keys {
		for i := range loaded[tk] {
			m := &loaded[tk][i]
			ownerOfID[m.Namespace+"#"+m.ID] = idx
		}
	}
	for idx, tk := range keys {
		for i := range loaded[tk] {
			m := &loaded[tk][i]
			for _, ref := range m.Refs {
				if ref == "" {
					continue
				}
				if target, ok := ownerOfID[m.Namespace+"#"+ref]; ok && target != idx {
					union(idx, target)
				}
			}
			if m.Kind == format.KindReviewRequest {
				e := thread.Entry{Context: m.Context}
				if revRef, ok := thread.ReviewTaskRef(&e); ok {
					rk := m.Namespace + "#" + revRef
					if prev, ok := ownerOfReview[rk]; ok {
						union(idx, prev)
					} else {
						ownerOfReview[rk] = idx
					}
				}
			}
		}
	}

	groups := map[int][]threadKey{}
	for idx, tk := range keys {
		r := find(idx)
		groups[r] = append(groups[r], tk)
	}
	out := make([][]threadKey, 0, len(groups))
	for _, g := range groups {
		out = append(out, g)
	}
	return out
}

func (o *ObligationState) reduceComponent(
	s Snapshot,
	hr HistoryReader,
	project string,
	cutoff time.Time,
	comp []threadKey,
	loaded map[threadKey][]Message,
	loadedFP map[threadKey]threadFingerprint,
	recomputeDirect map[directPair]bool,
) {
	totalMsgs := 0
	for _, tk := range comp {
		totalMsgs += len(loaded[tk])
	}
	entries := make([]thread.Entry, 0, totalMsgs)
	msgByID := make(map[string]*Message, totalMsgs)

	var prevComp []threadKey
	if len(comp) > 1 {
		prevComp = slices.Clone(comp)
	}

	for _, tk := range comp {
		if old := o.threads[tk]; old != nil {
			o.unregisterThread(tk, old, recomputeDirect)
		}
		msgs := loaded[tk]
		localIDs := make(map[string]struct{}, len(msgs))
		for i := range msgs {
			localIDs[msgs[i].ID] = struct{}{}
		}
		var extSeen map[string]struct{}
		var revSeen map[string]struct{}
		var extRefs []string
		var reviewRefs []string
		var directMax map[directPair]time.Time

		for i := range msgs {
			m := &msgs[i]
			e := obligationEntry(*m, project)
			entries = append(entries, e)
			msgByID[m.ID] = m
			if o.heldCollector == nil && !e.RawTime.IsZero() {
				thread.VisitEntryDirectParties(&e, func(sender, recipient thread.Participant) {
					pair := directPair{namespace: m.Namespace, sender: sender, recipient: recipient}
					if directMax == nil {
						directMax = map[directPair]time.Time{}
					}
					if prev, ok := directMax[pair]; !ok || e.RawTime.After(prev) {
						directMax[pair] = e.RawTime
					}
					if prev, ok := o.latestDirect[pair]; !ok || e.RawTime.After(prev) {
						o.latestDirect[pair] = e.RawTime
					}
				})
			}
			for _, ref := range m.Refs {
				if ref == "" {
					continue
				}
				if _, local := localIDs[ref]; local {
					continue
				}
				rk := m.Namespace + "#" + ref
				if extSeen == nil {
					extSeen = map[string]struct{}{}
				}
				if _, dup := extSeen[rk]; !dup {
					extSeen[rk] = struct{}{}
					extRefs = append(extRefs, rk)
				}
			}
			if m.Kind == format.KindReviewRequest {
				if revRef, ok := thread.ReviewTaskRef(&e); ok {
					rk := m.Namespace + "#" + revRef
					if revSeen == nil {
						revSeen = map[string]struct{}{}
					}
					if _, dup := revSeen[rk]; !dup {
						revSeen[rk] = struct{}{}
						reviewRefs = append(reviewRefs, rk)
					}
				}
			}
		}

		var directSlice []directPairTime
		if len(directMax) > 0 {
			directSlice = make([]directPairTime, 0, len(directMax))
			for pair, at := range directMax {
				directSlice = append(directSlice, directPairTime{pair: pair, at: at})
			}
		}
		ct := &cachedThread{
			fp:            loadedFP[tk],
			seenStamp:     o.stamp,
			reducedAt:     o.stamp,
			extRefs:       extRefs,
			reviewRefs:    reviewRefs,
			prevComponent: prevComp,
			directMax:     directSlice,
		}
		o.threads[tk] = ct
		for _, rk := range extRefs {
			set := o.waitingRef[rk]
			if set == nil {
				set = map[threadKey]struct{}{}
				o.waitingRef[rk] = set
			}
			set[tk] = struct{}{}
		}
		for _, rk := range reviewRefs {
			set := o.reviewRefThreads[rk]
			if set == nil {
				set = map[threadKey]struct{}{}
				o.reviewRefThreads[rk] = set
			}
			set[tk] = struct{}{}
		}
	}

	obligations := thread.ReduceObligationsOnly(entries, time.Time{}, s.Pruned)
	if o.heldCollector != nil {
		o.heldCollector(obligations, msgByID, comp, loaded)
		return
	}
	if hr == nil && s.evidence != nil {
		recoveredNews := false
		for _, ob := range obligations {
			if ob.Closed || ob.Opener.NewsBy != "" || (!cutoff.IsZero() && ob.Opener.RawTime.Before(cutoff)) {
				continue
			}
			if news := s.messageEnvelope(msgByID[ob.Opener.ID].Key).NewsBy; news != "" {
				ob.Opener.NewsBy = news
				recoveredNews = true
			}
		}
		if recoveredNews {
			obligations = thread.ReduceObligationsOnly(entries, time.Time{}, s.Pruned)
		}
	}

	// Build lastRef index lazily only when this component has at least one
	// non-expired open non-human todo/review_request obligation.
	var lastRefReplies map[string][]*Message
	for _, ob := range obligations {
		if ob.Closed || ob.Owner.Handle == reservedHuman {
			continue
		}
		if !cutoff.IsZero() && ob.Opener.RawTime.Before(cutoff) {
			continue
		}
		m := msgByID[ob.Opener.ID]
		if m.Kind == "todo" || m.Kind == "review_request" {
			if lastRefReplies == nil {
				lastRefReplies = map[string][]*Message{}
			}
			lastRefReplies[m.ID] = nil
		}
	}
	if lastRefReplies != nil {
		for _, tk := range comp {
			msgs := loaded[tk]
			for i := range msgs {
				m := &msgs[i]
				if n := len(m.Refs); n > 0 {
					ref := m.Refs[n-1]
					if _, wanted := lastRefReplies[ref]; wanted {
						lastRefReplies[ref] = append(lastRefReplies[ref], m)
					}
				}
			}
		}
	}

	for _, ob := range obligations {
		m := *msgByID[ob.Opener.ID]
		tk := threadKey{namespace: m.Namespace, thread: m.Thread}
		ct := o.threads[tk]
		if ct == nil {
			continue
		}
		if ob.Closed {
			if ref := withdrawnDispatchPR(ob); ref != "" {
				ct.withdrawnPRs = append(ct.withdrawnPRs, ref)
			}
			if ob.ClosedBy != nil && ob.Owner.Handle == reservedHuman && ob.ClosedBy.From == reservedHuman {
				dm := m
				if hr == nil && s.evidence != nil {
					if _, present := dm.Context["decision"]; present {
						dm = s.messageEnvelope(m.Key)
					}
				}
				if ref, ok := answeredDoorRef(dm, ob); ok {
					ct.answeredDoors = append(ct.answeredDoors, ref)
				}
			}
			continue
		}

		if !cutoff.IsZero() && ob.Opener.RawTime.Before(cutoff) {
			continue
		}

		env := m
		if hr == nil && s.evidence != nil {
			env = s.messageEnvelope(m.Key)
		}
		env.Body = ""
		env.Derived = nil

		human := ob.Owner.Handle == reservedHuman
		blocked := false
		progressKey := ""
		ownerRoot := ""
		if !human && (env.Kind == "todo" || env.Kind == "review_request") {
			progressKey, blocked = openWorkProgress(env, Participant(ob.Owner), lastRefReplies[env.ID], project)
			for _, cp := range env.Copies {
				if cp.Session == ob.Owner.Session && slices.Contains(cp.Agents, ob.Owner.Handle) {
					ownerRoot = cp.Root
					break
				}
			}
		}
		var requesterRoot string
		var requesterSettleEligible bool
		var handoffCtx map[string]any
		if env.Kind == format.KindReviewRequest {
			requesterRoot, requesterSettleEligible = mergedReviewRequesterRoot(env, Participant(ob.Requester), Participant(ob.Owner))
			if raw, ok := env.Context[boardcontract.HandoffKey]; ok {
				handoffCtx = map[string]any{boardcontract.HandoffKey: raw}
				if taskRaw, hasTask := env.Context[format.TaskRefKey]; hasTask {
					handoffCtx[format.TaskRefKey] = taskRaw
				}
			}
		}
		var taskRefCtx map[string]any
		if raw, ok := env.Context[format.TaskRefKey]; ok {
			taskRefCtx = map[string]any{format.TaskRefKey: raw}
		}
		var ans *ObligationFacts
		var question *Message
		if human {
			ans = obligationAnswer(ob)
			if env.Kind == "question" {
				q := env
				question = &q
			}
		}
		ct.openObs = append(ct.openObs, cachedOpenOb{
			key:                     m.Key,
			obligationKey:           ob.Key,
			id:                      env.ID,
			namespace:               m.Namespace,
			kind:                    env.Kind,
			ruling:                  slices.Contains(env.Labels, "ruling"),
			subject:                 env.Subject,
			thread:                  ob.Opener.Thread,
			ownerRoot:               ownerRoot,
			requesterRoot:           requesterRoot,
			requesterSettleEligible: requesterSettleEligible,
			fromProject:             env.FromProject,
			replyProject:            env.ReplyProject,
			contextError:            env.ContextError,
			taskRefContext:          taskRefCtx,
			handoffContext:          handoffCtx,
			from:                    Participant(ob.Requester),
			owner:                   Participant(ob.Owner),
			human:                   human,
			ownerReplied:            ob.OwnerReplied,
			opened:                  ob.Opener.RawTime,
			replyBy:                 replyTime(env),
			newsBy:                  deadlineTime(env.NewsBy),
			hasNewsBy:               ob.Opener.NewsBy != "",
			blocked:                 blocked,
			progressKey:             progressKey,
			answer:                  ans,
			question:                question,
		})
	}
}

func (o *ObligationState) emit(s Snapshot, cfg Config, now, cutoff time.Time) (map[string]bool, []Ask, []openWorkAsk, []mergedReviewAsk, map[string]bool, map[string]bool) {
	open := map[string]bool{}
	asks := []Ask{}
	openWork := []openWorkAsk{}
	mergedReviews := []mergedReviewAsk{}
	answeredDoors := map[string]bool{}
	withdrawnPRs := map[string]bool{}
	mergedIdx := s.mergedReviewIndex(cfg, now)
	for _, ct := range o.threads {
		for _, ref := range ct.answeredDoors {
			answeredDoors[ref] = true
		}
		for _, ref := range ct.withdrawnPRs {
			withdrawnPRs[ref] = true
		}
		for i := range ct.openObs {
			co := &ct.openObs[i]
			if s.Dismissed[co.key] {
				continue
			}
			if !cutoff.IsZero() && co.opened.Before(cutoff) {
				continue
			}
			open[co.key] = true
			ctx := co.taskRefContext
			if co.handoffContext != nil {
				ctx = co.handoffContext
			}
			checkMsg := Message{
				Kind:         co.kind,
				FromProject:  co.fromProject,
				ReplyProject: co.replyProject,
				ContextError: co.contextError,
				Context:      ctx,
			}
			mergedPR, headBound, mergedHead := mergedIdx.match(checkMsg)
			if mergedHead && !co.requesterSettleEligible {
				mergedHead = false
			}
			closedBead := !headBound && s.closedRequestBead(checkMsg) != ""
			if mergedHead {
				mergedReviews = append(mergedReviews, mergedReviewAsk{
					root:      co.requesterRoot,
					Key:       co.key,
					ID:        co.id,
					Subject:   co.subject,
					Thread:    co.thread,
					Requester: co.from,
					Owner:     co.owner,
					Opened:    co.opened.UTC(),
					PR:        mergedPR,
				})
			} else if !co.human && !closedBead && (co.kind == "todo" || co.kind == "review_request") {
				openWork = append(openWork, openWorkAsk{
					root:          co.ownerRoot,
					taskRef:       taskRefFromContext(co.taskRefContext),
					progressKey:   co.progressKey,
					progressKnown: true,
					blocked:       co.blocked,
					Key:           co.key,
					obligationKey: co.obligationKey,
					Kind:          co.kind,
					Subject:       co.subject,
					Owner:         co.owner,
					Opened:        co.opened.UTC(),
					Requester:     co.from.Handle,
					Thread:        co.thread,
				})
			}
			if !co.human && co.replyBy.IsZero() && co.newsBy.IsZero() {
				continue
			}
			ownerReplied := co.ownerReplied
			if !ownerReplied && co.hasNewsBy {
				pair := directPair{
					namespace: co.namespace,
					sender:    thread.Participant(co.owner),
					recipient: thread.Participant(co.from),
				}
				if latest, ok := o.latestDirect[pair]; ok && latest.After(co.opened) {
					ownerReplied = true
				}
			}
			ask := Ask{
				Key: co.key, Kind: co.kind, Ruling: co.ruling, Subject: co.subject,
				From: co.from, Owner: co.owner, Human: co.human,
				Opened: co.opened.UTC(), ReplyBy: co.replyBy, NewsBy: co.newsBy,
				OwnerReplied: ownerReplied, closedBead: closedBead, mergedHead: mergedHead,
			}
			if co.human {
				ask.answer = co.answer
				if co.question != nil {
					q := *co.question
					ask.question = &q
				}
			}
			asks = append(asks, ask)
		}
	}
	sortOpenWork(openWork)
	sortMergedReviews(mergedReviews)
	sortAsks(asks)
	return open, asks, openWork, mergedReviews, answeredDoors, withdrawnPRs
}

func openWorkProgress(opener Message, owner Participant, replies []*Message, project string) (string, bool) {
	if len(replies) == 0 {
		return "", false
	}
	idx := requestIndex{project: project}
	var best *Message
	var bestTime time.Time
	var bestDated bool
	for _, rm := range replies {
		if rm.Namespace != opener.Namespace || rm.Kind != format.KindStatus {
			continue
		}
		if p, ok := idx.senderOf(*rm); !ok || p != owner {
			continue
		}
		if thread.OwnerCloses(opener.Kind, rm.Kind, rm.Labels) {
			continue
		}
		rt, dated := messageTime(*rm)
		if best == nil ||
			(dated != bestDated && dated) ||
			(dated == bestDated && ((dated && !rt.Equal(bestTime) && rt.After(bestTime)) || ((!dated || rt.Equal(bestTime)) && rm.ID > best.ID))) {
			best = rm
			bestTime = rt
			bestDated = dated
		}
	}
	if best == nil {
		return "", false
	}
	blocked := slices.Contains(best.Labels, "blocked") || slices.ContainsFunc(best.Labels, func(label string) bool { return strings.HasPrefix(label, "blocked-") })
	return best.Key, blocked
}

func (fp *threadFingerprint) add(h uint64) {
	fp.count++
	fp.xor ^= h
	fp.sum += mixHash64(h)
}

func mixHash64(x uint64) uint64 {
	x += 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

const (
	fnvOffset64 = 14695981039346656037
	fnvPrime64  = 1099511628211
)

func fnvAddString(h uint64, s string) uint64 {
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= fnvPrime64
	}
	h ^= 0xff
	h *= fnvPrime64
	return h
}

func hashMessageMeta(m Message) uint64 {
	h := uint64(fnvOffset64)
	h = fnvAddString(h, m.Key)
	h = fnvAddString(h, m.EvidenceHash)
	h = fnvAddString(h, m.Root)
	h = fnvAddString(h, m.Session)
	h = fnvAddString(h, m.Created)
	for i := range m.Copies {
		h = fnvAddString(h, m.Copies[i].Root)
		h = fnvAddString(h, m.Copies[i].Session)
		for _, a := range m.Copies[i].Agents {
			h = fnvAddString(h, a)
		}
		h ^= 0xfe
		h *= fnvPrime64
	}
	// Synthetic in-memory snapshots in tests may omit EvidenceHash; include
	// envelope fields so mutations remain visible.
	if m.EvidenceHash == "" {
		h = fnvAddString(h, m.ID)
		h = fnvAddString(h, m.Thread)
		h = fnvAddString(h, m.Kind)
		h = fnvAddString(h, m.From)
		h = fnvAddString(h, m.Subject)
		h = fnvAddString(h, m.ReplyBy)
		h = fnvAddString(h, m.NewsBy)
		h = fnvAddString(h, m.ReplyTo)
		h = fnvAddString(h, m.ReplyProject)
		h = fnvAddString(h, m.FromProject)
		h = fnvAddString(h, m.ContextError)
		for _, to := range m.To {
			h = fnvAddString(h, to)
		}
		for _, ref := range m.Refs {
			h = fnvAddString(h, ref)
		}
		for _, lbl := range m.Labels {
			h = fnvAddString(h, lbl)
		}
	}
	return h
}

func fingerprintPrunedIDs(pruned map[string]time.Time) threadFingerprint {
	var fp threadFingerprint
	for id := range pruned {
		fp.add(fnvAddString(fnvOffset64, id))
	}
	return fp
}

// watchHistoryPruner is the store-side mutation and observation hook used by
// pruneWatchHistory when a Snapshot is backed by a watch index instead of a
// materialized Messages map.
type watchHistoryPruner interface {
	HistoryReader
	watchHistoryActive() bool
	dropWatchMessage(key string)
	historyObservation(key string) (MessageObservation, bool)
}

// pruneWatchHistory executes pruneHistory's exact retention policy over a
// watch-indexed Snapshot without materializing all messages in memory. When
// s is backed by s.Messages, it delegates to pruneHistory directly.
func (s *Snapshot) pruneWatchHistory(ctx context.Context, excess int, cost func(Message) int) (bool, error) {
	if excess <= 0 {
		return false, nil
	}
	if p, ok := any(s).(watchHistoryPruner); ok && p.watchHistoryActive() {
		return s.pruneWithHistory(ctx, p, excess, cost)
	}
	return s.pruneHistory(excess, cost), nil
}

type historyBaseRowLenReader interface {
	historyBaseRowLen(key string) (int, bool)
}

func (s Snapshot) historyBaseRowLen(key string) (int, bool) {
	if s.watch == nil {
		return 0, false
	}
	if _, changed := s.Messages[key]; changed {
		return 0, false
	}
	span := s.watch.baseLocation(key)
	return int(span.length), span.length > 0
}

func (s *Snapshot) pruneWithHistory(ctx context.Context, p watchHistoryPruner, excess int, cost func(Message) int) (bool, error) {
	if excess <= 0 {
		return false, nil
	}
	held, err := s.heldMessagesWithHistory(ctx, p)
	if err != nil {
		return false, err
	}
	type candidate struct {
		key     string
		created time.Time
	}
	var candidates []candidate
	p.HistoryRange(func(m Message) bool {
		created, ok := format.IDTime(m.ID)
		if !ok || held[m.Key] {
			return true
		}
		candidates = append(candidates, candidate{key: m.Key, created: created})
		return true
	})
	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].created.Equal(candidates[j].created) {
			return candidates[i].created.Before(candidates[j].created)
		}
		return candidates[i].key < candidates[j].key
	})
	labels := map[string][]string{}
	for key, label := range s.RequestLabels {
		labels[label.MessageKey] = append(labels[label.MessageKey], key)
	}
	if s.PrunedIDs == nil {
		s.PrunedIDs = map[string]time.Time{}
	}
	var retired []string
	dropped := map[string]bool{}
	freed := 0
	var encBuf bytes.Buffer
	enc := json.NewEncoder(&encBuf)
	baseLenReader, _ := p.(historyBaseRowLenReader)
	for _, c := range candidates {
		if freed >= excess {
			break
		}
		meta, ok := p.HistoryMeta(c.key)
		if !ok {
			return false, fmt.Errorf("message not found: %s", c.key)
		}
		if cost != nil {
			freed += cost(meta)
		} else {
			rowLen := 0
			if baseLenReader != nil {
				if n, ok := baseLenReader.historyBaseRowLen(c.key); ok {
					rowLen = n
				}
			}
			if rowLen == 0 {
				m, err := p.HistoryLoad(ctx, c.key)
				if err != nil {
					return false, err
				}
				m.Body = ""
				encBuf.Reset()
				_ = enc.Encode(m)
				rowLen = max(0, encBuf.Len()-1)
			}
			obs, _ := p.historyObservation(c.key)
			encBuf.Reset()
			_ = enc.Encode(obs)
			obsLen := max(0, encBuf.Len()-1)
			freed += rowLen + obsLen + 2*len(c.key) - len(meta.ID)
		}
		for _, label := range labels[c.key] {
			if cost == nil {
				encBuf.Reset()
				_ = enc.Encode(s.RequestLabels[label])
				freed += max(0, encBuf.Len()-1) + len(label)
			}
			delete(s.RequestLabels, label)
		}
		p.dropWatchMessage(c.key)
		dropped[c.key] = true
		delete(s.Dismissed, c.key)
		delete(s.ActionCancelled, c.key)
		s.PrunedIDs[meta.ID] = c.created
		retired = append(retired, meta.EvidenceHash)
	}
	if len(retired) == 0 {
		return false, nil
	}
	if horizon := s.PublishedAt.Add(-prunedIDHorizon); horizon.After(s.PrunedBefore) {
		s.PrunedBefore = horizon
	}
	for id, created := range s.PrunedIDs {
		if s.belowPrunedFloor(created) {
			delete(s.PrunedIDs, id)
		}
	}
	s.retireEvidenceWithHistory(p, dropped, retired)
	return true, nil
}

func (s *Snapshot) heldMessagesWithHistory(ctx context.Context, p HistoryReader) (map[string]bool, error) {
	held := map[string]bool{}

	// Active standing orders and withdrawals naming unpruned orders.
	var orderKeys []string
	withdrawn := map[string]bool{}
	var loadErr error
	p.HistoryRange(func(m Message) bool {
		if m.Thread == instruction.CaptureThread && m.Kind == format.KindEvent {
			full := m
			if full.Context == nil {
				var err error
				if full, err = loadHistoryEnvelope(ctx, p, m.Key); err != nil {
					loadErr = err
					return false
				}
			}
			if hasInstructionLifecycle(full) {
				held[m.Key] = true
			}
		}
		if m.From != reservedHuman || m.Kind != format.KindDecision {
			return true
		}
		full, err := loadHistoryEnvelope(ctx, p, m.Key)
		if err != nil {
			loadErr = err
			return false
		}
		if !ownerDecision(full) {
			return true
		}
		if _, imported := full.Context[instruction.StandingOrderImportContext]; imported {
			// Imported orders stay on the board after a withdrawal or replacement.
			// A replay does not need this: an import reads the mailbox.
			held[full.Key] = true
		}
		switch {
		case slices.Contains(full.Labels, WithdrawOrderLabel):
			for _, ref := range full.Refs {
				withdrawn[full.Namespace+"#"+ref] = true
				if validMessageID(ref) && !s.Pruned(ref) {
					held[full.Key] = true
				}
			}
		case slices.Contains(full.Labels, StandingOrderLabel):
			orderKeys = append(orderKeys, full.Key)
		}
		return true
	})
	if loadErr != nil {
		return nil, loadErr
	}
	for _, key := range orderKeys {
		if !withdrawn[key] {
			held[key] = true
		}
	}

	for _, task := range s.Tasks {
		for _, key := range task.Attachments {
			held[key] = true
		}
		for _, b := range task.ModelAttachments {
			held[b.Unit.MessageKey] = true
		}
	}
	for _, u := range s.Suggestions.Units {
		held[u.MessageKey] = true
	}
	for _, p := range s.Suggestions.Proposals {
		held[p.Unit.MessageKey] = true
	}
	for key, withdrawal := range s.Withdrawals {
		held[key] = true
		held[withdrawal] = true
	}

	// Open obligations within the prune horizon, plus every message whose Refs
	// names one of those openers. Reduce serially component-by-component and
	// record held openers and referrers directly from the loaded component
	// without retaining cached obligations or re-reading threads.
	horizon := s.PublishedAt.Add(-prunedIDHorizon)
	obs := NewObligationState()
	obs.serialLoad = true
	obs.heldCollector = func(obligations []*thread.Obligation, msgByID map[string]*Message, comp []threadKey, loaded map[threadKey][]Message) {
		var open map[string]bool
		for _, ob := range obligations {
			if ob.Closed {
				continue
			}
			m := msgByID[ob.Opener.ID]
			if m == nil {
				continue
			}
			if at, ok := format.IDTime(m.ID); !ok || !at.Before(horizon) {
				held[m.Key] = true
				if open == nil {
					open = map[string]bool{}
				}
				open[m.Namespace+"#"+m.ID] = true
			}
		}
		if len(open) == 0 {
			return
		}
		for _, tk := range comp {
			msgs := loaded[tk]
			for i := range msgs {
				m := &msgs[i]
				if held[m.Key] {
					continue
				}
				if slices.ContainsFunc(m.Refs, func(ref string) bool { return open[m.Namespace+"#"+ref] }) {
					held[m.Key] = true
				}
			}
		}
	}
	if _, _, _, _, _, err := obs.projectWithHistory(ctx, *s, p, time.Time{}); err != nil {
		return nil, err
	}

	// Match heldMessages for an answered two-way decision whose away-paused
	// overrule clock is live. Load only decision envelopes, then keep their
	// direct owner replies without retaining unrelated history.
	now := time.Now().UTC()
	pausedDecisions := map[string]bool{}
	pausedThreads := map[string]bool{}
	p.HistoryRange(func(m Message) bool {
		if m.Kind != format.KindDecision || m.From == reservedHuman {
			return true
		}
		created, err := time.Parse(time.RFC3339Nano, m.Created)
		if err != nil {
			return true
		}
		deadline := created.Add(decidedWindow(s.Input.Config))
		paused := pausedDeadline(created, deadline, s.AwayPeriods)
		if !paused.After(deadline) || !paused.After(now) {
			return true
		}
		full, err := loadHistoryEnvelope(ctx, p, m.Key)
		if err != nil {
			loadErr = err
			return false
		}
		if s.awayPausedDecision(full, now) {
			pausedDecisions[m.ID] = true
			pausedThreads[m.Thread] = true
			held[m.Key] = true
		}
		return true
	})
	if loadErr != nil {
		return nil, loadErr
	}
	for thread := range pausedThreads {
		p.HistoryThread(thread, func(m Message) bool {
			if m.From != reservedHuman {
				return true
			}
			full, err := loadHistoryEnvelope(ctx, p, m.Key)
			if err != nil {
				loadErr = err
				return false
			}
			if len(full.Refs) > 0 && pausedDecisions[full.Refs[len(full.Refs)-1]] {
				held[m.Key] = true
			}
			return true
		})
		if loadErr != nil {
			return nil, loadErr
		}
	}
	return held, nil
}

func (s *Snapshot) retireEvidenceWithHistory(p HistoryReader, dropped map[string]bool, hashes []string) {
	if len(hashes) == 0 {
		return
	}
	stillRetired := make(map[string]bool, len(hashes))
	for _, hash := range hashes {
		if hash != "" {
			stillRetired[hash] = true
		}
	}
	if len(stillRetired) == 0 {
		return
	}
	p.HistoryRange(func(m Message) bool {
		if dropped[m.Key] {
			return true
		}
		delete(stillRetired, m.EvidenceHash)
		return len(stillRetired) > 0
	})
	if len(stillRetired) == 0 {
		return
	}
	if s.RetiredEvidence == nil {
		s.RetiredEvidence = map[string]uint64{}
	}
	for hash := range stillRetired {
		s.RetiredEvidence[hash] = 0
	}
}
