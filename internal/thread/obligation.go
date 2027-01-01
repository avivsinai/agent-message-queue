package thread

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/route"
)

// Obligation states while an obligation is open.
const (
	StatePending      = "pending"
	StateAcknowledged = "acknowledged"
)

const (
	// A continuation whose direct target is not in the entries is looked up
	// by file name: at most this many missing hops per message and lookups
	// per reduction.
	maxHops    = 8
	maxLookups = 512
)

// UnsettledParent is the ambiguity reason for a same-kind reply whose
// parent's lineage is not settled at its created time.
const UnsettledParent = "parent lineage not settled at created time"

// SettledThrough is the requester-closing label that closes its own anchor
// request and every older open request of the same requester/owner pair in
// the same thread. `amq thread settle` produces one such decision per
// (thread, owner). The label also closes the anchor itself through the
// requester-closer table.
const SettledThrough = "settled-through"

const SettledForContextKey = "settled_for"

// OwnerWithdrawal identifies the passive decision by which the project
// owner withdraws a request on the named requester's behalf. Reason is a
// human-readable explanation, not an inferred health or retirement state.
type OwnerWithdrawal struct {
	Requester string
	Reason    string
}

// OwnerWithdrawalFrom validates one owner settlement. A different agent,
// even a lead written under an agent handle, gains no other's authority.
// ownerWithdraws restricts a host-qualified user to that host's requester.
func OwnerWithdrawalFrom(msg *Entry) (OwnerWithdrawal, bool) {
	sender := senderOf(msg)
	host, hostOwner := strings.CutSuffix(sender.Handle, "/"+HumanHandle)
	if sender.Project != "" || (sender.Handle != HumanHandle && (!hostOwner || host == "" || strings.Contains(host, "/"))) ||
		msg.Kind != "decision" || !hasClosingLabel(msg.Labels, SettledThrough) {
		return OwnerWithdrawal{}, false
	}
	requester, _ := msg.Context[SettledForContextKey].(string)
	if requester == "" {
		return OwnerWithdrawal{}, false
	}
	if hostOwner {
		requester = host + "/" + requester
	}
	withdrawal := OwnerWithdrawal{Requester: requester}
	withdrawal.Reason, _ = msg.Context["settlement_reason"].(string)
	return withdrawal, true
}

// DefaultObligationMaxAge is the default window for reporting open obligations.
const DefaultObligationMaxAge = 14 * 24 * time.Hour

// OpenerKinds are the kinds that open an obligation for each recipient.
var OpenerKinds = []string{format.KindReviewRequest, format.KindQuestion, format.KindTodo}

// closingLabels make a message terminal: it never opens an obligation.
var closingLabels = []string{SettledThrough, "done", "merged", "closed", "wontfix", "withdrawn"}

// Participant is one party to an obligation. Project is empty for the
// project under scan; Session is empty for a base root. Handles alone never
// identify a participant.
type Participant struct {
	Project string `json:"project"`
	Session string `json:"session"`
	Handle  string `json:"handle"`
}

// Obligation is the debt of one recipient (Owner) to the sender
// (Requester) of one opener message.
type Obligation struct {
	Key       string
	Opener    *Entry
	Owner     Participant
	Requester Participant
	State     string
	Closed    bool
	// ClosedBy is the message that closed the obligation.
	ClosedBy *Entry
	// Expired marks an opener created before the reduction's cutoff.
	Expired bool
	Last    *Entry
	// OwnerReplied reports whether a watched opener received news from its
	// owner addressed to its requester. A message that does not reference
	// the opener must go from the owner to the requester as the same two
	// participants, session and project included.
	OwnerReplied bool
}

// HumanHandle is the reserved handle of the human in every project: it
// may act for an owner by exact reference.
const HumanHandle = "user"

// OwnerCarrierHandle identifies a mailbox that carries owner prompts and replies.
const (
	BuzzCarrierHandle   = "buzz"
	RemoteCarrierHandle = "amq-remote"
)

// Open reports whether the obligation is still owed: neither closed nor
// created before the cutoff.
func (ob *Obligation) Open() bool {
	return !ob.Closed && !ob.Expired
}

// Skipped is a message whose header cannot be reduced.
type Skipped struct {
	Path  string `json:"path"`
	Error string `json:"error"`
}

// Unresolved is a message whose lineage reaches no root.
type Unresolved struct {
	ID         string `json:"id"`
	Session    string `json:"session"`
	From       string `json:"from"`
	Kind       string `json:"kind"`
	MissingRef string `json:"missing_ref"`
	Reason     string `json:"reason"` // missing, skipped, or cycle
}

// Ambiguous is a message whose effect on obligations cannot be decided.
type Ambiguous struct {
	ID         string   `json:"id"`
	Session    string   `json:"session"`
	From       string   `json:"from"`
	Reason     string   `json:"reason"`
	Candidates []string `json:"candidates"`
}

// RoutedOpener is an opener with a recipient outside the scanned roots.
type RoutedOpener struct {
	ID      string `json:"id"`
	Session string `json:"session"`
	// Closed is set when the scanned mail holds the requester's own closing
	// message, or a closing reply to the requester from each routed recipient.
	Closed bool `json:"-"`
	// ClosedBy is the message that closed the last routed recipient.
	ClosedBy *Entry `json:"-"`
}

// Reduction is the result of ReduceObligations: every obligation in opener
// created order, then id, and what the reduction could not judge.
type Reduction struct {
	Obligations       []*Obligation
	RoutedObligations []*Obligation
	Skipped           []Skipped
	Unresolved        []Unresolved
	Ambiguous         []Ambiguous
	Outbound          map[string]int // routed openers per sender session
	OutboundOpeners   []RoutedOpener
	Deferred          map[string]int // actions deferred for clock skew per sender session

	roots           []ScanRoot
	cutoff          time.Time
	settled         func(id string) bool
	omitDiagnostics bool
	records         map[string]*record
	order           []*record
	byThread        map[string][]*Obligation
	reviews         map[reviewKey]*Obligation
	lookups         int
}

type reviewKey struct {
	ref              string
	requester, owner Participant
}

// record is one message with its resolved sender, its direct parent, and
// the obligations whose lineage it belongs to.
type record struct {
	entry             *Entry
	sender            Participant
	hops              int     // records read by name on the way to this one
	parent            *record // direct target (last ref); nil without refs or when missing
	opens             []string
	lineage           []*Obligation
	ready             bool        // lineage is settled
	waiters           []*record   // messages whose acting waits for this lineage
	unresolved        *Unresolved // set when the lineage reaches no root
	routed            []string    // routed recipients without a closing reply
	routedObligations []*Obligation
	routedAt          int     // 1 + index in OutboundOpeners of a routed opener
	routedVia         *record // nearest routed opener of a reply's chain
	classified        bool
	visiting          bool
}

// ScanObligations reads the message headers under scanRoots, skipping
// files stamped before a nonzero cutoff, and reduces them to obligations.
func ScanObligations(scanRoots []ScanRoot, cutoff time.Time, onError func(string, error) error) (ScanResult, *Reduction, error) {
	scan, err := CollectAll(scanRoots, cutoff, nil, onError)
	if err != nil {
		return ScanResult{}, nil, err
	}
	return scan, ReduceObligations(scanRoots, scan.Entries, cutoff, nil), nil
}

// ReduceObligationsOnly reduces entries identically to ReduceObligations with
// nil roots, omitting diagnostic slices (Ambiguous, Unresolved, Skipped) that
// callers consuming only Obligations discard.
func ReduceObligationsOnly(entries []Entry, cutoff time.Time, settled func(id string) bool) []*Obligation {
	return reduceObligations(nil, entries, cutoff, settled, true).Obligations
}

func reduceObligations(roots []ScanRoot, entries []Entry, cutoff time.Time, settled func(id string) bool, omitDiagnostics bool) *Reduction {
	red := &Reduction{
		roots: roots, cutoff: cutoff, settled: settled, omitDiagnostics: omitDiagnostics,
		Outbound: map[string]int{}, Deferred: map[string]int{},
		byThread: map[string][]*Obligation{}, reviews: map[reviewKey]*Obligation{},
	}
	if !omitDiagnostics {
		red.Skipped, red.Unresolved, red.Ambiguous, red.OutboundOpeners = []Skipped{}, []Unresolved{}, []Ambiguous{}, []RoutedOpener{}
	}
	red.run(entries)
	return red
}

// ReduceObligations applies the obligation rules to entries in one pass in
// created order, then id. A direct target missing from entries is read by
// name from roots; with no roots nothing is read. An opener created before a
// nonzero cutoff is Expired. A direct target that is missing and for which
// settled reports true is a settled root outside entries: the message's
// lineage reaches it and holds no obligation; settled may be nil.
//
// The same owner-withdrawal authority applies wherever the settled-through
// anchor's lineage is processed, including deferred lineage after clock skew.
//
// A message with refs ending at a settled-through requester marker closes the
// anchor obligation of that requester/owner pair and every open obligation of
// the same pair in the same thread created at or before it.
//
// Every header is classified from headers alone before the pass: its direct
// parent and whether its lineage reaches a root. Openers open at their own
// created time, so no opener waits for its parent. A message without refs
// that opens nothing is matched against the obligations open at that moment.
// A message with refs acts on its parent's lineage as soon as that lineage
// is settled; when the parent's lineage settles later (clock skew), the
// action is deferred until then and counted in Deferred.
func ReduceObligations(roots []ScanRoot, entries []Entry, cutoff time.Time, settled func(id string) bool) *Reduction {
	return reduceObligations(roots, entries, cutoff, settled, false)
}

func (red *Reduction) add(entry *Entry) *record {
	rec := &record{entry: entry, sender: senderOf(entry)}
	red.records[entry.ID] = rec
	return rec
}

func (red *Reduction) run(entries []Entry) {
	red.records = make(map[string]*record, len(entries))
	red.order = make([]*record, len(entries))
	pool := make([]record, len(entries))
	for i := range entries {
		rec := &pool[i]
		rec.entry = &entries[i]
		rec.sender = senderOf(&entries[i])
		red.records[entries[i].ID] = rec
		red.order[i] = rec
	}

	// Load: read each missing direct parent by name, so the message set is
	// fixed before anything is classified.
	for i := 0; i < len(red.order); i++ {
		if refs := red.order[i].entry.Refs; len(refs) > 0 {
			if found := red.lookup(refs[len(refs)-1], red.order[i]); found != nil {
				red.order = append(red.order, found)
			}
		}
	}
	sort.SliceStable(red.order, func(i, j int) bool {
		return lessEntries(red.order[i].entry, red.order[j].entry)
	})

	// Classify from headers alone: the direct parent, whether the lineage
	// reaches a root, and the recipients each message opens for.
	for _, rec := range red.order {
		if refs := rec.entry.Refs; len(refs) > 0 {
			rec.parent = red.records[refs[len(refs)-1]]
		}
	}
	for _, rec := range red.order {
		red.classifyLineage(rec)
	}

	for _, rec := range red.order {
		msg := rec.entry
		if msg.RawTime.IsZero() {
			if !red.omitDiagnostics {
				red.Skipped = append(red.Skipped, Skipped{Path: msg.Occurrences[0].Path, Error: fmt.Sprintf("invalid created timestamp %q", msg.Created)})
			}
			continue
		}
		if rec.unresolved != nil {
			// Unresolved lineage is reported and never becomes work.
			if !red.omitDiagnostics {
				red.Unresolved = append(red.Unresolved, *rec.unresolved)
			}
			continue
		}
		rec.opens = red.opensFor(rec)
		if len(msg.Refs) == 0 {
			if len(rec.opens) > 0 {
				red.settle(rec, red.open(rec))
			} else if !slices.Contains(OpenerKinds, msg.Kind) || isTerminal(msg) {
				red.settle(rec, red.actWithoutRefs(rec))
			} else {
				red.settle(rec, nil)
			}
			continue
		}
		if opened := red.open(rec); len(opened) > 0 {
			red.settle(rec, opened)
		}
		if rec.parent == nil {
			// A settled root outside entries: nothing to act on.
			if !rec.ready {
				red.settle(rec, nil)
			}
		} else if rec.parent.ready {
			red.actOnParent(rec)
		} else {
			rec.parent.waiters = append(rec.parent.waiters, rec)
			red.Deferred[rec.sender.Session]++
		}
	}
	red.markReplies()
}

// markReplies checks all headers once, including ones with unresolved lineage.
// Explicit references need only the right handles, even with clock skew.
// Other news must reach the exact requester from the exact owner.
func (red *Reduction) markReplies() {
	type pair struct{ sender, recipient Participant }
	watched := map[string][]*Obligation{}
	latest := map[pair]*Entry{}
	for _, ob := range red.Obligations {
		if ob.Opener.NewsBy == "" {
			continue
		}
		watched[ob.Opener.ID] = append(watched[ob.Opener.ID], ob)
		latest[pair{ob.Owner, ob.Requester}] = nil
	}
	if len(watched) == 0 {
		return
	}
	for _, rec := range red.order {
		for _, id := range rec.entry.Refs {
			for _, ob := range watched[id] {
				if rec.sender.Handle == ob.Owner.Handle && slices.Contains(rec.entry.To, ob.Requester.Handle) {
					ob.OwnerReplied = true
				}
			}
		}
		rec.visitDirectParties(func(sender, recipient Participant) {
			key := pair{sender, recipient}
			if _, ok := latest[key]; ok {
				latest[key] = rec.entry // red.order is chronological.
			}
		})
	}
	for _, rows := range watched {
		for _, ob := range rows {
			if msg := latest[pair{ob.Owner, ob.Requester}]; msg != nil && msg.RawTime.After(ob.Opener.RawTime) {
				ob.OwnerReplied = true
			}
		}
	}
}

// NewsAbout reports whether a message from the recipient to the requester
// is news for the request's news clock: it references the request, or it was
// created after it. The clock asks whether the recipient is heard from, not
// which request a message is about, so a report on other work counts.
func NewsAbout(request, msg *Entry) bool {
	return slices.Contains(msg.Refs, request.ID) || msg.RawTime.After(request.RawTime)
}

// classifyLineage marks rec unresolved when following direct parents does
// not reach a root: a parent that is missing, a parent whose created does
// not parse, or a reference cycle. A message below an unresolved parent
// inherits the root's missing ref and reason.
func (red *Reduction) classifyLineage(rec *record) *Unresolved {
	if rec.classified || len(rec.entry.Refs) == 0 {
		rec.classified = true
		return rec.unresolved
	}
	parentID := rec.entry.Refs[len(rec.entry.Refs)-1]
	reason := ""
	missing := parentID
	switch {
	case rec.parent == nil && red.settled != nil && red.settled(parentID):
	case rec.parent == nil:
		reason = "missing"
	case rec.parent.entry.RawTime.IsZero():
		reason = "skipped"
	case rec.parent.visiting:
		reason = "cycle"
	default:
		rec.visiting = true
		if up := red.classifyLineage(rec.parent); up != nil {
			reason, missing = up.Reason, up.MissingRef
		}
		rec.visiting = false
	}
	rec.classified = true
	if reason != "" {
		rec.unresolved = &Unresolved{
			ID: rec.entry.ID, Session: rec.sender.Session, From: rec.entry.From, Kind: rec.entry.Kind, MissingRef: missing, Reason: reason,
		}
	}
	return rec.unresolved
}

// actOnParent applies a message with refs to its parent's settled lineage:
// close, then acknowledge, for the owner or the requester addressed to the
// other party; a message from the owner to someone else acknowledges.
func (red *Reduction) actOnParent(rec *record) {
	red.closeRouted(rec)
	msg := rec.entry
	var acted []*Obligation
	for _, ob := range rec.parent.lineage {
		owner, requester := red.roleOf(ob, rec.sender, true)
		_, isOwnerWithdrawal := OwnerWithdrawalFrom(msg)
		_, ownerWithdrawal := ownerWithdraws(ob, rec, msg)
		if isOwnerWithdrawal && !ownerWithdrawal {
			// A third-party withdrawal for one exact pair neither closes nor
			// acknowledges a sibling obligation of a multi-recipient opener.
			continue
		}
		if !owner && !requester && !ownerWithdrawal && !red.originalRequesterFinishes(ob, rec) {
			continue
		}
		if !ownerWithdrawal && !slices.Contains(msg.To, otherParty(ob, owner).Handle) {
			if owner {
				acknowledge(ob, msg)
			}
			continue
		}
		act(ob, owner, rec)
		acted = append(acted, ob)
		// A third-party withdrawal follows the requester's own anchored
		// settlement across earlier asks in the same exact pair. It never
		// changes a human's ordinary requester authority.
		if (requester && slices.Contains(msg.Labels, SettledThrough)) || (ownerWithdrawal && !requester) {
			red.settleThrough(ob, msg)
		}
	}
	if !rec.ready {
		red.settle(rec, acted)
	}
}

// settle fixes the lineage of rec and runs the actions that waited for it.
func (red *Reduction) settle(rec *record, lineage []*Obligation) {
	rec.lineage = lineage
	rec.ready = true
	waiters := rec.waiters
	rec.waiters = nil
	for _, waiter := range waiters {
		red.actOnParent(waiter)
	}
}

// settleThrough closes every open obligation of anchor's requester/owner
// pair in anchor's thread whose opener sorts at or before anchor's opener.
// Owned by `actOnParent` after the anchor's own `act` has already marked
// the anchor. Each touched obligation keeps its most recent activity by the
// same rule `act` uses.
func (red *Reduction) settleThrough(anchor *Obligation, msg *Entry) {
	for _, ob := range red.byThread[anchor.Opener.Thread] {
		if ob == anchor {
			continue
		}
		if ob.Requester != anchor.Requester || ob.Owner != anchor.Owner {
			continue
		}
		if ob.Closed {
			continue
		}
		if lessEntries(anchor.Opener, ob.Opener) {
			continue // ob created after the anchor, untouched
		}
		touch(ob, msg)
		ob.Closed = true
		ob.ClosedBy = msg
	}
}

// lessEntries is Reduction's order comparator (created_at, id).
func lessEntries(a, b *Entry) bool {
	if !a.RawTime.Equal(b.RawTime) {
		return a.RawTime.Before(b.RawTime)
	}
	return a.ID < b.ID
}

// lookup reads the header of a direct target the entries do not hold, by
// name, and returns the new record; nil when it is held already or not
// found. A chain of records read by name is at most maxHops long.
func (red *Reduction) lookup(id string, from *record) *record {
	if _, ok := red.records[id]; ok {
		return nil
	}
	if len(red.roots) == 0 || from.hops >= maxHops || red.lookups >= maxLookups {
		return nil
	}
	red.lookups++
	agents := append([]string{from.entry.From}, from.entry.To...)
	entry, ok := ReadByID(red.roots, agents, id)
	if !ok {
		return nil
	}
	rec := red.add(&entry)
	rec.hops = from.hops + 1
	return rec
}

// opensFor lists the recipients a message opens an obligation for. Only an
// opener kind without a closing label opens. A message in the kind reply
// would default to continues an obligation in its parent's lineage for a
// recipient when the sender and that recipient are that obligation's two
// parties; any other recipient gets an obligation of their own. When the
// parent's lineage is not settled at the message's created time (the
// parent, or an ancestor it waits for, is created later), that cannot be
// decided: the message opens nothing and is reported ambiguous.
func (red *Reduction) opensFor(rec *record) []string {
	msg := rec.entry
	if !slices.Contains(OpenerKinds, msg.Kind) || isTerminal(msg) {
		return nil
	}
	p := rec.parent
	continuation := p != nil && msg.Kind == defaultReplyKind(p.entry.Kind)
	if continuation && !p.ready {
		if !red.omitDiagnostics {
			red.Ambiguous = append(red.Ambiguous, Ambiguous{
				ID: msg.ID, Session: rec.sender.Session, From: msg.From, Reason: UnsettledParent, Candidates: []string{},
			})
		}
		return nil
	}
	opens := []string{}
	for _, handle := range slices.Compact(slices.Sorted(slices.Values(msg.To))) {
		if continuation {
			if r, ok := recipientOf(rec, handle); ok && red.continuesPair(rec, r) {
				continue
			}
		}
		opens = append(opens, handle)
	}
	return opens
}

// continuesPair reports whether rec, sent to recipient r, continues an
// obligation of its parent's settled lineage between the same two parties.
func (red *Reduction) continuesPair(rec *record, r Participant) bool {
	for _, ob := range rec.parent.lineage {
		owner, requester := red.roleOf(ob, rec.sender, true)
		if (owner || requester) && otherParty(ob, owner) == r {
			return true
		}
	}
	return false
}

// actWithoutRefs links a message without refs to the one obligation open at
// its created time in its thread between the same two exact participants.
func (red *Reduction) actWithoutRefs(rec *record) []*Obligation {
	msg := rec.entry
	var recipientsBuf [4]Participant
	recipients := recipientsBuf[:0]
	unresolved := false
	for _, handle := range msg.To {
		if p, ok := recipientOf(rec, handle); ok {
			recipients = append(recipients, p)
		} else {
			unresolved = true
		}
	}
	if red.omitDiagnostics {
		var only *Obligation
		for _, ob := range red.byThread[msg.Thread] {
			if ob.Closed || !ob.Opener.RawTime.Before(msg.RawTime) {
				continue
			}
			owner, requester := red.roleOf(ob, rec.sender, false)
			if !owner && !requester {
				continue
			}
			if unresolved || slices.Contains(recipients, otherParty(ob, owner)) {
				if unresolved || only != nil {
					return nil
				}
				only = ob
			}
		}
		if only == nil {
			return nil
		}
		owner, _ := red.roleOf(only, rec.sender, false)
		act(only, owner, rec)
		return []*Obligation{only}
	}
	candidates := []*Obligation{}
	for _, ob := range red.byThread[msg.Thread] {
		if ob.Closed || !ob.Opener.RawTime.Before(msg.RawTime) {
			continue
		}
		owner, requester := red.roleOf(ob, rec.sender, false)
		if !owner && !requester {
			continue
		}
		if unresolved || slices.Contains(recipients, otherParty(ob, owner)) {
			candidates = append(candidates, ob)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	if unresolved || len(candidates) > 1 {
		reason := fmt.Sprintf("%d candidates", len(candidates))
		if unresolved {
			reason = "recipient unresolved"
		}
		keys := make([]string, len(candidates))
		for i, ob := range candidates {
			keys[i] = ob.Key
		}
		red.Ambiguous = append(red.Ambiguous, Ambiguous{
			ID: msg.ID, Session: rec.sender.Session, From: msg.From, Reason: reason, Candidates: keys,
		})
		return nil
	}
	owner, _ := red.roleOf(candidates[0], rec.sender, false)
	act(candidates[0], owner, rec)
	return candidates
}

// open creates one obligation per resolved recipient in rec.opens.
func (red *Reduction) open(rec *record) []*Obligation {
	msg := rec.entry
	opened := []*Obligation{}
	routedOpened := []*Obligation{}
	requester := requesterOf(msg)
	var routed []string
	for _, handle := range rec.opens {
		owner, ok := recipientOf(rec, handle)
		if !ok {
			routed = append(routed, handle)
			session := rec.sender.Session
			if session == "" {
				session = "."
			}
			routedOpened = append(routedOpened, &Obligation{
				Key: session + "/" + msg.ID + "/" + handle, Opener: msg,
				Owner: Participant{Handle: handle}, Requester: requester, State: StatePending,
				Expired: !red.cutoff.IsZero() && msg.RawTime.Before(red.cutoff),
			})
			continue
		}
		if owner == requester {
			continue
		}
		session := owner.Session
		if session == "" {
			session = "."
		}
		ob := &Obligation{
			Key:       session + "/" + msg.ID + "/" + owner.Handle,
			Opener:    msg,
			Owner:     owner,
			Requester: requester,
			State:     StatePending,
			Expired:   !red.cutoff.IsZero() && msg.RawTime.Before(red.cutoff),
		}
		opened = append(opened, ob)
		red.Obligations = append(red.Obligations, ob)
		red.byThread[msg.Thread] = append(red.byThread[msg.Thread], ob)
	}
	red.supersedeReviews(rec, opened)
	if len(routed) != 0 {
		red.Outbound[rec.sender.Session]++
		rec.routed, rec.routedAt = routed, len(red.OutboundOpeners)+1
		rec.routedObligations = routedOpened
		red.RoutedObligations = append(red.RoutedObligations, routedOpened...)
		red.OutboundOpeners = append(red.OutboundOpeners, RoutedOpener{ID: msg.ID, Session: rec.sender.Session})
	}
	return opened
}

// closeRouted applies the closer table to a reply in the chain of a routed
// opener, whose recipients are outside the scan, as actOnParent does along a
// lineage: the closing message is addressed to the other party. A routed
// recipient has no session or project in the scan, so it is matched by its
// handle, and only through messages that did not reach that handle inside the
// scan and replies that were not sent from inside it: a seat here with the
// same handle is another party. The requester's
// closing message closes the routed recipients it is addressed to, and a
// closing reply to the requester closes the routed recipient that sent it.
func (red *Reduction) closeRouted(rec *record) {
	parent, msg := rec.parent, rec.entry
	if parent.routedAt == 0 {
		parent = parent.routedVia
	}
	if parent == nil {
		return
	}
	rec.routedVia = parent
	wasClosed := red.OutboundOpeners[parent.routedAt-1].Closed
	requester := requesterOf(parent.entry)
	withdrawal, ownerWithdrawal := OwnerWithdrawalFrom(msg)
	requesterClose := rec.sender == requester || (ownerWithdrawal && withdrawal.Requester == requester.Handle)
	switch {
	case requesterClose && closesObligation(parent.entry.Kind, false, msg):
		parent.routed = slices.DeleteFunc(parent.routed, func(h string) bool {
			_, reached := recipientOf(rec, h)
			return slices.Contains(msg.To, h) && !reached
		})
	case slices.Contains(msg.To, requester.Handle) && closesObligation(parent.entry.Kind, true, msg):
		sentHere := slices.ContainsFunc(msg.Occurrences, func(occ Occurrence) bool { return occ.Dir == fsq.MailboxOutboxSent })
		if _, reached := recipientOf(rec.parent, rec.sender.Handle); !reached && !sentHere {
			parent.routed = slices.DeleteFunc(parent.routed, func(h string) bool { return h == rec.sender.Handle })
		}
	}
	for _, ob := range parent.routedObligations {
		if !ob.Closed && !slices.Contains(parent.routed, ob.Owner.Handle) {
			ob.Closed, ob.ClosedBy = true, msg
		}
	}
	closed := len(parent.routed) == 0
	red.OutboundOpeners[parent.routedAt-1].Closed = closed
	if closed && !wasClosed {
		red.OutboundOpeners[parent.routedAt-1].ClosedBy = msg
	}
}

// ReviewTaskRef returns the canonical ref carried by a review hand-off for
// its root request, or its bead through context.task_ref. context.task_ref
// alone must produce the same identity as the new bead hand-off.
func ReviewTaskRef(msg *Entry) (string, bool) {
	if ref, ok, err := format.ParseTaskRef(msg.Context); ok && err == nil {
		return "bead:" + ref, true
	}
	handoff, ok := msg.Context["handoff"].(map[string]any)
	if !ok {
		return "", false
	}
	request, ok := handoff["request"].(string)
	if !ok || request == "" {
		return "", false
	}
	return "request:" + request, true
}

// A review recut replaces every older matching obligation between exactly
// the same participants. Threads only route; request identity keeps unrelated
// subjects and commits on the same thread separate.
func (red *Reduction) supersedeReviews(rec *record, opened []*Obligation) {
	if rec.entry.Kind != format.KindReviewRequest {
		return
	}
	ref, ok := ReviewTaskRef(rec.entry)
	if !ok {
		return
	}
	for _, replacement := range opened {
		key := reviewKey{ref: ref, requester: replacement.Requester, owner: replacement.Owner}
		if old := red.reviews[key]; old != nil && !old.Closed && lessEntries(old.Opener, rec.entry) {
			touch(old, rec.entry)
			old.Closed = true
			old.ClosedBy = rec.entry
		}
		red.reviews[key] = replacement
	}
}

// ownerWithdraws reports that the owner withdrew this request for its
// original requester. It is not a status. In particular, no generic decision
// that merely references this thread can close a request on its own.
func ownerWithdraws(ob *Obligation, rec *record, msg *Entry) (OwnerWithdrawal, bool) {
	withdrawal, ok := OwnerWithdrawalFrom(msg)
	if !ok || ob.Requester.Project != "" || ob.Requester.Handle != withdrawal.Requester ||
		ob.Owner.Project != "" || !slices.Contains(msg.To, ob.Owner.Handle) {
		return OwnerWithdrawal{}, false
	}
	// The marker identifies the exact requester/owner pair of its direct
	// parent. Earlier asks must have that identical pair, not another
	// addressee of the same opener or a same-named participant elsewhere.
	if rec.parent == nil || rec.parent.entry == nil || rec.parent.entry.ID != ob.Opener.ID {
		return OwnerWithdrawal{}, false
	}
	requester := requesterOf(rec.parent.entry)
	parentOwner, parentAddressed := recipientOf(rec.parent, ob.Owner.Handle)
	withdrawalOwner, withdrawalAddressed := recipientOf(rec, ob.Owner.Handle)
	return withdrawal, parentAddressed && withdrawalAddressed &&
		parentOwner == ob.Owner && withdrawalOwner == ob.Owner && ob.Requester == requester
}

// roleOf reports whether sender is the owner or the requester of ob. Through
// an exact reference, the reserved human of the project under scan acts as
// the owner from any of its sessions.
func (red *Reduction) roleOf(ob *Obligation, sender Participant, byReference bool) (owner, requester bool) {
	switch {
	case sender == ob.Owner:
		return true, false
	case sender == ob.Requester:
		return false, true
	case byReference && sender.Handle == HumanHandle && sender.Project == "" &&
		ob.Owner.Handle == HumanHandle && ob.Owner.Project == "":
		return true, false
	}
	return false, false
}

// otherParty is the participant a message from the owner (or, when owner is
// false, from the requester) of ob must be addressed to.
func otherParty(ob *Obligation, owner bool) Participant {
	if owner {
		return ob.Requester
	}
	return ob.Owner
}

func act(ob *Obligation, fromOwner bool, rec *record) {
	msg := rec.entry
	touch(ob, msg)
	if ob.Closed {
		return
	}
	_, ownerWithdrawal := ownerWithdraws(ob, rec, msg)
	if closesObligation(ob.Opener.Kind, fromOwner, msg) || ownerWithdrawal {
		ob.Closed = true
		ob.ClosedBy = msg
		return
	}
	if fromOwner {
		ob.State = StateAcknowledged
	}
}

func acknowledge(ob *Obligation, msg *Entry) {
	touch(ob, msg)
	if !ob.Closed {
		ob.State = StateAcknowledged
	}
}

func touch(ob *Obligation, msg *Entry) {
	if ob.Last == nil || ob.Last.RawTime.Before(msg.RawTime) {
		ob.Last = msg
	}
}

// senderOf resolves who sent msg: the sender's outbox copy wins; otherwise
// the routing fields; otherwise the session of the first copy, where a local
// message is delivered. Every entry has at least one occurrence.
func senderOf(msg *Entry) Participant {
	for _, occ := range msg.Occurrences {
		if occ.Dir == fsq.MailboxOutboxSent {
			return Participant{Session: occ.Session, Handle: occ.Agent}
		}
	}
	_, replySession, _ := strings.Cut(msg.ReplyTo, "@")
	if msg.ReplyProject != "" {
		return Participant{Project: msg.ReplyProject, Session: replySession, Handle: msg.From}
	}
	if msg.ReplyTo != "" {
		return Participant{Session: replySession, Handle: msg.From}
	}
	return Participant{Session: msg.Occurrences[0].Session, Handle: msg.From}
}

// requesterOf preserves the physical sender's session and project. Only a
// self-pulled local assignment can name a different requester in that session.
func requesterOf(msg *Entry) Participant {
	sender := senderOf(msg)
	if sender.Handle == msg.From {
		sender.Handle = msg.requesterHandle()
	}
	return sender
}

func (msg *Entry) requesterHandle() string {
	header := format.Header{
		From: msg.From, To: msg.To, Kind: msg.Kind, Thread: msg.Thread, Refs: msg.Refs,
		ReplyTo: msg.ReplyTo, ReplyProject: msg.ReplyProject, FromProject: msg.FromProject,
		Context: msg.Context, ContextError: msg.ContextError,
	}
	return header.RequesterHandle()
}

// recipientOf resolves a recipient handle of a message: the session of its
// inbox copy; else the sender's session for a local message. A routed
// message with no inbox copy in scope has no target metadata, so its
// recipient is unresolved.
func recipientOf(rec *record, handle string) (Participant, bool) {
	for _, occ := range rec.entry.Occurrences {
		if occ.Agent == handle && (occ.Dir == fsq.MailboxInboxNew || occ.Dir == fsq.MailboxInboxCur) {
			return Participant{Session: occ.Session, Handle: handle}, true
		}
	}
	if rec.entry.ReplyTo == "" && rec.sender.Project == "" {
		return Participant{Session: rec.sender.Session, Handle: handle}, true
	}
	return Participant{}, false
}

// VisitEntryDirectParties calls yield for each resolved (sender, recipient)
// participant pair of e using the exact same routing rules ReduceObligations
// uses for cross-thread news checks.
func VisitEntryDirectParties(e *Entry, yield func(sender, recipient Participant)) {
	rec := record{entry: e, sender: senderOf(e)}
	rec.visitDirectParties(yield)
}

func (rec *record) visitDirectParties(yield func(sender, recipient Participant)) {
	for _, handle := range rec.entry.To {
		if to, ok := recipientOf(rec, handle); ok {
			yield(rec.sender, to)
		}
	}
}

// OpensObligation reports whether a message of the kind with the labels
// opens an obligation for its recipients when it continues none: an opener
// kind without a closing label.
func OpensObligation(kind string, labels []string) bool {
	return slices.Contains(OpenerKinds, kind) && !hasClosingLabel(labels, closingLabels...)
}

// defaultReplyKind is the kind amq reply sends when none is named.
func defaultReplyKind(kind string) string {
	switch kind {
	case format.KindReviewRequest:
		return format.KindReviewResponse
	case format.KindQuestion:
		return format.KindAnswer
	}
	return kind
}

func isTerminal(msg *Entry) bool {
	return slices.ContainsFunc(msg.Labels, func(label string) bool { return slices.Contains(closingLabels, label) })
}

// RequesterCloses reports whether a message the requester sent with labels
// closes its own request of openerKind, as a withdrawn request does.
func RequesterCloses(openerKind string, labels []string) bool {
	if openerKind == format.KindReviewRequest {
		return hasClosingLabel(labels, SettledThrough, "withdrawn", "done", "merged", "closed")
	}
	return hasClosingLabel(labels, SettledThrough, "withdrawn", "done", "closed")
}

// closesObligation applies the closer table: which kinds and labels from the
// owner or the requester close an opener of the given kind.
func closesObligation(openerKind string, fromOwner bool, msg *Entry) bool {
	if fromOwner {
		return OwnerCloses(openerKind, msg.Kind, msg.Labels)
	}
	return RequesterCloses(openerKind, msg.Labels)
}

func hasClosingLabel(labels []string, closing ...string) bool {
	return slices.ContainsFunc(labels, func(label string) bool { return slices.Contains(closing, label) })
}

// ClosingReply is the owner message that closes an opener of the kind.
func ClosingReply(openerKind string) (kind string, labels []string) {
	switch openerKind {
	case format.KindReviewRequest:
		return format.KindReviewResponse, []string{}
	case format.KindQuestion:
		return format.KindAnswer, []string{}
	default:
		return format.KindStatus, []string{"done"}
	}
}

// CompletionNotify keeps a result-bearing done completion wake-eligible.
// Other recipes leave notification unspecified, preserving their current default.
func CompletionNotify(labels []string) string {
	if slices.Contains(labels, "done") {
		return format.NotifyWake
	}
	return ""
}

// Destination is the route back to an obligation's requester.
type Destination struct {
	Handle  string `json:"handle"`
	Session string `json:"session"`
	Project string `json:"project"`
	Source  string `json:"source"`
}

// ReplyDestination derives the route back to the requester by the rules amq
// reply uses: reply_project, then reply_to, then the requester in the owner's
// session.
func ReplyDestination(ob *Obligation) (*Destination, error) {
	opener := ob.Opener
	if opener.ReplyProject != "" {
		if strings.TrimSpace(opener.ReplyProject) != opener.ReplyProject {
			return nil, fmt.Errorf("invalid reply_project %q", opener.ReplyProject)
		}
		handle, session, err := route.ParseReplyTo(opener.ReplyTo, true)
		if err != nil {
			return nil, err
		}
		return &Destination{Handle: handle, Session: session, Project: opener.ReplyProject, Source: "reply_project"}, nil
	}
	if opener.ReplyTo != "" {
		handle, session, err := route.ParseReplyTo(opener.ReplyTo, false)
		if err != nil {
			return nil, err
		}
		return &Destination{Handle: handle, Session: session, Source: "reply_to"}, nil
	}
	requester := opener.requesterHandle()
	if handle, err := route.NormalizeHandle(requester); err != nil || handle != requester {
		return nil, fmt.Errorf("invalid sender handle %q", requester)
	}
	return &Destination{Handle: requester, Session: ob.Owner.Session, Source: "local"}, nil
}

// OwnerClosingLabels returns the labels an addressed seat can use to close
// this opener kind. The printed command and reduction must share this table;
// settled-through/withdrawn are requester-only and are absent deliberately.
func OwnerClosingLabels(openerKind string) []string {
	switch openerKind {
	case format.KindReviewRequest:
		return []string{"done", "merged", "closed"}
	case format.KindQuestion:
		return []string{"done", "closed"}
	case format.KindTodo:
		return []string{"done", "merged", "closed", "wontfix"}
	default:
		return nil
	}
}

// OwnerCloses reports whether the recipient's response closes this kind of request.
func OwnerCloses(openerKind, kind string, labels []string) bool {
	if openerKind == format.KindReviewRequest && kind == format.KindReviewResponse || openerKind == format.KindQuestion && kind == format.KindAnswer {
		return true
	}
	return hasClosingLabel(labels, OwnerClosingLabels(openerKind)...)
}
