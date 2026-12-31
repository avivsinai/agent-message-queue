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
// not read. Ended is nil while the item is open.
type FollowedItem struct {
	ID, Repo               string
	Number                 int
	PullRequest            bool
	CreatedAt              time.Time
	Replies, Reviews       []FollowedEvent
	RepliesCut, ReviewsCut bool
	Ended                  *FollowedEvent
}

// FollowedRead is one read. Err is the public reason of a failed one. The cut
// times say how far back a cut list reaches; zero is a complete list.
type FollowedRead struct {
	Err, Viewer            string
	Items                  []FollowedItem
	OpenTotal              int
	OpenCutAt, ClosedCutAt time.Time
	BoardRepos             []string
}

type followedRecord struct {
	Repo      string    `json:"repo"`
	Number    int       `json:"number"`
	RepliesAt time.Time `json:"replies_at,omitzero"`
	ReviewsAt time.Time `json:"reviews_at,omitzero"`
	Seen      []string  `json:"seen,omitempty"`
	EndedID   string    `json:"ended_id,omitempty"`
	EndedAt   time.Time `json:"ended_at,omitzero"`
	// Missing counts complete reads without the item, and MissingAt is the
	// last good read before the first of them.
	Missing   int       `json:"missing,omitempty"`
	MissingAt time.Time `json:"missing_at,omitzero"`
}

// FollowedState is what the last reads established: identities and times.
type FollowedState struct {
	Schema       string                    `json:"schema"`
	Viewer       string                    `json:"viewer,omitempty"`
	StartedAt    time.Time                 `json:"started_at,omitzero"`
	ReadAt       time.Time                 `json:"read_at,omitzero"`
	AttemptedAt  time.Time                 `json:"attempted_at,omitzero"`
	Failures     int                       `json:"failures,omitempty"`
	FailingSince time.Time                 `json:"failing_since,omitzero"`
	FailureTold  bool                      `json:"failure_told,omitempty"`
	Items        map[string]followedRecord `json:"items,omitempty"`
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
	next := FollowedState{Schema: followedSchema, Viewer: read.Viewer, StartedAt: state.StartedAt, ReadAt: now, AttemptedAt: now, Items: maps.Clone(state.Items)}
	if next.Items == nil {
		next.Items = map[string]followedRecord{}
	}
	maps.DeleteFunc(next.Items, func(_ string, r followedRecord) bool {
		idle := cmp.Or(r.EndedAt, r.MissingAt)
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
		updated, lines, count := record.advance(it)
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

	if first {
		line := fmt.Sprintf("Following %s in public repositories outside this board. Earlier activity is not listed.", pluralize(len(next.Items), "open item"))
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
	return next, followedNotice(events, news.String(), status)
}

func (state FollowedState) failed(reason string, now time.Time) (FollowedState, FollowedNotice) {
	if state.Failures == 0 {
		state.FailingSince = now
	}
	state.Failures++
	state.AttemptedAt = now
	if state.Failures < followedStreak || state.FailureTold {
		return state, FollowedNotice{}
	}
	state.FailureTold = true
	return state, followedNotice(0, "", []string{fmt.Sprintf("Followed items could not be read since %s: %s. News since then is unknown.", state.FailingSince.Format(followedTime), reason)})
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
// event of another person. A reply is new when its identity is not recorded
// and it is not older than the newest recorded one: after a deletion an older
// reply moves into the window.
func (r followedRecord) advance(it FollowedItem) (followedRecord, []string, int) {
	next := followedRecord{Repo: it.Repo, Number: it.Number, RepliesAt: r.RepliesAt, ReviewsAt: r.ReviewsAt}
	var news []FollowedEvent
	cut, bots := false, 0
	collect := func(list []FollowedEvent, listCut bool, newest *time.Time) {
		from, allNew := *newest, true
		for _, e := range list {
			next.Seen = append(next.Seen, e.ID)
			if e.At.After(*newest) {
				*newest = e.At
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
	slices.SortStableFunc(news, func(a, b FollowedEvent) int { return a.At.Compare(b.At) })
	if e := it.Ended; e != nil {
		next.EndedID, next.EndedAt = e.ID, e.At
		if e.ID != r.EndedID && !e.Own {
			news = append(news, *e)
		}
	}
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

func (e FollowedEvent) line() string {
	by := " by " + cmp.Or(e.Who, "an unknown account")
	if e.Bot {
		by += " (bot)"
	}
	if e.Detail != "" {
		by += " (" + e.Detail + ")"
	}
	return fmt.Sprintf("%s%s, %s: %s", e.What, by, e.At.UTC().Format(followedTime), e.URL)
}

func followedNotice(events int, news string, status []string) FollowedNotice {
	if events == 0 && len(status) == 0 {
		return FollowedNotice{}
	}
	subject, body := "Followed items: status", ""
	if events > 0 {
		subject = "Followed items: " + pluralize(events, "update")
		body = "Updates on issues and pull requests that your account opened in public repositories outside this board.\n" + news + "\n"
	}
	if len(status) > 0 {
		body += strings.Join(status, "\n") + "\n"
	}
	return FollowedNotice{Subject: subject, Body: body + "This message asks for no action.\n"}
}
