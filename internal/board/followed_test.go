package board

import (
	"bytes"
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
	if err != nil || !strings.Contains(string(raw), "answered by ann") {
		t.Fatalf("state = %s, %v; want persisted board event summary", raw, err)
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

func TestFollowedOpenedElsewhereHappyPath(t *testing.T) {
	pr := FollowedItem{
		ID:          "PR_1",
		Repo:        "upstream/tool",
		Title:       "Fix edge case",
		URL:         "https://github.com/upstream/tool/pull/42",
		Number:      42,
		PullRequest: true,
		CreatedAt:   followedStart.Add(-time.Hour),
	}
	c := newFollowedClock(t, pr)

	// New reply appears in the quiet "Opened elsewhere" board group.
	prWithReply := pr
	prWithReply.Replies = []FollowedEvent{{
		ID: "C_1", What: "Reply", Who: "maintainer",
		URL: "https://github.com/upstream/tool/pull/42#issuecomment-1",
		At:  followedStart.Add(5 * time.Minute),
	}}
	wantFollowed(t, c.items(prWithReply), "Reply by maintainer")

	state, err := c.store.ReadFollowed()
	if err != nil {
		t.Fatal(err)
	}
	var html bytes.Buffer
	m := Model{Config: DefaultConfig(), GeneratedAt: c.now, Followed: state.View(false)}
	if err := WriteHTML(&html, m, ""); err != nil {
		t.Fatalf("WriteHTML: %v", err)
	}
	page := html.String()
	for _, want := range []string{
		"Opened elsewhere",
		"Fix edge case",
		"upstream/tool#42",
		"answered by maintainer",
		"2026-01-02 12:05 UTC",
		"https://github.com/upstream/tool/pull/42#issuecomment-1",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("board HTML missing %q", want)
		}
	}
	for _, forbid := range []string{"find a reviewer", "ready to merge"} {
		if strings.Contains(strings.ToLower(page), forbid) {
			t.Errorf("board HTML must not contain %q", forbid)
		}
	}

	// Merge sends one passive message, updates board row to "merged", and never repeats after restart.
	merged := prWithReply
	merged.Ended = &FollowedEvent{
		ID: "M_1", What: "Merged", Who: "maintainer",
		URL: "https://github.com/upstream/tool/pull/42",
		At:  followedStart.Add(15 * time.Minute),
	}
	wantFollowed(t, c.items(merged), "Merged by maintainer", "asks for no action")
	// Simulate restart: new read against stored state repeats nothing.
	wantFollowed(t, c.items(merged))

	state, err = c.store.ReadFollowed()
	if err != nil {
		t.Fatal(err)
	}
	view := state.View(false)
	if len(view.Items) != 1 || view.Items[0].Event != "merged" {
		t.Fatalf("merged view = %+v", view)
	}
}

func TestFollowedOpenedElsewhereTable(t *testing.T) {
	t.Run("check result stability across two reads", func(t *testing.T) {
		pr := FollowedItem{
			ID: "PR_chk", Repo: "o/r", Title: "Add feature", URL: "https://github.com/o/r/pull/9",
			Number: 9, PullRequest: true, CreatedAt: followedStart.Add(-time.Hour),
		}
		c := newFollowedClock(t, pr)
		failed := pr
		failed.Check = &FollowedEvent{
			ID: "check:abc1234567:failed", What: "Checks failed", Detail: "abc1234",
			URL: "https://github.com/o/r/pull/9/checks", At: followedStart.Add(5 * time.Minute),
		}
		// Single read holds candidate without emitting (guards against between-workflow flap).
		wantFollowed(t, c.items(failed))
		// Pending check resets the candidate.
		wantFollowed(t, c.items(pr))
		// First read after reset still holds candidate.
		wantFollowed(t, c.items(failed))
		// Second consecutive read with same {oid, state} emits once.
		wantFollowed(t, c.items(failed), "Checks failed (abc1234), 2026-01-02 12:05 UTC: https://github.com/o/r/pull/9/checks", "asks for no action")
		// Same head+state after restart sends nothing twice.
		wantFollowed(t, c.items(failed))
		// A 2-read-stable rerun on an already-notified head updates the board row without emitting a duplicate notice.
		rerunPassed := pr
		rerunPassed.Check = &FollowedEvent{
			ID: "check:abc1234567:passed", What: "Checks passed", Detail: "abc1234",
			URL: "https://github.com/o/r/pull/9/checks", At: followedStart.Add(6 * time.Minute),
		}
		wantFollowed(t, c.items(rerunPassed))
		st, err := c.store.ReadFollowed()
		if err != nil || len(st.View(false).Items) != 1 || st.View(false).Items[0].Event != "checks failed" {
			t.Fatalf("after 1st rerun read view = %+v, err = %v; want previous confirmed 'checks failed'", st.View(false), err)
		}
		wantFollowed(t, c.items(rerunPassed))
		st, err = c.store.ReadFollowed()
		if err != nil || len(st.View(false).Items) != 1 || st.View(false).Items[0].Event != "checks passed" {
			t.Fatalf("after 2nd rerun read view = %+v, err = %v; want updated 'checks passed'", st.View(false), err)
		}
		// New head flipping FAILURE -> SUCCESS -> SUCCESS replaces pending candidate without emitting FAILURE,
		// then emits SUCCESS once on the second consecutive SUCCESS read and never again after restart.
		flipFail := pr
		flipFail.Check = &FollowedEvent{
			ID: "check:def9876543:failed", What: "Checks failed", Detail: "def9876",
			URL: "https://github.com/o/r/pull/9/checks", At: followedStart.Add(24 * time.Minute),
		}
		passed := pr
		passed.Check = &FollowedEvent{
			ID: "check:def9876543:passed", What: "Checks passed", Detail: "def9876",
			URL: "https://github.com/o/r/pull/9/checks", At: followedStart.Add(25 * time.Minute),
		}
		wantFollowed(t, c.items(flipFail))
		wantFollowed(t, c.items(passed))
		wantFollowed(t, c.items(passed), "Checks passed (def9876)")
		wantFollowed(t, c.items(passed))
	})

	t.Run("baseline check vs later failure chronology and reply ordering", func(t *testing.T) {
		// Baseline check with unknown time must not hide a real reply, even across reloads,
		// while a later 2-read-stable failure after a reply must update the row, emit once,
		// and not be hidden behind the earlier reply.
		pr := FollowedItem{
			ID: "PR_base", Repo: "o/r", Title: "Baseline PR", URL: "https://github.com/o/r/pull/10",
			Number: 10, PullRequest: true, CreatedAt: followedStart.Add(-2 * time.Hour),
			Replies: []FollowedEvent{{
				ID: "C_base", What: "Reply", Who: "maintainer",
				URL: "https://github.com/o/r/pull/10#issuecomment-1",
				At:  followedStart.Add(-30 * time.Minute),
			}},
			Check: &FollowedEvent{
				ID: "check:1111111:passed", What: "Checks passed", Detail: "1111111",
				URL: "https://github.com/o/r/pull/10/checks",
			},
		}
		c := newFollowedClock(t, pr)
		// Same baseline check on reload still does not hide the real reply.
		wantFollowed(t, c.items(pr))
		st, err := c.store.ReadFollowed()
		if err != nil {
			t.Fatal(err)
		}
		if v := st.View(false); len(v.Items) != 1 || v.Items[0].Event != "answered by maintainer" {
			t.Fatalf("baseline view = %+v; want 'answered by maintainer' not hidden by baseline check", v)
		}

		// Baseline SUCCESS -> PENDING -> FAILURE -> FAILURE on the same head after a reply
		// must emit once and show "checks failed" (observed time > reply time), surviving reload.
		pending := pr
		pending.Check = nil
		pending.Replies = append(append([]FollowedEvent(nil), pr.Replies...), FollowedEvent{
			ID: "C_after", What: "Reply", Who: "maintainer",
			URL: "https://github.com/o/r/pull/10#issuecomment-2",
			At:  followedStart.Add(15 * time.Minute),
		})
		wantFollowed(t, c.items(pending), "Reply by maintainer")

		failed := pending
		failed.Check = &FollowedEvent{
			ID: "check:1111111:failed", What: "Checks failed", Detail: "1111111",
			URL: "https://github.com/o/r/pull/10/checks",
		}
		// Read 1 at +30m holds pending candidate with observed time +30m (> reply at +15m).
		wantFollowed(t, c.items(failed))
		// Read 2 at +40m confirms: emits once with first observed time (+30m) and updates row.
		wantFollowed(t, c.items(failed), "Checks failed (1111111), 2026-01-02 12:30 UTC")
		// Reload preserves observed time (+30m) so "checks failed" stays ahead of the +15m reply.
		wantFollowed(t, c.items(failed))
		st, err = c.store.ReadFollowed()
		if err != nil {
			t.Fatal(err)
		}
		v := st.View(false)
		if len(v.Items) != 1 || v.Items[0].Event != "checks failed" || !v.Items[0].EventAt.Equal(followedStart.Add(30*time.Minute)) {
			t.Fatalf("after confirmed failure view = %+v; want 'checks failed' at 12:30 UTC", v)
		}
	})

	t.Run("legacy persisted check record derives notified head", func(t *testing.T) {
		pr := FollowedItem{
			ID: "PR_leg", Repo: "o/r", Title: "Legacy PR", URL: "https://github.com/o/r/pull/12",
			Number: 12, PullRequest: true, CreatedAt: followedStart.Add(-time.Hour),
		}
		c := newFollowedClock(t)
		legacy := FollowedState{
			Schema: followedSchema,
			Viewer: "U_me",
			ReadAt: followedStart,
			Items: map[string]followedRecord{
				pr.ID: {
					Repo:        pr.Repo,
					Number:      pr.Number,
					Title:       pr.Title,
					URL:         pr.URL,
					PullRequest: true,
					CheckID:     "check:legacy1234:failed",
					CheckAt:     followedStart.Add(-5 * time.Minute),
				},
			},
		}
		if err := c.store.WriteFollowed(legacy); err != nil {
			t.Fatal(err)
		}
		failed := pr
		failed.Check = &FollowedEvent{
			ID: "check:legacy1234:failed", What: "Checks failed", Detail: "legacy1",
			URL: "https://github.com/o/r/pull/12/checks",
		}
		passed := pr
		passed.Check = &FollowedEvent{
			ID: "check:legacy1234:passed", What: "Checks passed", Detail: "legacy1",
			URL: "https://github.com/o/r/pull/12/checks",
		}
		// Same failed -> passed -> passed updates the board row without emitting a duplicate notice.
		wantFollowed(t, c.items(failed))
		wantFollowed(t, c.items(passed))
		wantFollowed(t, c.items(passed))
		st, err := c.store.ReadFollowed()
		if err != nil {
			t.Fatal(err)
		}
		if v := st.View(false); len(v.Items) != 1 || v.Items[0].Event != "checks passed" {
			t.Fatalf("legacy rerun view = %+v; want 'checks passed' with no duplicate notice", v)
		}
	})

	t.Run("merged PR preserves final check alongside merge", func(t *testing.T) {
		pr := FollowedItem{
			ID: "PR_mchk", Repo: "o/r", Title: "Merged with checks", URL: "https://github.com/o/r/pull/11",
			Number: 11, PullRequest: true, CreatedAt: followedStart.Add(-time.Hour),
		}
		c := newFollowedClock(t, pr)
		// First read sees final check while open.
		withCheck := pr
		withCheck.Check = &FollowedEvent{
			ID: "check:aaaaaaa:passed", What: "Checks passed", Detail: "aaaaaaa",
			URL: "https://github.com/o/r/pull/11/checks", At: followedStart.Add(5 * time.Minute),
		}
		wantFollowed(t, c.items(withCheck))
		// Second read: PR merged between reads with same final check present.
		merged := withCheck
		merged.Ended = &FollowedEvent{
			ID: "M_11", What: "Merged", Who: "maintainer",
			URL: "https://github.com/o/r/pull/11", At: followedStart.Add(8 * time.Minute),
		}
		wantFollowed(t, c.items(merged), "Checks passed (aaaaaaa)", "Merged by maintainer")
		wantFollowed(t, c.items(merged))
		st, _ := c.store.ReadFollowed()
		if v := st.View(false); len(v.Items) != 1 || v.Items[0].Event != "merged" {
			t.Fatalf("merged with checks view = %+v", v)
		}
	})

	t.Run("close", func(t *testing.T) {
		it := followedIssue()
		it.Title = "Bug report"
		c := newFollowedClock(t, it)
		it.Ended = &FollowedEvent{
			ID: "E_close", What: "Closed", Detail: "completed", Who: "ann",
			URL: "https://github.com/o/r/issues/1", At: followedStart.Add(6 * time.Minute),
		}
		wantFollowed(t, c.items(it), "Closed by ann (completed)")
		wantFollowed(t, c.items(it))
		st, _ := c.store.ReadFollowed()
		if v := st.View(false); len(v.Items) != 1 || v.Items[0].Event != "closed" {
			t.Fatalf("closed view = %+v", v)
		}
	})

	t.Run("cut-off counts shown", func(t *testing.T) {
		it := followedIssue()
		it.Title = "Long thread"
		it.RepliesCut = true
		c := newFollowedClock(t, it)
		c.read(FollowedRead{
			Items:       []FollowedItem{it},
			OpenTotal:   62,
			OpenCut:     12,
			ClosedTotal: 55,
			ClosedCut:   5,
			OpenCutAt:   followedStart.Add(-time.Hour),
			ClosedCutAt: followedStart.Add(-time.Hour),
		})
		st, _ := c.store.ReadFollowed()
		v := st.View(false)
		joined := strings.Join(v.CutNotes, "\n")
		for _, want := range []string{"12 older open items not read", "5 older closed items not read", "1 item had older replies or reviews not read"} {
			if !strings.Contains(joined, want) {
				t.Errorf("cut notes = %q, want %q", joined, want)
			}
		}
		if !v.Items[0].HistoryCut {
			t.Errorf("item HistoryCut = false, want true")
		}
	})

	t.Run("failed read says not read never no news", func(t *testing.T) {
		c := newFollowedClock(t, followedIssue())
		c.read(FollowedRead{Err: "gh api graphql failed (exit 1)"})
		st, _ := c.store.ReadFollowed()
		v := st.View(false)
		if !strings.Contains(v.ReadError, "not read") || strings.Contains(strings.ToLower(v.ReadError), "no news") {
			t.Fatalf("ReadError = %q; want 'not read' and never 'no news'", v.ReadError)
		}
	})

	t.Run("private opt-out drops private rows", func(t *testing.T) {
		priv := followedIssue()
		priv.ID, priv.Repo, priv.Title, priv.Private = "I_priv", "org/secret", "Secret issue", true
		c := newFollowedClock(t)
		c.read(FollowedRead{IncludePrivate: true, Items: []FollowedItem{priv}})
		st, _ := c.store.ReadFollowed()
		if len(st.View(true).Items) != 1 || !st.View(true).Items[0].Private {
			t.Fatalf("private opt-in view = %+v", st.View(true))
		}
		// Opting out hides private rows immediately on View(false), even before the next poll.
		if len(st.View(false).Items) != 0 {
			t.Fatalf("immediate private opt-out kept private row: %+v", st.View(false))
		}
		c.read(FollowedRead{IncludePrivate: false})
		st, _ = c.store.ReadFollowed()
		if len(st.View(true).Items) != 0 {
			t.Fatalf("private opt-out poll kept private row in state: %+v", st.View(true))
		}
	})
}
