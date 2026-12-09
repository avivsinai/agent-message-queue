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

// DigestFacts returns the canonical digest of an acquisition: the identity
// the commit's no-change check compares (W2). Two passes over the same
// sources, with the same configuration, have the same digest no matter
// how long apart they ran.
func DigestFacts(a Acquisition) string {
	in := factsDigestInput{
		Schema:  "amq/board-facts-digest/v1",
		Config:  a.Input.Config,
		Known:   a.Input.Known,
		Usage:   a.Usage,
		UsageSt: a.UsageState,
		// Keys are the exact root#answer identities of the observed
		// answers. A missing or changed drained receipt is a new fact.
		AnswerReceipts: a.AnswerReceipts,
	}
	input := a.Input
	// Now is the pass projection clock. Freshness, stale and Floor deadlines
	// use the projection time or freshness stamp, never this publication.
	input.Now = time.Time{}
	results := append([]NamedResult(nil), input.Results...)
	sort.SliceStable(results, func(i, j int) bool { return results[i].Name < results[j].Name })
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
		in.Results = append(in.Results, factsDigestResult{Name: nr.Name, Result: r})
	}
	msgs := append([]Message(nil), a.Messages...)
	sort.SliceStable(msgs, func(i, j int) bool { return msgs[i].Key < msgs[j].Key })
	for _, m := range msgs {
		copies := append([]MessageCopy(nil), m.Copies...)
		sort.SliceStable(copies, func(i, j int) bool {
			if copies[i].Root != copies[j].Root {
				return copies[i].Root < copies[j].Root
			}
			return copies[i].Session < copies[j].Session
		})
		in.Msgs = append(in.Msgs, factsDigestMessage{Key: m.Key, Hash: m.EvidenceHash, Root: m.Root, Session: m.Session, Created: m.Created, Copies: copies})
	}
	in.Usage = usageFacts(in.Usage)
	b, _ := json.Marshal(in)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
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
		index   int
		encoded []byte
	}
	keys := make([]sortKey, len(items))
	for i := range items {
		encoded, _ := json.Marshal(items[i])
		keys[i] = sortKey{index: i, encoded: encoded}
	}
	slices.SortStableFunc(keys, func(a, b sortKey) int { return bytes.Compare(a.encoded, b.encoded) })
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
