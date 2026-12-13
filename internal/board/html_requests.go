package board

import (
	"crypto/sha256"
	"encoding/base64"
	"slices"
	"strconv"
	"strings"
	"time"
)

// pageRequests holds the request groups and their qualifications.
// Recent requests by addressee, then Undated. The old Older view is a
// checkbox: IncludeRequestsWithOlder pulls the older rows into the same
// groups.
type pageRequests struct {
	Partition               string
	Approvals               *pageToolApprovals
	Notes                   []string
	Coverage                pageGaps
	RecentCount, OlderCount int
	RequestsComplete        bool
	// IncludeOlder is set by the page's "Include older than 14 days"
	// checkbox; only then do the older requests join the groups.
	IncludeOlder           bool
	Groups                 []pageRequestGroup
	Undated                []pageRequest
	Older                  []pageRequest
	OlderMore, UndatedMore string
}

// olderShown bounds the checkbox's older rows and the Undated rows;
// requestsShown bounds one addressee's rows before its Show-more note, so
// the page does not grow with history. --json keeps every request.
const (
	olderShown    = 200
	requestsShown = 5
	// requestsDisclosed bounds the rows the closed disclosure holds, so one
	// addressee's section stays bounded even when history runs long.
	requestsDisclosed = 20
)

type pageRequestGroup struct {
	ID, Addressee, Count, More string
	Rows                       []pageRequest
	// MoreRows are the next 20 rows after Rows, inside a closed
	// disclosure on the page; search reads them because they stay in the
	// document, and a matching row opens its disclosure.
	MoreRows []pageRequest
}

// pageRequest is one request row. Facts are observations. Only a Full
// row carries Details: a request with a direct reply from every scoped
// recipient stays compact, so the page does not grow with answered history.
// ReplyBy reads "reply by 16:01 (in 11 min)" in the viewer's local time,
// or "(overdue 20 min)" in warning ink once the time has passed.
// pageRequestProgress is one scoped recipient's latest nonclosing status reply
// on a request row.
type pageRequestProgress struct {
	Deviation bool
	Seat      string
	MessageID string
	Time      string
	TimeAt    string
	Summary   string
	Read      *Action
}

type pageRequest struct {
	ReplacedBy                                 *RequestRef
	Full                                       bool
	ID, Key, MessageID, Kind, Title, From, To  string
	Obligation                                 string
	Prefix, Summary                            string
	Age, AgeAt, Deadline                       string
	ReplyBy, ReplyByAt, ReplyIn, DeadlineLabel string
	Overdue                                    bool
	Facts                                      []requestFact
	Progress                                   []pageRequestProgress
	Tasks, Mentions                            []string
	Read                                       *Action
	Actions                                    []Action
}

func buildRequestsPage(m Model, now time.Time) pageRequests {
	v := m.Requests
	p := pageRequests{RecentCount: len(v.Recent), OlderCount: len(v.Older), RequestsComplete: v.Coverage.Complete}
	p.Approvals = buildToolApprovalsPage(m.ToolApprovals, now)
	for _, note := range requestBookkeeping(v) {
		p.Notes = append(p.Notes, clean(note))
	}
	for _, u := range m.UnreachableRequesters {
		p.Notes = append(p.Notes, clean(unreachableRequesterSentence(u)))
	}
	p.Partition = "Recent is the last " + strconv.Itoa(int(RequestWindow/(24*time.Hour))) + " days by message time: " + strconv.Itoa(len(v.Recent)) + " recent, " + strconv.Itoa(len(v.Older)) + " older"
	if n := len(v.Undated); n > 0 {
		p.Partition += ", " + strconv.Itoa(n) + " undated"
	}
	p.Partition += "."
	if !v.Coverage.Complete {
		gap := "requests may be missing, and a missing reply cannot be told apart from one that was not read"
		if v.Coverage.Detail != "" {
			gap = clean(v.Coverage.Detail) + "; " + gap
		}
		p.Coverage = append(p.Coverage, pageGap{Name: "amq-history", Status: "partly read", Gap: gap})
	}
	for _, src := range m.Sources {
		if src.Name != "beads" {
			continue
		}
		if src.ReadFailed || src.Status == StatusDegraded || src.Status == StatusUnavailable || src.Coverage.Partial() {
			status := "partly read"
			if src.ReadFailed || src.Status == StatusUnavailable {
				status = "read failed"
			}
			gap := "bound task state may be incomplete or unknown; see Sources"
			if src.Coverage.Detail != "" {
				gap = clean(src.Coverage.Detail) + "; " + gap
			}
			p.Coverage = append(p.Coverage, pageGap{Name: "beads", Status: status, Gap: gap})
		}
	}
	named := askTasks(m.Columns)
	rows := func(rs []Request, bay string) []pageRequest {
		out := make([]pageRequest, 0, len(rs))
		for _, r := range rs {
			out = append(out, requestRow(r, bay, named, now))
		}
		return out
	}
	for i, g := range v.RecentGroups() {
		group := pageRequestGroup{ID: "requests-" + strconv.Itoa(i), Addressee: clean(g.Addressee), Count: pluralize(len(g.Requests), "request")}
		all := rows(g.Requests, group.ID)
		// Five rows stand open; the next 20 sit inside a closed disclosure
		// so the page stays short while search still reads them, and
		// --json keeps every request.
		if len(all) > requestsShown+requestsDisclosed {
			group.MoreRows = all[requestsShown : requestsShown+requestsDisclosed]
			group.More = strconv.Itoa(len(all)-requestsShown-requestsDisclosed) + " more: amq-board --json has every record"
			all = all[:requestsShown]
		} else if len(all) > requestsShown {
			group.MoreRows = all[requestsShown:]
			all = all[:requestsShown]
		}
		group.Rows = all
		p.Groups = append(p.Groups, group)
	}
	for _, r := range v.Undated[:min(len(v.Undated), olderShown)] {
		p.Undated = append(p.Undated, requestRow(r, "requests-undated", named, now))
	}
	if n := len(v.Undated) - len(p.Undated); n > 0 {
		p.UndatedMore = pluralize(n, "more undated request") + ": amq-board --json"
	}
	for _, r := range v.Older[:min(len(v.Older), olderShown)] {
		p.Older = append(p.Older, olderRow(r, now))
	}
	if n := len(v.Older) - len(p.Older); n > 0 {
		p.OlderMore = pluralize(n, "more older request") + ": amq-board --json"
	}
	return p
}

func requestRow(r Request, bay string, named map[string][]Card, now time.Time) pageRequest {
	msg := r.Message
	row := olderRow(r, now)
	sum := sha256.Sum256([]byte(msg.Key))
	row.ID = "req-" + bay + "-" + base64.RawURLEncoding.EncodeToString(sum[:12])
	row.Obligation = formatObligationState(r)
	row.Full = r.NoDirectReply
	for _, rec := range r.Recipients {
		row.Full = row.Full || !rec.Scoped
		if prog := rec.LatestProgress; prog != nil {
			when, whenAt := "time unknown", ""
			if !prog.Created.IsZero() {
				when, whenAt = age(now.Sub(prog.Created))+" ago", prog.Created.UTC().Format(time.RFC3339)
			}
			row.Progress = append(row.Progress, pageRequestProgress{
				Deviation: prog.Deviation,
				Seat:      clean(participantLabel(prog.Seat)),
				MessageID: clean(prog.MessageID),
				Time:      when,
				TimeAt:    whenAt,
				Summary:   clean(prog.Summary),
				Read:      prog.Read,
			})
		}
	}
	// The deadline words are said once, on the meta line; the fact list
	// holds the observations only.
	for _, f := range requestFacts(r) {
		row.Facts = append(row.Facts, requestFact{f.State, clean(f.Text)})
	}
	for _, t := range r.Tasks {
		row.Tasks = append(row.Tasks, cleanTitle(t.Title)+" ("+clean(t.TaskID)+"): "+t.Binding+", "+clean(formatRequestTaskState(t)))
	}
	row.Full = row.Full || ((r.Open || r.ObligationState == ObligationExpired || r.ObligationState == ObligationUnknown) && (len(row.Progress) > 0 || len(row.Tasks) > 0))
	for _, card := range named[msg.Key] {
		row.Mentions = append(row.Mentions, "“"+cleanTitle(card.Title)+"” ("+clean(card.ID)+")")
	}
	if !row.Full {
		return row
	}
	if !hasControl(msg.Key) {
		row.Actions = append(row.Actions, newOwnerAction("Dismiss this request from the board", "amq-board", "dismiss", "--message", msg.Key))
	}
	return row
}

// olderRow is the compact row of the Older view: what was asked, by whom,
// of whom, and when, with the thread command. Bodies stay in --json.
func olderRow(r Request, now time.Time) pageRequest {
	msg := r.Message
	row := pageRequest{ReplacedBy: r.ReplacedBy, Key: clean(msg.Key), MessageID: clean(msg.ID), Kind: clean(kindWord(msg.Kind, r.Ruling)), Title: cleanTitle(msg.Subject), From: clean(msg.From), Age: "time unknown", Summary: clean(r.Summary)}
	if row.Title == "" {
		row.Title = "(no subject)"
	}
	row.Prefix, row.Title = commitPrefix(row.Title)
	if r.Sender != nil {
		row.From = clean(participantLabel(*r.Sender))
	}
	row.To = clean(requestRecipients(r))
	if at, ok := messageTime(msg); ok {
		row.Age, row.AgeAt = age(now.Sub(at))+" ago", at.UTC().Format(time.RFC3339)
	}
	row.Deadline = strings.TrimPrefix(requestDeadline(r), " · ")
	if !r.ReplyBy.IsZero() {
		// The clock comes from the same server-side formatter as the
		// header's snapshot time, zone word included, so a page opened on
		// another machine cannot be misread; the distance is named once
		// beside it and a past due says overdue in warning ink.
		row.ReplyBy, row.ReplyByAt = clockWords(r.ReplyBy), r.ReplyBy.Format(time.RFC3339)
		row.Overdue = r.ReplyBy.Before(now)
		row.ReplyIn = deadlineDistance(r.ReplyBy, now)
		row.DeadlineLabel = deadlineLabel(r.Ruling && slices.Contains(msg.To, reservedHuman))
	}
	row.Read = r.read
	return row
}
