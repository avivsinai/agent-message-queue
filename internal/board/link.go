package board

import (
	"sort"
	"strconv"
)

// Token is a related reference shown on a card. It never changes the card's
// membership or column.
type Token struct {
	Ref       Ref    `json:"ref"`
	Relation  string `json:"relation"`
	Basis     string `json:"basis"`
	Inferred  bool   `json:"inferred"`
	Ambiguous bool   `json:"ambiguous,omitempty"`
	Closed    bool   `json:"closed,omitempty"`
	Count     int    `json:"count,omitempty"`
	// Action is the context command for an amq-message token: it reads the
	// ask's exact thread.
	Action *Action `json:"action,omitempty"`
}

// ResolveMentions turns each item's candidate tokens into related references
// when the token is a verified bead id (design 4.2). known maps every
// verified bead id to its status.
func ResolveMentions(items []Item, known map[string]string) []Item {
	out := make([]Item, len(items))
	for i, it := range items {
		seen := map[Ref]bool{it.Ref: true}
		for _, r := range it.Relations {
			seen[r.To] = true
		}
		for _, m := range it.Mentions {
			id := ""
			for _, c := range BeadCandidates(m.Token) {
				if _, ok := known[c]; ok {
					id = c
					break
				}
			}
			ref, ok := Bead(id)
			if !ok || seen[ref] {
				continue
			}
			seen[ref] = true
			it.Relations = append(it.Relations, Relation{Kind: RelationRelated, To: ref, Basis: m.Basis, Inferred: true})
		}
		out[i] = it
	}
	return out
}

// group is one card's members before placement.
type group struct {
	items     []Item
	ambiguous map[Ref]bool
	// contested names the same-work refs this card's join refused in either
	// direction: the card says in words "Names two tasks: ...".
	contested []Ref
}

// Link builds cards as the connected components of same-work relations only.
// A same-work relation merges when its target resolves to exactly one item.
// Any number of pull requests may claim one bead: a fix and its follow-up
// are one piece of work. One pull
// request claimed by two beads stays refused (design 4.3): every claimant
// shows the target as an ambiguous related reference. A relation whose
// target does not resolve stays a claim.
func Link(items []Item) []group {
	byRef := map[Ref][]int{}
	for i, it := range items {
		byRef[it.Ref] = append(byRef[it.Ref], i)
	}
	claimants := map[Ref][]int{}
	for i, it := range items {
		for _, r := range it.Relations {
			if r.Kind == RelationSameWork {
				claimants[r.To] = append(claimants[r.To], i)
			}
		}
	}
	parent := make([]int, len(items))
	for i := range parent {
		parent[i] = i
	}
	find := func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	// A same-work target a second bead claims too is contested (design 4.3):
	// every claim on it is refused, in both directions, and every claimant
	// shows it as an ambiguous related reference. A forge item claimed by two
	// beads is the common case; two beads claimed by one forge item refuse in
	// the same way.
	contested := map[Ref]bool{}
	for ref, cs := range claimants {
		if ts := byRef[ref]; len(ts) == 1 && len(cs) > 1 && items[ts[0]].Ref.Kind == RefForge {
			contested[ref] = true
		}
	}
	// A contested target's own group names the beads that claim it, so the
	// forge card can say "Names two tasks: <id>, <id>; joined to neither."
	claimantBeads := map[Ref][]Ref{}
	for ref, cs := range claimants {
		if !contested[ref] {
			continue
		}
		for _, c := range cs {
			claimantBeads[ref] = append(claimantBeads[ref], items[c].Ref)
		}
	}
	ambiguous := map[int]map[Ref]bool{}
	groupContested := map[int]map[Ref]bool{}
	for ref, cs := range claimants {
		targets := byRef[ref]
		if contested[ref] || contested[items[cs[0]].Ref] {
			for _, c := range cs {
				if ambiguous[c] == nil {
					ambiguous[c] = map[Ref]bool{}
				}
				ambiguous[c][ref] = true
				// Both directions say the refusal: the claimants name the
				// contested target, and the contested target's own group
				// names the claimant beads.
				if groupContested[c] == nil {
					groupContested[c] = map[Ref]bool{}
				}
				groupContested[c][ref] = true
				if len(targets) != 1 {
					continue
				}
				owner := find(targets[0])
				if groupContested[owner] == nil {
					groupContested[owner] = map[Ref]bool{}
				}
				groupContested[owner][Ref{Kind: RefBead, ID: items[c].Ref.ID}] = true
			}
			continue
		}
		if len(targets) == 1 {
			b := find(targets[0])
			for _, c := range cs {
				if a := find(c); a != b {
					parent[a] = b
				}
			}
			continue
		}
		if len(targets) == 0 && len(cs) == 1 {
			continue
		}
		for _, c := range cs {
			if ambiguous[c] == nil {
				ambiguous[c] = map[Ref]bool{}
			}
			ambiguous[c][ref] = true
		}
	}
	roots := map[int]*group{}
	var order []int
	for i := range items {
		r := find(i)
		g := roots[r]
		if g == nil {
			g = &group{ambiguous: map[Ref]bool{}}
			roots[r] = g
			order = append(order, r)
		}
		g.items = append(g.items, items[i])
		for ref := range ambiguous[i] {
			g.ambiguous[ref] = true
		}
		for ref := range groupContested[i] {
			g.contested = append(g.contested, ref)
		}
	}
	out := make([]group, 0, len(order))
	for _, r := range order {
		g := *roots[r]
		sort.Slice(g.contested, func(i, j int) bool { return g.contested[i].ID < g.contested[j].ID })
		out = append(out, g)
	}
	return out
}

// tokens lists a card's related references: every relation whose target is
// not a member of the card, plus one "same thread" token per obligation
// thread shared with obligations on other cards.
func (g group) tokens(known map[string]string, threadSize map[Ref]int) []Token {
	members := map[Ref]bool{}
	for _, it := range g.items {
		members[it.Ref] = true
	}
	seen := map[string]bool{}
	var out []Token
	for _, it := range g.items {
		for _, r := range it.Relations {
			if members[r.To] {
				continue
			}
			key := r.To.String() + "\x00" + r.Basis
			if seen[key] {
				continue
			}
			seen[key] = true
			t := Token{Ref: r.To, Relation: string(r.Kind), Basis: r.Basis, Inferred: r.Inferred, Ambiguous: g.ambiguous[r.To]}
			if r.To.Kind == RefBead && known[r.To.ID] == "closed" {
				t.Closed = true
			}
			out = append(out, t)
		}
		if it.Thread != nil && threadSize[*it.Thread] > 1 && !seen[it.Thread.String()] {
			seen[it.Thread.String()] = true
			others := threadSize[*it.Thread] - countThread(g.items, *it.Thread)
			if others > 0 {
				out = append(out, Token{
					Ref:      *it.Thread,
					Relation: string(RelationRelated),
					Basis:    "same thread as " + strconv.Itoa(others) + " other obligation" + plural(others),
					Count:    others,
				})
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Ref.String() < out[j].Ref.String() })
	return out
}

func countThread(items []Item, thread Ref) int {
	n := 0
	for _, it := range items {
		if it.Thread != nil && *it.Thread == thread {
			n++
		}
	}
	return n
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
