package board

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Followed items are the account's own issues and pull requests in public
// repositories outside the board. They are never board items: no floor rule,
// card or lead instruction can see them.
const (
	followedSchema = "amq/board-followed/v1"
	followedFile   = "followed.json"
	// followedEventLimit decides whether another item still fits in a message.
	// One item is always reported whole, so the first one can pass the limit.
	// Items that do not fit stay unrecorded and go in the next message.
	followedEventLimit = 20
	// followedStreak is how many reads in a row must fail, or miss an item,
	// before a message says so.
	followedStreak = 3
	// followedClockSlack covers a local clock ahead of GitHub's.
	followedClockSlack = 5 * time.Minute
	// followedKeep keeps the record of a closed or missing item, so one that
	// returns repeats no old news and loses no new one.
	followedKeep = 30 * 24 * time.Hour
	followedTime = "2006-01-02 15:04 UTC"
)

// FollowedEvent is one reply, review or end of an item. It has no text of
// its author.
type FollowedEvent struct {
	ID, What, Detail, Who, URL string
	At                         time.Time
	Bot, Own                   bool
}

// FollowedItem is one item of a read. A cut list has older events that were
// not read. Check is the final check result of the newest head commit on an
// open pull request, nil while pending or absent. Ended is nil while open.
type FollowedItem struct {
	ID, Repo, Title, URL   string
	Number                 int
	PullRequest, Private   bool
	CreatedAt              time.Time
	Replies, Reviews       []FollowedEvent
	RepliesCut, ReviewsCut bool
	Check                  *FollowedEvent
	Ended                  *FollowedEvent
}

// FollowedRead is one read. Err is the public reason of a failed one. The cut
// times say how far back a cut list reaches; zero is a complete list.
type FollowedRead struct {
	Err, Viewer            string
	IncludePrivate         bool
	Items                  []FollowedItem
	OpenTotal, OpenCut     int
	ClosedTotal, ClosedCut int
	OpenCutAt, ClosedCutAt time.Time
	BoardRepos             []string
}

type followedRecord struct {
	Repo              string    `json:"repo"`
	Number            int       `json:"number"`
	Title             string    `json:"title,omitempty"`
	URL               string    `json:"url,omitempty"`
	PullRequest       bool      `json:"pull_request,omitempty"`
	Private           bool      `json:"private,omitempty"`
	RepliesAt         time.Time `json:"replies_at,omitzero"`
	ReviewsAt         time.Time `json:"reviews_at,omitzero"`
	Seen              []string  `json:"seen,omitempty"`
	CheckID           string    `json:"check_id,omitempty"`
	CheckHead         string    `json:"check_head,omitempty"`
	NotifiedCheckHead string    `json:"notified_check_head,omitempty"`
	CheckBaseline     bool      `json:"check_baseline,omitempty"`
	CheckAt           time.Time `json:"check_at,omitzero"`
	PendingCheckID    string    `json:"pending_check_id,omitempty"`
	PendingCheckAt    time.Time `json:"pending_check_at,omitzero"`
	EndedID           string    `json:"ended_id,omitempty"`
	EndedAt           time.Time `json:"ended_at,omitzero"`
	HistoryCut        bool      `json:"history_cut,omitempty"`
	LastEvent         string    `json:"last_event,omitempty"`
	LastEventAt       time.Time `json:"last_event_at,omitzero"`
	LastEventURL      string    `json:"last_event_url,omitempty"`
	// Missing counts complete reads without the item, and MissingAt is the
	// last good read before the first of them.
	Missing   int       `json:"missing,omitempty"`
	MissingAt time.Time `json:"missing_at,omitzero"`
}

// FollowedState is what the last reads established: identities, times, and
// quiet board display metadata (no comment or review text).
type FollowedState struct {
	Schema         string                    `json:"schema"`
	Viewer         string                    `json:"viewer,omitempty"`
	IncludePrivate bool                      `json:"include_private,omitempty"`
	StartedAt      time.Time                 `json:"started_at,omitzero"`
	ReadAt         time.Time                 `json:"read_at,omitzero"`
	AttemptedAt    time.Time                 `json:"attempted_at,omitzero"`
	Failures       int                       `json:"failures,omitempty"`
	FailingSince   time.Time                 `json:"failing_since,omitzero"`
	FailureTold    bool                      `json:"failure_told,omitempty"`
	LastError      string                    `json:"last_error,omitempty"`
	OpenCut        int                       `json:"open_cut,omitempty"`
	ClosedCut      int                       `json:"closed_cut,omitempty"`
	Items          map[string]followedRecord `json:"items,omitempty"`
}

// FollowedViewItem is one row in the quiet "Opened elsewhere" board group.
type FollowedViewItem struct {
	Title       string    `json:"title"`
	Repo        string    `json:"repo"`
	Number      int       `json:"number"`
	PullRequest bool      `json:"pull_request,omitempty"`
	Private     bool      `json:"private,omitempty"`
	Event       string    `json:"event"`
	EventAt     time.Time `json:"event_at,omitzero"`
	URL         string    `json:"url"`
	HistoryCut  bool      `json:"history_cut,omitempty"`
}

// FollowedView is the board projection of followed outside items.
type FollowedView struct {
	ReadAt    time.Time          `json:"read_at,omitzero"`
	ReadError string             `json:"read_error,omitempty"`
	CutNotes  []string           `json:"cut_notes,omitempty"`
	Items     []FollowedViewItem `json:"items,omitempty"`
	Empty     string             `json:"empty,omitempty"`
}

// FollowedNotice is one message; an empty Body sends nothing.
type FollowedNotice struct{ Subject, Body string }

// ReadFollowed returns the zero state when there is no file.
func (s Store) ReadFollowed() (FollowedState, error) {
	state := FollowedState{Schema: followedSchema}
	raw, err := fsq.ReadRegularNoFollowBounded(filepath.Join(s.Dir, followedFile), 16<<20)
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return state, fmt.Errorf("followed items state: %w", err)
	}
	if state.Schema != followedSchema {
		return state, errors.New("followed items state: schema not supported")
	}
	return state, nil
}

func (s Store) WriteFollowed(state FollowedState) error {
	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	if _, err := s.writeFile(followedFile, append(raw, '\n'), 0o600); err != nil {
		return fmt.Errorf("followed items state: %w", err)
	}
	return nil
}

// RemoveFollowed forgets the state, so switching the setting on again starts
// without old news.
func (s Store) RemoveFollowed() error {
	if err := os.Remove(filepath.Join(s.Dir, followedFile)); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// FollowedRevision returns a cheap fingerprint of followed.json so serve can
// notice updates without re-reading the file on every request.
func (s Store) FollowedRevision() string {
	info, err := os.Stat(filepath.Join(s.Dir, followedFile))
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		return "err"
	}
	return fmt.Sprintf("%d:%d", info.Size(), info.ModTime().UnixNano())
}

// View projects the stored followed state into the quiet "Opened elsewhere"
// board group. Private rows are included only when includePrivate is true so
// opting out takes effect immediately on the next refresh. A failed or unread
// state says "not read", never "no news".
func (state FollowedState) View(includePrivate bool) *FollowedView {
	v := &FollowedView{ReadAt: state.ReadAt}
	if state.Failures > 0 {
		reason := cmp.Or(state.LastError, "unknown error")
		v.ReadError = "Followed items were not read: " + reason + "."
		if !state.ReadAt.IsZero() {
			v.ReadError += " Showing the last read from " + state.ReadAt.UTC().Format(followedTime) + "."
		}
	}
	if state.OpenCut > 0 {
		v.CutNotes = append(v.CutNotes, fmt.Sprintf("%s not read (open item limit reached).", pluralize(state.OpenCut, "older open item")))
	}
	if state.ClosedCut > 0 {
		v.CutNotes = append(v.CutNotes, fmt.Sprintf("%s not read (closed item limit reached).", pluralize(state.ClosedCut, "older closed item")))
	}
	historyCut := 0
	for _, r := range state.Items {
		if r.Missing >= followedStreak || (!includePrivate && r.Private) {
			continue
		}
		if r.HistoryCut {
			historyCut++
		}
		kind := "issues"
		if r.PullRequest {
			kind = "pull"
		}
		fallbackURL := fmt.Sprintf("https://github.com/%s/%s/%d", r.Repo, kind, r.Number)
		v.Items = append(v.Items, FollowedViewItem{
			Title:       cmp.Or(cleanFollowedTitle(r.Title), fmt.Sprintf("%s#%d", r.Repo, r.Number)),
			Repo:        r.Repo,
			Number:      r.Number,
			PullRequest: r.PullRequest,
			Private:     r.Private,
			Event:       cmp.Or(r.LastEvent, "opened"),
			EventAt:     r.LastEventAt,
			URL:         cmp.Or(r.LastEventURL, r.URL, fallbackURL),
			HistoryCut:  r.HistoryCut,
		})
	}
	if historyCut > 0 {
		v.CutNotes = append(v.CutNotes, fmt.Sprintf("%s had older replies or reviews not read (history limit reached).", pluralize(historyCut, "item")))
	}
	slices.SortFunc(v.Items, func(a, b FollowedViewItem) int {
		if c := b.EventAt.Compare(a.EventAt); c != 0 {
			return c
		}
		return cmp.Or(strings.Compare(a.Repo, b.Repo), cmp.Compare(a.Number, b.Number))
	})
	if len(v.Items) == 0 && v.ReadError == "" {
		if state.ReadAt.IsZero() {
			v.Empty = "Followed items have not been read yet."
		} else {
			v.Empty = "No open items in outside repositories."
		}
	}
	return v
}

func cleanFollowedTitle(s string) string {
	s = strings.TrimSpace(clean(s))
	if len(s) > 120 {
		runes := []rune(s)
		if len(runes) > 120 {
			s = string(runes[:119]) + "…"
		}
	}
	return s
}

// ClosedSince is the time from which the next read needs closed items. A
// missing item can have closed while GitHub's search still lagged.
func (state FollowedState) ClosedSince() time.Time {
	since := state.ReadAt
	for _, r := range state.Items {
		if r.Missing > 0 && r.MissingAt.Before(since) {
			since = r.MissingAt
		}
	}
	return since
}

// Advance compares one read with the state. It returns the state to store
// once the notice is sent, so an unsent notice is built again next time.
func (state FollowedState) Advance(read FollowedRead, now time.Time) (FollowedState, FollowedNotice) {
	now = now.UTC()
	if read.Err != "" {
		return state.failed(read.Err, now)
	}
	if state.Viewer != read.Viewer {
		state = FollowedState{Schema: followedSchema, Viewer: read.Viewer}
	}
	var status []string
	if state.FailureTold {
		status = append(status, "Followed items can be read again.")
		if !state.ReadAt.IsZero() {
			status[0] += " The last good read before this one was at " + state.ReadAt.Format(followedTime) + "."
		}
	}
	first, since := state.ReadAt.IsZero(), state.ReadAt.Add(-followedClockSlack)
	if first {
		state.StartedAt = now
	}
	if since.Before(state.StartedAt) {
		since = state.StartedAt
	}
	openCut, closedCut := read.OpenCut, read.ClosedCut
	if openCut == 0 && !read.OpenCutAt.IsZero() && read.OpenTotal > 0 {
		openReturned := 0
		for _, it := range read.Items {
			if it.Ended == nil {
				openReturned++
			}
		}
		if read.OpenTotal > openReturned {
			openCut = read.OpenTotal - openReturned
		}
	}
	if closedCut == 0 && !read.ClosedCutAt.IsZero() && read.ClosedTotal > 0 {
		closedReturned := 0
		for _, it := range read.Items {
			if it.Ended != nil {
				closedReturned++
			}
		}
		if read.ClosedTotal > closedReturned {
			closedCut = read.ClosedTotal - closedReturned
		}
	}
	next := FollowedState{
		Schema:         followedSchema,
		Viewer:         read.Viewer,
		IncludePrivate: read.IncludePrivate,
		StartedAt:      state.StartedAt,
		ReadAt:         now,
		AttemptedAt:    now,
		OpenCut:        openCut,
		ClosedCut:      closedCut,
		Items:          maps.Clone(state.Items),
	}
	if next.Items == nil {
		next.Items = map[string]followedRecord{}
	}
	maps.DeleteFunc(next.Items, func(_ string, r followedRecord) bool {
		idle := cmp.Or(r.EndedAt, r.MissingAt)
		if !read.IncludePrivate && r.Private {
			return true
		}
		return slices.Contains(read.BoardRepos, strings.ToLower(r.Repo)) || !idle.IsZero() && now.Sub(idle) > followedKeep
	})

	items := slices.Clone(read.Items)
	slices.SortFunc(items, func(a, b FollowedItem) int {
		return cmp.Or(strings.Compare(a.Repo, b.Repo), cmp.Compare(a.Number, b.Number))
	})
	present := map[string]bool{}
	var news strings.Builder
	events, deferred := 0, 0
	for _, it := range items {
		present[it.ID] = true
		record, known := next.Items[it.ID]
		if !known {
			if it.Ended != nil && (first || !it.Ended.At.After(since)) {
				// It ended before the last good read, or before the first one.
				continue
			}
			if !first {
				record.RepliesAt, record.ReviewsAt = since, since
			}
		}
		updated, lines, count := record.advance(it, now, first)
		if !first && count > 0 {
			if events > 0 && events+count > followedEventLimit {
				deferred++
				continue
			}
			events += count
			kind := "issue"
			if it.PullRequest {
				kind = "pull request"
			}
			fmt.Fprintf(&news, "\n%s#%d (%s)\n- %s\n", it.Repo, it.Number, kind, strings.Join(lines, "\n- "))
		}
		next.Items[it.ID] = updated
	}

	scopeWord := "public repositories"
	if read.IncludePrivate {
		scopeWord = "repositories"
	}
	if first {
		line := fmt.Sprintf("Following %s in %s outside this board. Earlier activity is not listed.", pluralize(len(next.Items), "open item"), scopeWord)
		if !read.OpenCutAt.IsZero() {
			line += fmt.Sprintf(" The account has %d; the most recently updated were read, and the others follow when they change.", read.OpenTotal)
		}
		status = append(status, line)
	} else {
		if read.OpenCutAt.After(since) || read.ClosedCutAt.After(since) {
			status = append(status, "Coverage: more items changed since the last good read than one read returns. News may be missing.")
		}
		if gone := next.missing(present, read, since); gone > 0 {
			status = append(status, "No longer found in the account's public open or closed items: "+pluralize(gone, "followed item")+". Deleted, moved or made private are possible reasons.")
		}
	}
	if deferred > 0 {
		// The items left out must still count as changed at the next read.
		next.ReadAt = state.ReadAt
		status = append(status, fmt.Sprintf("%s changed too. The next message lists the changes.", pluralize(deferred, "more item")))
	}
	return next, followedNotice(events, news.String(), status, read.IncludePrivate)
}

func (state FollowedState) failed(reason string, now time.Time) (FollowedState, FollowedNotice) {
	if state.Failures == 0 {
		state.FailingSince = now
	}
	state.Failures++
	state.AttemptedAt = now
	state.LastError = reason
	if state.Failures < followedStreak || state.FailureTold {
		return state, FollowedNotice{}
	}
	state.FailureTold = true
	return state, followedNotice(0, "", []string{fmt.Sprintf("Followed items could not be read since %s: %s. News since then is unknown.", state.FailingSince.Format(followedTime), reason)}, state.IncludePrivate)
}

// missing counts the items that enough complete reads in a row now did not
// return, each once. The records stay, because a search can lag. A cut list
// says nothing about an item it does not hold.
func (state FollowedState) missing(present map[string]bool, read FollowedRead, since time.Time) int {
	gone := 0
	for id, r := range state.Items {
		if present[id] || !r.EndedAt.IsZero() || !read.OpenCutAt.IsZero() || !read.ClosedCutAt.IsZero() {
			continue
		}
		r.MissingAt = cmp.Or(r.MissingAt, since)
		if r.Missing++; r.Missing == followedStreak {
			gone++
		}
		state.Items[id] = r
	}
	return gone
}

// advance records what the item holds now and returns a line for each new
// event of another person, final check result on the newest head, or end.
// A reply is new when its identity is not recorded and it is not older than
// the newest recorded one: after a deletion an older reply moves into the window.
// A final check result is emitted only after two successive scheduled reads
// observe the same {oid, state}, preventing between-workflow flap notices.
func (r followedRecord) advance(it FollowedItem, now time.Time, first bool) (followedRecord, []string, int) {
	notifiedHead := cmp.Or(r.NotifiedCheckHead, r.CheckHead)
	if notifiedHead == "" && r.CheckID != "" && !r.CheckBaseline {
		// Legacy persisted record (before NotifiedCheckHead existed): treat its recorded head as notified.
		notifiedHead = followedCheckHead(r.CheckID, "")
	}
	next := followedRecord{
		Repo:              it.Repo,
		Number:            it.Number,
		Title:             cmp.Or(cleanFollowedTitle(it.Title), r.Title),
		URL:               cmp.Or(it.URL, r.URL),
		PullRequest:       it.PullRequest,
		Private:           it.Private,
		RepliesAt:         r.RepliesAt,
		ReviewsAt:         r.ReviewsAt,
		CheckID:           r.CheckID,
		NotifiedCheckHead: notifiedHead,
		CheckBaseline:     r.CheckBaseline,
		CheckAt:           r.CheckAt,
		HistoryCut:        it.RepliesCut || it.ReviewsCut,
	}
	var news []FollowedEvent
	var newestAnswer *FollowedEvent
	cut, bots := false, 0
	collect := func(list []FollowedEvent, listCut bool, newest *time.Time) {
		from, allNew := *newest, true
		for _, e := range list {
			next.Seen = append(next.Seen, e.ID)
			if e.At.After(*newest) {
				*newest = e.At
			}
			if !e.Own && !e.Bot && (newestAnswer == nil || e.At.After(newestAnswer.At)) {
				ev := e
				newestAnswer = &ev
			}
			switch {
			case slices.Contains(r.Seen, e.ID) || e.At.Before(from):
				allNew = false
			case e.Own:
			case e.Bot:
				bots++
			default:
				news = append(news, e)
			}
		}
		cut = cut || listCut && allNew
	}
	collect(it.Replies, it.RepliesCut, &next.RepliesAt)
	collect(it.Reviews, it.ReviewsCut, &next.ReviewsAt)
	var activeCheck *FollowedEvent
	checkBaseline := false
	if c := it.Check; c != nil && c.ID != "" {
		head := followedCheckHead(c.ID, c.Detail)
		check := *c
		switch {
		case first:
			// First read establishes baseline without notifying or stamping synthetic now.
			next.CheckID = check.ID
			next.CheckAt = check.At
			next.CheckBaseline = true
			next.NotifiedCheckHead = ""
			checkBaseline = check.At.IsZero()
			activeCheck = &check
		case check.ID == r.CheckID:
			// Unchanged confirmed (or baseline) result: preserve stored time and baseline distinction.
			confirmed := check
			confirmed.At = cmp.Or(r.CheckAt, check.At)
			checkBaseline = r.CheckBaseline && confirmed.At.IsZero()
			activeCheck = &confirmed
		case check.ID == r.PendingCheckID:
			// Two successive scheduled reads observed the same final {oid, state}.
			confirmedAt := cmp.Or(check.At, r.PendingCheckAt, now)
			check.At = confirmedAt
			next.CheckID = check.ID
			next.CheckAt = confirmedAt
			next.CheckBaseline = false
			activeCheck = &check
			if head == "" || head != notifiedHead {
				next.NotifiedCheckHead = head
				news = append(news, check)
			}
		default:
			// First observation of this {oid, state}: hold as pending until confirmed next read.
			next.PendingCheckID = check.ID
			next.PendingCheckAt = cmp.Or(check.At, now)
			if r.CheckID != "" && head != "" && followedCheckHead(r.CheckID, "") == head {
				prev := check
				prev.ID = r.CheckID
				prev.What = followedCheckWhat(r.CheckID)
				prev.At = r.CheckAt
				checkBaseline = r.CheckBaseline && prev.At.IsZero()
				activeCheck = &prev
			}
		}
	}
	slices.SortStableFunc(news, func(a, b FollowedEvent) int { return a.At.Compare(b.At) })
	if e := it.Ended; e != nil {
		next.EndedID, next.EndedAt = e.ID, e.At
		if e.ID != r.EndedID && !e.Own {
			news = append(news, *e)
		}
	}
	next.LastEvent, next.LastEventAt, next.LastEventURL = followedBoardEvent(it, newestAnswer, activeCheck, checkBaseline)
	lines := make([]string, 0, len(news)+2)
	for _, e := range news {
		lines = append(lines, e.line())
	}
	count := len(news)
	if cut {
		// Unread replies can hold a person's, so this is news of its own.
		count = max(count, 1)
		lines = append(lines, "There may be earlier new replies or reviews. Only the newest were read.")
	}
	if bots > 0 {
		lines = append(lines, "Not listed: "+pluralize(bots, "new event")+" by bots.")
	}
	return next, lines, count
}

func followedCheckHead(id, fallback string) string {
	if rest, ok := strings.CutPrefix(id, "check:"); ok {
		if oid, _, ok := strings.Cut(rest, ":"); ok && oid != "" {
			return oid
		}
	}
	return fallback
}

func followedCheckWhat(id string) string {
	if strings.HasSuffix(id, ":passed") {
		return "Checks passed"
	}
	return "Checks failed"
}

func followedBoardEvent(it FollowedItem, answer, check *FollowedEvent, checkBaseline bool) (string, time.Time, string) {
	if e := it.Ended; e != nil {
		label := "closed"
		if e.What == "Merged" {
			label = "merged"
		}
		return label, e.At, e.URL
	}
	var label, link string
	var at time.Time
	if answer != nil {
		label = "answered"
		if answer.Who != "" {
			label = "answered by " + answer.Who
		}
		at, link = answer.At, answer.URL
	}
	if check != nil {
		// A baseline check with unknown time never outranks a real GitHub reply or review.
		if answer == nil || (!checkBaseline && !check.At.IsZero() && !check.At.Before(at)) {
			label = strings.ToLower(check.What)
			at, link = check.At, check.URL
		}
	}
	if label == "" {
		return "opened", it.CreatedAt, it.URL
	}
	return label, at, link
}

func (e FollowedEvent) line() string {
	if e.What == "Checks failed" || e.What == "Checks passed" {
		head := ""
		if e.Detail != "" {
			head = " (" + e.Detail + ")"
		}
		return fmt.Sprintf("%s%s, %s: %s", e.What, head, e.At.UTC().Format(followedTime), e.URL)
	}
	by := " by " + cmp.Or(e.Who, "an unknown account")
	if e.Bot {
		by += " (bot)"
	}
	if e.Detail != "" {
		by += " (" + e.Detail + ")"
	}
	return fmt.Sprintf("%s%s, %s: %s", e.What, by, e.At.UTC().Format(followedTime), e.URL)
}

func followedNotice(events int, news string, status []string, includePrivate bool) FollowedNotice {
	if events == 0 && len(status) == 0 {
		return FollowedNotice{}
	}
	scopeWord := "public repositories"
	if includePrivate {
		scopeWord = "repositories"
	}
	subject, body := "Followed items: status", ""
	if events > 0 {
		subject = "Followed items: " + pluralize(events, "update")
		body = "Updates on issues and pull requests that your account opened in " + scopeWord + " outside this board.\n" + news + "\n"
	}
	if len(status) > 0 {
		body += strings.Join(status, "\n") + "\n"
	}
	return FollowedNotice{Subject: subject, Body: body + "This message asks for no action.\n"}
}
