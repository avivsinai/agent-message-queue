package board

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// Ask is one open obligation of the snapshot: who owes a reply to whom,
// and by when if the request names a time.
type Ask struct {
	Key          string      `json:"key"`
	Kind         string      `json:"kind"`
	Ruling       bool        `json:"ruling,omitempty"`
	Subject      string      `json:"subject"`
	From         Participant `json:"from"`
	Owner        Participant `json:"owner"`
	Human        bool        `json:"human,omitempty"`
	OwnerReplied bool        `json:"owner_replied,omitempty"`
	Opened       time.Time   `json:"opened,omitzero"`
	ReplyBy      time.Time   `json:"reply_by,omitzero"`
	NewsBy       time.Time   `json:"news_by,omitzero"`
	// closedBead keeps resolved tracker work out of silence notices until bus settlement.
	closedBead bool
	// mergedHead keeps exact merged-head review requests out of reviewer nudges
	// until the requester or reviewer settles them on the bus.
	mergedHead bool
	// reminderBy is the owner_question_reminder deadline of a non-ruling owner
	// question without reply_by, paused by away periods like ReplyBy.
	reminderBy time.Time

	// answer is the route of an ask owed by the owner handle.
	answer *ObligationFacts

	// question is the message of an open question to the owner handle; the
	// record of which decisions the asks carry reads it.
	question *Message
}

func (a Ask) isOpenAgentWork() bool {
	return !a.Human && !a.closedBead && !a.mergedHead && (a.Kind == "todo" || a.Kind == "review_request")
}

// UnreachableRequester is one requester project the board cannot answer:
// the project is not a peer of this one (RootGone false), or its configured
// base root directory is gone. Count is the open asks whose requester sits
// in that project. Such an ask is never overdue; the fact shows once per
// project on the Requests view and the Floor.
type UnreachableRequester struct {
	Project  string `json:"project"`
	Count    int    `json:"count"`
	RootGone bool   `json:"root_gone,omitempty"`
}

// unreachableRequesters groups a project's open asks by requester project
// that this project cannot route to: the project is absent from the peers
// map, or is a peer whose base root directory does not exist. Peers is the
// configured peer set of this project; gone names its peers whose root is
// missing.
func unreachableRequesters(asks []Ask, peers map[string]bool, gone map[string]bool) []UnreachableRequester {
	index := map[string]*UnreachableRequester{}
	order := []string{}
	for i := range asks {
		project := asks[i].From.Project
		if project == "" || peers[project] && !gone[project] {
			continue
		}
		if _, ok := index[project]; !ok {
			index[project] = &UnreachableRequester{Project: project, RootGone: gone[project]}
			order = append(order, project)
		}
		index[project].Count++
	}
	slices.Sort(order)
	out := make([]UnreachableRequester, 0, len(order))
	for _, p := range order {
		out = append(out, *index[p])
	}
	return out
}

// unreachableRequesterSentence is the one sentence both faces render: the
// Requests view line and the Floor's coverage line.
func unreachableRequesterSentence(u UnreachableRequester) string {
	if u.RootGone {
		return fmt.Sprintf("%s from %s cannot be answered: its queue root is gone.", pluralize(u.Count, "request"), u.Project)
	}
	return fmt.Sprintf("%s from %s cannot be answered: it is not a peer of this project.", pluralize(u.Count, "request"), u.Project)
}

// obligationMaxAge is the one parse of the mail-expiry setting: the ask
// cutoff and the Inbox mail split both read it, so the two rules cannot
// differ in unit, boundary or meaning. A zero or unparsable value means
// expiry is disabled.
func (cfg Config) obligationMaxAge() time.Duration {
	maxAge := thread.DefaultObligationMaxAge
	if cfg.ObligationMaxAge != "" {
		if age, err := ParseDuration(cfg.ObligationMaxAge); err == nil {
			maxAge = age
		}
	}
	return maxAge
}

func (cfg Config) obligationCutoff(now time.Time) time.Time {
	maxAge := cfg.obligationMaxAge()
	if maxAge == 0 {
		return time.Time{}
	}
	return now.Add(-maxAge)
}

// openWorkAsk records one open non-human todo or review_request obligation
// (timed or untimed) for idle-seat and silence checks.
type openWorkAsk struct {
	root          string
	inspect       string
	taskRef       string
	progress      *RequestProgress
	progressKey   string
	progressKnown bool
	blocked       bool

	Key           string
	obligationKey string
	Kind          string
	Subject       string
	Owner         Participant
	Opened        time.Time
	Requester     string
	Thread        string
	// BeadID is populated only by a resolved, open same-seat bead relation.
	// These are per-notice facts, not public projection evidence.
	BeadID    string
	BeadTitle string
}

func taskRefFromContext(context map[string]any) string {
	item, present, err := format.ParseTaskRef(context)
	if err != nil || !present {
		return ""
	}
	return item
}

// projectAsks records whether any recipient still owes on each opener,
// every non-human open todo/review_request obligation (timed or untimed), and
// the asks shown on the board (human obligations and timed agent obligations).
func (s Snapshot) projectAsks(cutoff time.Time) (map[string]bool, []Ask, []openWorkAsk, map[string][]*thread.Obligation) {
	open, asks, openWork, obligations, _, _ := s.projectAsksAndDoors(cutoff)
	return open, asks, openWork, obligations
}

// projectAsksAndDoors reduces request namespaces once for both asks and
// answered one-way-door questions. Reduction's cutoff only marks open
// obligations expired and never changes Closed or ClosedBy, so answered doors
// are collected from the same pass before dismissal filtering.
func (s Snapshot) projectAsksAndDoors(cutoff time.Time) (map[string]bool, []Ask, []openWorkAsk, map[string][]*thread.Obligation, map[string]bool, map[string]bool) {
	open, asks, openWork, _, obligations, answeredDoors, withdrawnPRs := s.projectAsksAndDoorsAt(DefaultConfig(), time.Time{}, cutoff)
	return open, asks, openWork, obligations, answeredDoors, withdrawnPRs
}

func (s Snapshot) projectAsksAndDoorsAt(cfg Config, now, cutoff time.Time) (map[string]bool, []Ask, []openWorkAsk, []mergedReviewAsk, map[string][]*thread.Obligation, map[string]bool, map[string]bool) {
	open := map[string]bool{}
	obligations := map[string][]*thread.Obligation{}
	asks := []Ask{}
	openWork := []openWorkAsk{}
	mergedReviews := []mergedReviewAsk{}
	answeredDoors := map[string]bool{}
	withdrawnPRs := map[string]bool{}
	mergedIdx := s.mergedReviewIndex(cfg, now)
	for key, ob := range s.allObligations(cutoff) {
		s.recordAnsweredDoor(answeredDoors, key, ob)
		if ref := withdrawnDispatchPR(ob); ref != "" {
			withdrawnPRs[ref] = true
		}
		if s.Dismissed[key] {
			continue
		}
		obligations[key] = append(obligations[key], ob)
		if !ob.Open() {
			continue
		}
		open[key] = true
		m := s.messageEnvelope(key)
		human := ob.Owner.Handle == reservedHuman
		mergedPR, headBound, mergedHead := mergedIdx.match(m)
		reqRoot := ""
		if mergedHead {
			var eligible bool
			reqRoot, eligible = mergedReviewRequesterRoot(m, Participant(ob.Requester), Participant(ob.Owner))
			if !eligible {
				mergedHead = false
			}
		}
		closedBead := !headBound && s.closedRequestBead(m) != ""
		if mergedHead {
			mergedReviews = append(mergedReviews, mergedReviewAsk{
				root:      reqRoot,
				Key:       key,
				ID:        m.ID,
				Subject:   m.Subject,
				Thread:    ob.Opener.Thread,
				Requester: Participant(ob.Requester),
				Owner:     Participant(ob.Owner),
				Opened:    ob.Opener.RawTime.UTC(),
				PR:        mergedPR,
			})
		} else if !human && !closedBead && (m.Kind == "todo" || m.Kind == "review_request") {
			root := ""
			for _, copy := range m.Copies {
				if copy.Session == ob.Owner.Session && slices.Contains(copy.Agents, ob.Owner.Handle) {
					root = copy.Root
					break
				}
			}
			openWork = append(openWork, openWorkAsk{
				root:          root,
				taskRef:       taskRefFromContext(m.Context),
				Key:           key,
				obligationKey: ob.Key,
				Kind:          m.Kind,
				Subject:       m.Subject,
				Owner:         Participant(ob.Owner),
				Opened:        ob.Opener.RawTime.UTC(),
				Requester:     ob.Requester.Handle,
				Thread:        ob.Opener.Thread,
			})
		}
		due, news := replyTime(m), deadlineTime(m.NewsBy)
		if !human && due.IsZero() && news.IsZero() {
			continue
		}
		asks = append(asks, Ask{
			Key: key, Kind: m.Kind, Ruling: slices.Contains(m.Labels, "ruling"), Subject: m.Subject,
			From: Participant(ob.Requester), Owner: Participant(ob.Owner), Human: human,
			Opened: ob.Opener.RawTime.UTC(), ReplyBy: due, NewsBy: news, OwnerReplied: ob.OwnerReplied,
			closedBead: closedBead, mergedHead: mergedHead,
		})
		if human {
			asks[len(asks)-1].answer = obligationAnswer(ob)
			if m.Kind == "question" {
				asks[len(asks)-1].question = &m
			}
		}
	}
	sortOpenWork(openWork)
	sortMergedReviews(mergedReviews)
	sortAsks(asks)
	return open, asks, openWork, mergedReviews, obligations, answeredDoors, withdrawnPRs
}

func sortMergedReviews(mergedReviews []mergedReviewAsk) {
	slices.SortFunc(mergedReviews, func(a, b mergedReviewAsk) int {
		if a.Opened.IsZero() != b.Opened.IsZero() {
			if a.Opened.IsZero() {
				return 1
			}
			return -1
		}
		return cmp.Or(
			a.Opened.Compare(b.Opened),
			cmp.Compare(a.Key, b.Key),
			cmp.Compare(a.Requester.Session, b.Requester.Session),
			cmp.Compare(a.Requester.Handle, b.Requester.Handle),
			cmp.Compare(a.Owner.Session, b.Owner.Session),
			cmp.Compare(a.Owner.Handle, b.Owner.Handle),
		)
	})
}

func sortOpenWork(openWork []openWorkAsk) {
	slices.SortFunc(openWork, func(a, b openWorkAsk) int {
		if a.Opened.IsZero() != b.Opened.IsZero() {
			if a.Opened.IsZero() {
				return 1
			}
			return -1
		}
		return cmp.Or(
			a.Opened.Compare(b.Opened),
			cmp.Compare(a.Key, b.Key),
			cmp.Compare(a.Owner.Project, b.Owner.Project),
			cmp.Compare(a.Owner.Session, b.Owner.Session),
			cmp.Compare(a.Owner.Handle, b.Owner.Handle),
		)
	})
}

func sortAsks(asks []Ask) {
	slices.SortFunc(asks, func(a, b Ask) int {
		if a.Human != b.Human {
			if a.Human {
				return -1
			}
			return 1
		}
		if a.ReplyBy.IsZero() != b.ReplyBy.IsZero() {
			if a.ReplyBy.IsZero() {
				return 1
			}
			return -1
		}
		return cmp.Or(
			a.ReplyBy.Compare(b.ReplyBy),
			b.Opened.Compare(a.Opened),
			cmp.Compare(a.Key, b.Key),
			cmp.Compare(a.Owner.Project, b.Owner.Project),
			cmp.Compare(a.Owner.Session, b.Owner.Session),
			cmp.Compare(a.Owner.Handle, b.Owner.Handle),
		)
	})
}

func replyTime(m Message) time.Time {
	return deadlineTime(m.ReplyBy)
}

func deadlineTime(value string) time.Time {
	at, _ := time.Parse(time.RFC3339, value)
	return at.UTC()
}
