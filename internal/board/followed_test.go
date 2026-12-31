package board

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var followedStart = time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)

// followedClock runs one read every ten minutes through the stored file, as a
// watch that restarts between two reads does.
type followedClock struct {
	t     *testing.T
	store Store
	now   time.Time
}

func newFollowedClock(t *testing.T, items ...FollowedItem) *followedClock {
	c := &followedClock{t: t, store: noticeStore(t), now: followedStart}
	if err := os.MkdirAll(c.store.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if body := c.read(FollowedRead{Items: items}); !strings.Contains(body, fmt.Sprintf("Following %d open item", len(items))) {
		t.Fatalf("first message = %q", body)
	}
	return c
}

func (c *followedClock) read(read FollowedRead) string {
	c.t.Helper()
	state, err := c.store.ReadFollowed()
	if err != nil {
		c.t.Fatal(err)
	}
	if read.Viewer == "" {
		read.Viewer = "U_me"
	}
	next, notice := state.Advance(read, c.now)
	if err := c.store.WriteFollowed(next); err != nil {
		c.t.Fatal(err)
	}
	c.now = c.now.Add(10 * time.Minute)
	return notice.Body
}

func (c *followedClock) items(items ...FollowedItem) string {
	c.t.Helper()
	return c.read(FollowedRead{Items: items})
}

func followedReply(id string, minute int, who string) FollowedEvent {
	return FollowedEvent{ID: id, What: "Reply", Who: who, URL: "https://github.com/o/r/issues/1#" + id, At: followedStart.Add(time.Duration(minute) * time.Minute)}
}

func followedIssue(replies ...FollowedEvent) FollowedItem {
	return FollowedItem{ID: "I_1", Repo: "o/r", Number: 1, CreatedAt: followedStart.Add(-time.Hour), Replies: replies}
}

func wantFollowed(t *testing.T, body string, want ...string) {
	t.Helper()
	if len(want) == 0 && body != "" {
		t.Fatalf("message = %q, want none", body)
	}
	for _, w := range want {
		if strings.Count(body, w) != 1 {
			t.Fatalf("message = %q, want %q once", body, w)
		}
	}
}

func TestFollowedReplyIsToldOnceAcrossRestarts(t *testing.T) {
	old, fresh := followedReply("C_old", -30, "ann"), followedReply("C_new", 5, "ann")
	c := newFollowedClock(t, followedIssue(old))
	bot := followedReply("C_bot", 6, "ci")
	bot.Bot = true
	own := followedReply("C_own", 7, "me")
	own.Own = true
	body := c.items(followedIssue(old, fresh, bot, own))
	wantFollowed(t, body, "Not listed: 1 new event by bots.", "- Reply by ann, 2026-01-02 12:05 UTC: https://github.com/o/r/issues/1#C_new\n", "asks for no action")
	if strings.Contains(body, "C_old") || strings.Contains(body, "C_own") {
		t.Fatalf("message lists old or own activity: %q", body)
	}
	wantFollowed(t, c.items(followedIssue(old, fresh, bot, own)))
	raw, err := os.ReadFile(filepath.Join(c.store.Dir, followedFile))
	if err != nil || strings.Contains(string(raw), "ann") {
		t.Fatalf("state = %s, %v; want identities without logins", raw, err)
	}
}

func TestFollowedBotAloneSendsNothing(t *testing.T) {
	c := newFollowedClock(t, followedIssue())
	bot := followedReply("C_bot", 5, "ci")
	bot.Bot = true
	wantFollowed(t, c.items(followedIssue(bot)))
}

func TestFollowedCutAndShiftedHistory(t *testing.T) {
	a, b := followedReply("C_a", -20, "ann"), followedReply("C_b", -10, "ann")
	c := newFollowedClock(t, followedIssue(b))
	// C_b was deleted, so the older C_a moved into the window.
	wantFollowed(t, c.items(followedIssue(a)))
	it := followedIssue(followedReply("C_c", 15, "ann"), followedReply("C_d", 16, "bob"))
	it.RepliesCut = true
	wantFollowed(t, c.items(it), "C_c", "C_d", "There may be earlier new replies or reviews.")
}

func TestFollowedItemEnds(t *testing.T) {
	c := newFollowedClock(t, followedIssue())
	closed := followedIssue(followedReply("C_last", 5, "ann"))
	closed.Ended = &FollowedEvent{ID: "E_1", What: "Closed", Detail: "not planned", Who: "ann", URL: "https://github.com/o/r/issues/1", At: followedStart.Add(5 * time.Minute)}
	never := closed
	never.ID, never.Number = "I_never", 2
	never.Ended = &FollowedEvent{ID: "E_0", What: "Closed", Who: "ann", At: followedStart.Add(-time.Minute)}
	body := c.items(closed, never)
	wantFollowed(t, body, "C_last", "- Closed by ann (not planned), 2026-01-02 12:05 UTC: https://github.com/o/r/issues/1\n")
	if strings.Contains(body, "o/r#2") {
		t.Fatalf("message lists an item that ended before the first read: %q", body)
	}
	wantFollowed(t, c.items(closed, never))
	// Out of both lists, then reopened: no missing line and no old news.
	for range 4 {
		wantFollowed(t, c.items())
	}
	wantFollowed(t, c.items(followedIssue(closed.Replies...)))
}

func TestFollowedItemGoneIsNotNamed(t *testing.T) {
	c := newFollowedClock(t, followedIssue())
	wantFollowed(t, c.read(FollowedRead{OpenCutAt: followedStart.Add(-time.Hour)}))
	wantFollowed(t, c.items())
	wantFollowed(t, c.items())
	body := c.items()
	wantFollowed(t, body, "No longer found in the account's public open or closed items: 1 followed item.")
	if strings.Contains(body, "o/r") {
		t.Fatalf("message names an item that may be private: %q", body)
	}
	wantFollowed(t, c.items())
}

// Review finding: an item that left the open search before it reached the closed one was forgotten, so its close was never told.
func TestFollowedMissingItemReturnsClosed(t *testing.T) {
	c := newFollowedClock(t, followedIssue())
	for range 5 {
		c.items()
	}
	if state, err := c.store.ReadFollowed(); err != nil || state.ClosedSince().After(followedStart) {
		t.Fatalf("closed items needed since %v, %v; want the last read that held the item", state.ClosedSince(), err)
	}
	closed := followedIssue(followedReply("C_last", 5, "ann"))
	closed.Ended = &FollowedEvent{ID: "E_1", What: "Closed", Who: "ann", At: followedStart.Add(5 * time.Minute)}
	wantFollowed(t, c.items(closed), "C_last", "Closed by ann")
	wantFollowed(t, c.items(closed))
}

// Review finding: an old item outside the cut open list was dropped without a word when it ended.
func TestFollowedItemOutsideTheCutListEnds(t *testing.T) {
	c := newFollowedClock(t)
	cut := FollowedRead{OpenCutAt: followedStart.Add(-time.Hour)}
	wantFollowed(t, c.read(cut))
	it := followedIssue(followedReply("C_old", -30, "ann"), followedReply("C_last", 15, "ann"))
	it.Ended = &FollowedEvent{ID: "E_1", What: "Merged", Who: "ann", At: followedStart.Add(16 * time.Minute)}
	cut.Items = []FollowedItem{it}
	body := c.read(cut)
	wantFollowed(t, body, "C_last", "Merged by ann")
	if strings.Contains(body, "C_old") {
		t.Fatalf("message lists old activity: %q", body)
	}
	wantFollowed(t, c.read(cut))
}

// A cut list is a gap only when it can hide a change since the last good read.
func TestFollowedCutListIsToldOnlyWhenNewsCanBeMissing(t *testing.T) {
	c := newFollowedClock(t, followedIssue())
	wantFollowed(t, c.read(FollowedRead{Items: []FollowedItem{followedIssue()}, OpenTotal: 73, OpenCutAt: followedStart.Add(-time.Hour)}))
	wantFollowed(t, c.read(FollowedRead{Items: []FollowedItem{followedIssue()}, OpenCutAt: c.now.Add(-time.Minute)}), "News may be missing.")
	wantFollowed(t, c.read(FollowedRead{Items: []FollowedItem{followedIssue()}, ClosedCutAt: c.now.Add(-time.Minute)}), "News may be missing.")
}

func TestFollowedRepositoryJoinsAndLeavesTheBoard(t *testing.T) {
	c := newFollowedClock(t, followedIssue())
	for range 4 {
		wantFollowed(t, c.read(FollowedRead{BoardRepos: []string{"o/r"}}))
	}
	old, ended := followedReply("C_board", 15, "ann"), followedIssue()
	ended.ID, ended.Number = "I_2", 2
	ended.Ended = &FollowedEvent{ID: "E_2", What: "Closed", At: followedStart.Add(20 * time.Minute)}
	wantFollowed(t, c.items(followedIssue(old), ended))
	wantFollowed(t, c.items(followedIssue(old, followedReply("C_after", 55, "ann")), ended), "C_after")
}

func TestFollowedFailedReads(t *testing.T) {
	c := newFollowedClock(t, followedIssue())
	failed := FollowedRead{Err: "gh api graphql failed (exit 1)"}
	wantFollowed(t, c.read(failed))
	wantFollowed(t, c.read(failed))
	wantFollowed(t, c.read(failed), "could not be read since 2026-01-02 12:10 UTC: gh api graphql failed (exit 1). News since then is unknown.")
	wantFollowed(t, c.read(failed))
	wantFollowed(t, c.items(followedIssue(followedReply("C_1", 25, "ann"))), "can be read again. The last good read before this one was at 2026-01-02 12:00 UTC.", "C_1")
}

func TestFollowedLongMessageContinues(t *testing.T) {
	c := newFollowedClock(t)
	var items []FollowedItem
	for n := 1; n <= 3; n++ {
		it := followedIssue()
		it.ID, it.Number = fmt.Sprintf("I_%d", n), n
		for i := range 9 {
			it.Replies = append(it.Replies, followedReply(fmt.Sprintf("C_%d_%d", n, i), 5, "ann"))
		}
		items = append(items, it)
	}
	wantFollowed(t, c.items(items...), "o/r#1 (issue)", "o/r#2 (issue)", "1 more item changed too.")
	wantFollowed(t, c.items(items...), "o/r#3 (issue)", "C_3_0")
	wantFollowed(t, c.items(items...))

	// Review finding: one item is told whole, also past the limit; the next one waits.
	c = newFollowedClock(t)
	long, next := followedIssue(), followedIssue(followedReply("C_next", 5, "ann"))
	next.ID, next.Number = "I_2", 2
	for i := range followedEventLimit + 1 {
		long.Replies = append(long.Replies, followedReply(fmt.Sprintf("C_%d", i), 5, "ann"))
	}
	body := c.items(long, next)
	wantFollowed(t, body, "o/r#1 (issue)", "1 more item changed too.")
	if n := strings.Count(body, "- Reply by ann"); n != followedEventLimit+1 {
		t.Fatalf("message lists %d replies, want all %d of the first item: %q", n, followedEventLimit+1, body)
	}
	wantFollowed(t, c.items(long, next), "o/r#2 (issue)", "C_next")
	wantFollowed(t, c.items(long, next))
}

func TestFollowedOtherAccountStartsAgain(t *testing.T) {
	c := newFollowedClock(t, followedIssue())
	body := c.read(FollowedRead{Viewer: "U_other", Items: []FollowedItem{followedIssue(followedReply("C_1", 5, "ann"))}})
	wantFollowed(t, body, "Following 1 open item ")
	if strings.Contains(body, "C_1") {
		t.Fatalf("message lists another account's news: %q", body)
	}
}
