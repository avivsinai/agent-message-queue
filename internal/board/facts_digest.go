package board

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"sort"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// Facts are what sources said, not what a pass did. The digest excludes a
// result's observation time: a pass does not change the record by reading
// it again. Effective configuration and the usage view are included, so an
// edited limit or a change of account use publishes a new generation.
// Message bodies are content-addressed by evidence hash, so the digest
// covers them through Message.EvidenceHash.
type factsDigestInput struct {
	Schema         string                   `json:"schema"`
	Results        []factsDigestResult      `json:"results"`
	Known          map[string]string        `json:"known"`
	Config         Config                   `json:"config"`
	Usage          *UsageView               `json:"usage,omitempty"`
	UsageSt        string                   `json:"usage_state,omitempty"`
	Msgs           []factsDigestMessage     `json:"messages"`
	AnswerReceipts map[string]AnswerReceipt `json:"answer_receipts,omitempty"`
}

type factsDigestResult struct {
	Name   string `json:"name"`
	Result Result `json:"result"`
}

type factsDigestMessage struct {
	Key     string        `json:"key"`
	Hash    string        `json:"hash"`
	Root    string        `json:"root"`
	Session string        `json:"session"`
	Created string        `json:"created"`
	Copies  []MessageCopy `json:"copies"`
}

type factsDigestHead struct {
	Schema  string              `json:"schema"`
	Results []factsDigestResult `json:"results"`
	Known   map[string]string   `json:"known"`
	Config  Config              `json:"config"`
	Usage   *UsageView          `json:"usage,omitempty"`
	UsageSt string              `json:"usage_state,omitempty"`
}

// ObservedHistory describes the observed message set of an incremental watch
// pass without materializing a full []Message slice. Base holds the prior
// published history, Delta holds newly added or copy-changed rows (overriding
// Base on key collision), and Omitted names Base keys not observed in this
// pass.
type ObservedHistory struct {
	Base    HistoryReader
	Delta   []Message
	Omitted map[string]bool
}

// DigestFacts returns the canonical digest of an acquisition: the identity
// the commit's no-change check compares (W2). Two passes over the same
// sources, with the same configuration, have the same digest no matter
// how long apart they ran.
//
// It streams the exact JSON encoding of factsDigestInput directly into SHA-256
// without copying the message slice or materializing the full JSON buffer.
// When a.Observed is set, it streams directly from the incremental view.
func DigestFacts(a Acquisition) string {
	return digestFacts(a, a.Observed)
}

// DigestFactsObserved computes the exact same SHA-256 digest as DigestFacts,
// streaming messages from observed instead of a.Messages when observed is
// non-nil.
func DigestFactsObserved(a Acquisition, observed *ObservedHistory) string {
	return digestFacts(a, observed)
}

func digestFacts(a Acquisition, observed *ObservedHistory) string {
	head := factsDigestHead{
		Schema:  "amq/board-facts-digest/v1",
		Config:  a.Input.Config,
		Known:   a.Input.Known,
		Usage:   usageFacts(a.Usage),
		UsageSt: a.UsageState,
	}
	results := append([]NamedResult(nil), a.Input.Results...)
	sort.SliceStable(results, func(i, j int) bool { return results[i].Name < results[j].Name })
	if len(results) > 0 {
		head.Results = make([]factsDigestResult, 0, len(results))
		for _, nr := range results {
			r := nr.Result
			// ObservedAt is when we looked, not what we saw. Watch freshness
			// is the stamp, not this timestamp.
			r.ObservedAt = time.Time{}
			// A healthy native goal reader reports its database's internal
			// freshness in Detail. That derived clock is not native-goal facts.
			// A stopped source's explanation stays: it may change with status
			// and configuration, and the replacement Summary must publish.
			if nr.Name == "codex-goals" && r.Status == StatusOK {
				r.Detail = ""
			}
			r.Items = canonicalItems(r.Items)
			if nr.Name == "amq" {
				r = canonicalAMQClocks(r)
			}
			head.Results = append(head.Results, factsDigestResult{Name: nr.Name, Result: r})
		}
	}

	headBytes, err := json.Marshal(head)
	if err != nil || len(headBytes) == 0 {
		sum := sha256.Sum256(nil)
		return hex.EncodeToString(sum[:])
	}
	var rcptBytes []byte
	if len(a.AnswerReceipts) > 0 {
		// Keys are the exact root#answer identities of the observed
		// answers. A missing or changed drained receipt is a new fact.
		rcptBytes, err = json.Marshal(a.AnswerReceipts)
		if err != nil {
			sum := sha256.Sum256(nil)
			return hex.EncodeToString(sum[:])
		}
	}

	h := sha256.New()
	// Strip the closing '}' so "messages" and optional "answer_receipts"
	// stream into the exact same top-level JSON object as factsDigestInput.
	_, _ = h.Write(headBytes[:len(headBytes)-1])

	const flushThreshold = 32 << 10
	buf := make([]byte, 0, flushThreshold+1024)
	var scratchCopies []MessageCopy
	if observed != nil {
		delta := observed.Delta
		var deltaOrder []int
		if len(delta) > 1 {
			sorted := true
			for i := 1; i < len(delta); i++ {
				if delta[i-1].Key > delta[i].Key {
					sorted = false
					break
				}
			}
			if !sorted {
				deltaOrder = make([]int, len(delta))
				for i := range deltaOrder {
					deltaOrder[i] = i
				}
				sort.SliceStable(deltaOrder, func(i, j int) bool {
					return delta[deltaOrder[i]].Key < delta[deltaOrder[j]].Key
				})
			}
		}
		deltaAt := func(i int) *Message {
			if deltaOrder != nil {
				return &delta[deltaOrder[i]]
			}
			return &delta[i]
		}
		emitted := 0
		emit := func(m *Message) {
			if emitted == 0 {
				buf = append(buf, `,"messages":[`...)
			} else {
				buf = append(buf, ',')
			}
			emitted++
			buf = appendFactsDigestMessage(buf, m, &scratchCopies)
			if len(buf) >= flushThreshold {
				_, _ = h.Write(buf)
				buf = buf[:0]
			}
		}
		di := 0
		if observed.Base != nil {
			observed.Base.HistoryRange(func(bm Message) bool {
				overridden := false
				for di < len(delta) {
					dm := deltaAt(di)
					if dm.Key < bm.Key {
						emit(dm)
						di++
						continue
					}
					if dm.Key == bm.Key {
						emit(dm)
						di++
						overridden = true
						continue
					}
					break
				}
				if !overridden && !observed.Omitted[bm.Key] {
					emit(&bm)
				}
				return true
			})
		}
		for di < len(delta) {
			emit(deltaAt(di))
			di++
		}
		if emitted == 0 {
			buf = append(buf, `,"messages":null`...)
		} else {
			buf = append(buf, ']')
		}
	} else if len(a.Messages) == 0 {
		buf = append(buf, `,"messages":null`...)
	} else {
		buf = append(buf, `,"messages":[`...)
		sorted := true
		for i := 1; i < len(a.Messages); i++ {
			if a.Messages[i-1].Key > a.Messages[i].Key {
				sorted = false
				break
			}
		}
		var order []int
		if !sorted {
			order = make([]int, len(a.Messages))
			for i := range order {
				order[i] = i
			}
			sort.SliceStable(order, func(i, j int) bool {
				return a.Messages[order[i]].Key < a.Messages[order[j]].Key
			})
		}
		for i := range a.Messages {
			if i > 0 {
				buf = append(buf, ',')
			}
			idx := i
			if order != nil {
				idx = order[i]
			}
			buf = appendFactsDigestMessage(buf, &a.Messages[idx], &scratchCopies)
			if len(buf) >= flushThreshold {
				_, _ = h.Write(buf)
				buf = buf[:0]
			}
		}
		buf = append(buf, ']')
	}
	if len(rcptBytes) > 0 {
		buf = append(buf, `,"answer_receipts":`...)
		buf = append(buf, rcptBytes...)
	}
	buf = append(buf, '}')
	_, _ = h.Write(buf)
	var sum [sha256.Size]byte
	return hex.EncodeToString(h.Sum(sum[:0]))
}

func appendFactsDigestMessage(dst []byte, m *Message, scratchCopies *[]MessageCopy) []byte {
	dst = append(dst, `{"key":`...)
	dst = appendJSONString(dst, m.Key)
	dst = append(dst, `,"hash":`...)
	dst = appendJSONString(dst, m.EvidenceHash)
	dst = append(dst, `,"root":`...)
	dst = appendJSONString(dst, m.Root)
	dst = append(dst, `,"session":`...)
	dst = appendJSONString(dst, m.Session)
	dst = append(dst, `,"created":`...)
	dst = appendJSONString(dst, m.Created)
	if len(m.Copies) == 0 {
		return append(dst, `,"copies":null}`...)
	}
	copies := m.Copies
	if len(copies) > 1 {
		sorted := true
		for i := 1; i < len(copies); i++ {
			if copies[i-1].Root > copies[i].Root || (copies[i-1].Root == copies[i].Root && copies[i-1].Session > copies[i].Session) {
				sorted = false
				break
			}
		}
		if !sorted {
			cp := append((*scratchCopies)[:0], copies...)
			sort.SliceStable(cp, func(i, j int) bool {
				if cp[i].Root != cp[j].Root {
					return cp[i].Root < cp[j].Root
				}
				return cp[i].Session < cp[j].Session
			})
			*scratchCopies = cp
			copies = cp
		}
	}
	dst = append(dst, `,"copies":[`...)
	for i := range copies {
		if i > 0 {
			dst = append(dst, ',')
		}
		dst = append(dst, `{"root":`...)
		dst = appendJSONString(dst, copies[i].Root)
		dst = append(dst, `,"session":`...)
		dst = appendJSONString(dst, copies[i].Session)
		if copies[i].Agents == nil {
			dst = append(dst, `,"agents":null}`...)
		} else {
			dst = append(dst, `,"agents":[`...)
			for j, a := range copies[i].Agents {
				if j > 0 {
					dst = append(dst, ',')
				}
				dst = appendJSONString(dst, a)
			}
			dst = append(dst, `]}`...)
		}
	}
	return append(dst, `]}`...)
}

// appendJSONString encodes s identically to encoding/json.Marshal. Plain
// printable ASCII without HTML/escape characters is appended without allocating;
// any control byte or non-ASCII rune delegates to json.Marshal for exact parity
// across Go versions (including \b/\f, U+2028/U+2029, and invalid UTF-8).
func appendJSONString(dst []byte, s string) []byte {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b < 0x20 || b >= 0x80 || b == '\\' || b == '"' || b == '<' || b == '>' || b == '&' {
			encoded, _ := json.Marshal(s)
			return append(dst, encoded...)
		}
	}
	dst = append(dst, '"')
	dst = append(dst, s...)
	return append(dst, '"')
}

// canonicalAMQClocks drops ages only when the source supplied the precise
// timestamp that the projection uses instead. Legacy snapshots and producers
// with relative-only readings still use those observations as evidence.
func canonicalAMQClocks(r Result) Result {
	r.Roster = slices.Clone(r.Roster)
	for i := range r.Roster {
		entry := &r.Roster[i]
		if !entry.OldestUnreadAt.IsZero() {
			entry.OldestUnreadAgeSeconds = 0
		}
		if !entry.OldestEligibleUnreadAt.IsZero() {
			entry.OldestEligibleUnreadAgeSeconds = 0
		}
		if !entry.PresenceAt.IsZero() {
			entry.PresenceAgeSeconds = 0
		}
		if entry.Dialog != nil && !deadlineTime(entry.Dialog.OpenedAt).IsZero() {
			dialog := *entry.Dialog
			dialog.AgeSeconds = 0
			entry.Dialog = &dialog
		}
	}
	if r.AMQ != nil {
		amq := *r.AMQ
		amq.Gates = slices.Clone(amq.Gates)
		for i := range amq.Gates {
			if !amq.Gates[i].OldestAt.IsZero() {
				amq.Gates[i].OldestAgeSeconds = 0
			}
		}
		r.AMQ = &amq
	}
	return r
}

// canonicalItems sorts a source's items without trusting read order. The
// whole Item is the comparison key, so any byte-level change in a fact
// changes the digest.
func canonicalItems(items []Item) []Item {
	if len(items) < 2 {
		return append([]Item(nil), items...)
	}
	type sortKey struct {
		index int
		start int
		end   int
	}
	keys := make([]sortKey, len(items))
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	arena := make([]byte, 0, len(items)*128)
	for i := range items {
		buf.Reset()
		_ = enc.Encode(items[i])
		b := buf.Bytes()
		if len(b) > 0 && b[len(b)-1] == '\n' {
			b = b[:len(b)-1]
		}
		start := len(arena)
		arena = append(arena, b...)
		keys[i] = sortKey{index: i, start: start, end: len(arena)}
	}
	slices.SortStableFunc(keys, func(a, b sortKey) int {
		return bytes.Compare(arena[a.start:a.end], arena[b.start:b.end])
	})
	out := make([]Item, len(items))
	for i, key := range keys {
		out[i] = items[key.index]
	}
	return out
}

// usageFacts excludes only trailing-window start clocks. Actual window
// bounds from reported account limits and all token/reset evidence stay.
func usageFacts(view *UsageView) *UsageView {
	if view == nil {
		return nil
	}
	out := *view
	out.Fleet = usageRowsFacts(view.Fleet)
	out.FleetByKind = append([]FleetKind(nil), view.FleetByKind...)
	for i := range out.FleetByKind {
		out.FleetByKind[i].Usage = usageRowsFacts(out.FleetByKind[i].Usage)
		out.FleetByKind[i].Models = modelUsageFacts(out.FleetByKind[i].Models)
	}
	out.FleetModels = modelUsageFacts(view.FleetModels)
	if view.ListedIDs != nil {
		out.ListedIDs = make(map[string][]string, len(view.ListedIDs))
		for provider, ids := range view.ListedIDs {
			out.ListedIDs[provider] = append([]string(nil), ids...)
			sort.Strings(out.ListedIDs[provider])
		}
	}
	out.Accounts = append([]AccountUsage(nil), view.Accounts...)
	for i := range out.Accounts {
		a := &out.Accounts[i]
		a.Other = usageRowsFacts(a.Other)
		a.Limits = append([]usage.Limit(nil), a.Limits...)
		for i := range a.Limits {
			// App-server limit samples use a periodic observation
			// clock. Reached/balance events from native records carry
			// evidence times and must publish when they change.
			if a.Limits[i].Source == appServer {
				a.Limits[i].AsOf = time.Time{}
				// ProjectedRunout is derived from AsOf; zero it together
				// so a quiet pass over an unchanged reading stays quiet.
				a.Limits[i].ProjectedRunout = nil
			}
		}
		a.Models = modelUsageFacts(a.Models)
		a.Workers = append([]WorkerUsage(nil), a.Workers...)
		for j := range a.Workers {
			a.Workers[j].Usage = usageRowsFacts(a.Workers[j].Usage)
		}
	}
	return &out
}

func modelUsageFacts(models []ModelUsage) []ModelUsage {
	out := append([]ModelUsage(nil), models...)
	for i := range out {
		out[i].Usage = usageRowsFacts(out[i].Usage)
	}
	return out
}

func usageRowsFacts(rows []Usage) []Usage {
	out := append([]Usage(nil), rows...)
	for i := range out {
		if out[i].Label == "last 5 h" || out[i].Label == "last 7 d" {
			out[i].WindowFrom = time.Time{}
		}
		// WindowTo dates the read even when WindowFrom is a reported reset boundary.
		out[i].WindowTo = time.Time{}
	}
	return out
}

// FactsDigestVersion identifies the exact equality algorithm this marker
// uses. Any change to the fact or projection leases bumps it: an older
// generation cannot enter a new no-change algorithm with bytes it never
// compared.
const FactsDigestVersion = "v6"

// SameFacts reports whether a just-acquired result equals the published
// one. Older markers stay on the always-commit compatibility branch until
// one publication has been made with the current algorithm.
func SameFacts(state Snapshot, a Acquisition) bool {
	if state.FactsDigest == "" {
		return false
	}
	return state.FactsDigest == a.factsMarker() && state.ProjectsDigest == a.ProjectsDigest
}

func (a Acquisition) factsMarker() string { return FactsDigestVersion + ":" + DigestFacts(a) }
