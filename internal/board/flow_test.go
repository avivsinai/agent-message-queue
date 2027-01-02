package board

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

// Every current card of a published snapshot lands in one Flow stage. A PR
// that a bead claims as the same work rides on the bead's card; other PRs
// are their own cards, and a review request flags its card Needs you.
func TestFlowStagesFromSnapshot(t *testing.T) {
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	s := Snapshot{Tasks: map[string]Task{}, Facts: map[string]AliasFact{}, Messages: map[string]Message{}}
	bead := func(task, id string, state State, since time.Time, relations ...Relation) {
		ref, _ := Bead(id)
		alias := "beads:/work/.beads:" + id
		fact := Item{Source: "beads", Namespace: "/work/.beads", Ref: ref, Title: id, State: state, Structural: true,
			Owner: Owner{Kind: OwnerAgent, Handle: "worker"}, Relations: relations, Reason: Reason{Field: "status", Since: since}}
		if state == StateOpenUnowned {
			fact.Owner = Owner{Kind: OwnerNone}
		}
		if state == StateDone {
			fact.Evidence = []Evidence{{Field: "closed_at", At: since}}
		}
		if id == "demo-2" {
			fact.Evidence = []Evidence{{Field: "open_blocker", Value: "demo-3"}}
		}
		if id == "demo-7" {
			// The tracker recorded when this task was started.
			fact.Evidence = []Evidence{{Field: "started_at", At: since}}
		}
		if id == "demo-8" {
			// Started, and marked as the owner's to do.
			fact.Owner, fact.Evidence = Owner{Kind: OwnerHuman, Display: "you"}, []Evidence{{Field: "status", Value: "in_progress"}}
		}
		s.Tasks[task] = Task{ID: task, Title: id, Authority: alias, Aliases: []string{alias}}
		s.Facts[alias] = AliasFact{Alias: alias, Fact: fact, ObservedAt: now}
	}
	pr := func(n int, state State, evidence ...Evidence) Item {
		ref, _ := GitHubRepoRef("acme/app", n)
		return Item{Ref: ref, Title: "PR", State: state, Structural: true, Owner: Owner{Kind: OwnerAgent, Handle: "worker"},
			Evidence: append([]Evidence{{Field: "type", Value: ForgePullRequest}, {Field: "checks", Value: "FAILURE"}}, evidence...)}
	}
	linked := pr(10, StateActive)
	draft := pr(11, StateActive, Evidence{Field: "isDraft", Value: "true"})
	review := pr(12, StateNeedsHuman)
	review.WaitsOn = []Owner{{Kind: OwnerHuman, Display: "owner"}}
	// One task with two open pull requests: the draft is first in reference
	// order, and the one that is not a draft decides the stage.
	// The draft is also the older one: the card shows the open age of the
	// pull request that it names.
	second := pr(2, StateActive, Evidence{Field: "isDraft", Value: "true"}, Evidence{Field: "createdAt", At: now.Add(-5 * 24 * time.Hour)})
	deciding := pr(20, StateActive, Evidence{Field: "reviewDecision", Value: "CHANGES_REQUESTED"}, Evidence{Field: "createdAt", At: now.Add(-3 * 24 * time.Hour)})

	bead("task-progress", "demo-1", StateActive, now.Add(-time.Hour), Relation{Kind: RelationSameWork, To: linked.Ref, Basis: "external_ref"})
	bead("task-blocked", "demo-2", StateBlocked, now.Add(-time.Hour))
	bead("task-queued", "demo-3", StateQueued, now.Add(-time.Hour))
	bead("task-unowned", "demo-4", StateOpenUnowned, now.Add(-time.Hour))
	bead("task-recent", "demo-5", StateDone, now.Add(-48*time.Hour))
	bead("task-old", "demo-6", StateDone, now.Add(-30*24*time.Hour))
	bead("task-started", "demo-7", StateActive, now.Add(-2*time.Hour))
	bead("task-yours", "demo-8", StateNeedsHuman, now.Add(-time.Hour))
	bead("task-decision", "demo-9", StateNeedsHuman, now.Add(-time.Hour))
	bead("task-pulls", "demo-10", StateActive, now.Add(-time.Hour),
		Relation{Kind: RelationSameWork, To: second.Ref, Basis: "external_ref"}, Relation{Kind: RelationSameWork, To: deciding.Ref, Basis: "external_ref"})
	s.Input.Results = []NamedResult{{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: []Item{linked, draft, review, second, deciding}}}}

	m := s.Project(DefaultConfig(), now, "test")
	stages := map[string]Stage{}
	for _, v := range m.Flow {
		for _, id := range v.CardIDs {
			stages[id] = v.ID
		}
	}
	want := map[string]Stage{
		"task-progress": StageInReview, "task-blocked": StageBlocked, "task-queued": StageReady,
		"task-unowned": StageBacklog, "task-recent": StageShipped,
		draft.Ref.String(): StageInProgress, review.Ref.String(): StageInReview,
		// A card that waits for the owner is never in the backlog: started
		// work stays In progress, and work that is not started is Ready.
		"task-started": StageInProgress, "task-yours": StageInProgress, "task-decision": StageReady,
		"task-pulls": StageInReview,
	}
	if len(stages) != len(want) {
		t.Errorf("Flow holds %v, want %v", stages, want)
	}
	for id, stage := range want {
		if stages[id] != stage {
			t.Errorf("%s is in %q, want %q", id, stages[id], stage)
		}
	}
	cards := m.FlowCards()
	progress := cards["task-progress"]
	if len(progress.Items) != 2 || progress.Items[1].Ref != linked.Ref || progress.CI != CIRed {
		t.Errorf("the same-work PR did not ride on its bead card: items=%v ci=%q", progress.Items, progress.CI)
	}
	// A review of a task's pull request that is requested from the owner: the
	// flag, the column and the Inbox say the same, and the row names the pull
	// request.
	asked := linked
	asked.State, asked.WaitsOn, asked.Reason = StateNeedsHuman, []Owner{{Kind: OwnerHuman, Display: "owner"}}, Reason{Text: "your review requested"}
	s.Input.Results = []NamedResult{{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: []Item{asked}}}}
	waits := s.Project(DefaultConfig(), now, "test")
	var rows []string
	for _, it := range waits.Inbox.Items {
		if it.ID == "task-progress" {
			rows = append(rows, it.Title)
		}
	}
	if card := waits.FlowCards()["task-progress"]; len(card.Flags) != 1 || card.Column != ColumnWaiting || card.Reason.Text != "your review requested" || len(rows) != 1 || rows[0] != "Review #10: PR" {
		t.Errorf("the task with a review for the owner has flags %v, column %q, reason %q and Inbox rows %q", card.Flags, card.Column, card.Reason.Text, rows)
	}
	if flags := cards[review.Ref.String()].Flags; len(flags) != 1 || flags[0] != FlagNeedsYou {
		t.Errorf("the review-requested PR has flags %v, want Needs you", flags)
	}
	// The Work page shows each of these cards once, in the column of its
	// stage, with its agent, the agent's state and its time in the stage.
	// The tracker was not read in this pass, so its cards are older.
	m.Stations = []Station{{Handle: "worker", State: StationWorking}}
	unread := SourceView{Name: "beads", Status: StatusDegraded, ReadFailed: true, ObservedAt: now}
	m.Sources = append(m.Sources, unread)
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	html := withoutEmbeddedAssets(out.String())
	// The Board tab holds each card once; the Done tab lists the shipped ones again.
	board, _, _ := strings.Cut(html, `<section id="work-done"`)
	if n := strings.Count(board, `class="work-card"`) + strings.Count(board, `class="work-ship"`) + strings.Count(board, `class="work-brow"`); n != len(want) {
		t.Errorf("the Work board shows %d cards, want %d", n, len(want))
	}
	for _, text := range []string{
		`<b>8 cards are in work.</b> 1 more is blocked. 3 of these cards wait for you.`,
		`Blocked<span class="work-count">1</span>`, `<p class="work-cause"><b>Waits for a card:</b> <a href="#work-card-task-queued">demo-3</a>, ready.</p>`, `Backlog: 1 card</summary>`,
		`<p class="work-unread">The board could not read Beads: some cards may be missing, and the Beads cards here may be from an earlier read.</p>`,
	} {
		if !strings.Contains(html, text) {
			t.Errorf("the Work page does not say %q", text)
		}
	}
	ready := sourceBlock(t, html, `<section id="work-ready"`, `</ol>`)
	for _, text := range []string{`<h3>demo-3</h3>`, `<a class="work-agent-link" href="#team-list-`, `>worker</a></b> · <span>running</span>`, `<h3>demo-9</h3>`, `<p class="work-you">Waits for you</p>`, `<a class="work-card-action" href="#inbox">Answer in Inbox</a>`} {
		if !strings.Contains(ready, text) {
			t.Errorf("the Ready column does not show %q:\n%s", text, ready)
		}
	}
	// A task that is not started holds its last edit and no time of entry
	// into Ready: the column prints no time for it.
	if strings.Contains(ready, `class="work-time"`) {
		t.Errorf("the Ready column shows a time that the tracker does not record:\n%s", ready)
	}
	progress2 := sourceBlock(t, html, `<section id="work-in_progress"`, `</section>`)
	for _, text := range []string{`<h3>demo-7</h3>`, `<p class="work-time">In progress 2 h</p>`, `<h3>demo-8</h3>`, `<p class="work-you">Waits for you</p>`, `<a class="work-card-action" href="#inbox">Answer in Inbox</a>`} {
		if !strings.Contains(progress2, text) {
			t.Errorf("the In progress column does not show %q:\n%s", text, progress2)
		}
	}
	review2 := sourceBlock(t, html, `<section id="work-in_review"`, `</section>`)
	for _, text := range []string{`<p class="work-ref">PR #20 and 1 more</p>`, `<p class="work-time">PR open 3 d</p>`, `<p>Changes requested · CI red</p><p>PR #2: CI red</p>`, `<p class="work-you">Waits for you</p>`, `<a class="work-card-action" href="#inbox">Answer in Inbox</a>`} {
		if !strings.Contains(review2, text) {
			t.Errorf("the In review column does not show %q:\n%s", text, review2)
		}
	}
	// The text view prints the same times: none for the task that is not
	// started, and the time since the recorded start.
	var text strings.Builder
	if err := WriteViewText(&text, m, "flow"); err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"    demo-3 · worker\n", "    demo-7 · worker · 2 h\n"} {
		if !strings.Contains(text.String(), line) {
			t.Errorf("the flow text view does not print %q:\n%s", line, text.String())
		}
	}
	// A review found that the Blocked heading and its chip counted only the
	// listed cards when the lead counted the cards left out too.
	cut := m
	cut.Flow = slices.Clone(m.Flow)
	for i, stage := range cut.Flow {
		if stage.ID == StageBlocked || stage.ID == StageBacklog {
			cut.Flow[i].Omitted = 2
		}
	}
	out.Reset()
	if err := WriteHTML(&out, cut, ""); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{
		`3 more are blocked.`, `href="#work-blocked">Blocked 3</a>`, `Blocked<span class="work-count">3</span>`,
		`<p class="work-foot">2 more cards are not on this page.</p>`, `Backlog: 3 cards</summary>`,
	} {
		if !strings.Contains(withoutEmbeddedAssets(out.String()), text) {
			t.Errorf("the Work page with cards left out does not say %q", text)
		}
	}
	// With no card the page says that the board has no card only when it
	// read every card source. A forge read that is complete but for the merged
	// pull requests older than its floor misses no open card; a cut list of
	// open pull requests and a failed read of a task list do.
	for _, row := range []struct {
		name   string
		source SourceView
		unread string
	}{
		{name: "unread tracker", source: unread, unread: "could not read Beads"},
		{name: "old merges not read", source: SourceView{Name: "github", Status: StatusOK, ObservedAt: now, Partial: true,
			Coverage: Coverage{Window: "merged PRs and closed issues since 2026-01-01T00:00:00Z"}}},
		{name: "open pull requests cut", source: SourceView{Name: "github", Status: StatusOK, ObservedAt: now, Partial: true,
			Coverage: Coverage{Truncated: 59}}, unread: "read part of GitHub"},
		{name: "task list not read", source: SourceView{Name: "codex-goals", Status: StatusDegraded, ReadFailed: true, ObservedAt: now}, unread: "could not read Codex goals"},
		// A review found "No cards yet." beside a provider or a task list
		// that the board did not read in full.
		{name: "provider not read", source: SourceView{Name: "ext:tickets", Status: StatusDegraded, ReadFailed: true, ObservedAt: now}, unread: "could not read Tickets"},
		{name: "task list read in part", source: SourceView{Name: "claude-tasks", Status: StatusDegraded, ObservedAt: now}, unread: "read part of Claude tasks"},
	} {
		out.Reset()
		if err := WriteHTML(&out, Model{GeneratedAt: now, Sources: []SourceView{row.source}}, ""); err != nil {
			t.Fatal(err)
		}
		empty := sourceBlock(t, withoutEmbeddedAssets(out.String()), `<section class="view view-work"`, `</section>`)
		want := `<b>No cards yet.</b>`
		if row.unread != "" {
			want = `<b>The board could not read every source.</b>`
		}
		if !strings.Contains(empty, want) || strings.Contains(empty, `class="work-unread"`) != (row.unread != "") ||
			row.unread != "" && !strings.Contains(empty, `The board `+row.unread+`: some cards may be missing.`) ||
			row.unread == "" && !strings.Contains(empty, `No card comes from GitHub, read `) {
			t.Errorf("%s: an empty Work page does not say %q with the cause %q: %s", row.name, want, row.unread, empty)
		}
	}
}

// A project with no cards says which source gives none, lists the agents
// that work without a card, and says what puts a card in each column.
func TestWorkPageWithNoCardsSaysWhy(t *testing.T) {
	now := requestNow
	todo := requestMessage("todo-work", format.KindTodo, "p2p/lead__builder", "lead", []string{"builder"}, "s1", now.Add(-2*time.Hour))
	todo.Subject = "Retry a failed refund"
	// A review found a request with a reply deadline twice in the list: the
	// published page names it by its public key and by its raw key.
	todo.ReplyBy = now.Add(time.Hour).Format(time.RFC3339Nano)
	s := messageWorkSnapshot(now, todo)
	s.Input.Results = append(s.Input.Results,
		NamedResult{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: now.Add(-4 * time.Minute)}},
		NamedResult{Name: "github", Result: Result{Status: StatusDisabled, ObservedAt: now}})
	// The store keeps no message as a task, so the request reaches the page
	// as open work of its agent, not as a card.
	m := s.Project(DefaultConfig(), now, "test")
	publicMessageReferences(&m)
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	page := withoutEmbeddedAssets(out.String())
	for _, text := range []string{
		`<b>No cards yet.</b> 1 agent has work that is not on a card.`,
		`The board makes a card from a tracker task or a pull request. No card comes from Beads, read 4 min ago. No card comes from GitHub: turned off in the board settings. <a href="#health">See the sources in Health</a>`,
		`Work without a card<span class="work-count">1</span>`,
		`<b>builder</b>`, `“Retry a failed refund”, a task from lead`, `asked 2 h ago`,
		`A task for it in Beads puts it in a column.`,
		`Ready<span class="work-count">0</span></h2>`, `A task that has an agent and has not started.`,
		`A task that was finished in the last 7 days.`,
	} {
		if !strings.Contains(page, text) {
			t.Errorf("the empty Work page does not say %q", text)
		}
	}
	if n := strings.Count(sourceBlock(t, page, `id="work-nocard"`, `</section>`), "Retry a failed refund"); n != 1 {
		t.Errorf("the request with a reply deadline is listed %d times, want 1", n)
	}
	// A review found "No cards yet." and "No card comes from Beads" on a
	// project whose only cards were finished before the Shipped window.
	ref, _ := Bead("demo-old")
	closed := now.Add(-30 * 24 * time.Hour)
	alias := "beads:/work/.beads:demo-old"
	s.Tasks["task-old"] = Task{ID: "task-old", Title: "demo-old", Authority: alias, Aliases: []string{alias}}
	s.Facts[alias] = AliasFact{Alias: alias, ObservedAt: now, Fact: Item{Source: "beads", Namespace: "/work/.beads", Ref: ref, Title: "demo-old", State: StateDone, Structural: true,
		Owner: Owner{Kind: OwnerAgent, Handle: "worker"}, Reason: Reason{Field: "status", Since: closed}, Evidence: []Evidence{{Field: "closed_at", At: closed}}}}
	out.Reset()
	if err := WriteHTML(&out, s.Project(DefaultConfig(), now, "test"), ""); err != nil {
		t.Fatal(err)
	}
	if page = withoutEmbeddedAssets(out.String()); !strings.Contains(page, `<b>No card is in work.</b>`) || strings.Contains(page, `No card comes from Beads`) {
		t.Errorf("the Work page of a project with only old finished cards says that it has no card: %s", sourceBlock(t, page, `<section class="view view-work"`, `<div class="tabs"`))
	}
}

// The Done tab lists every card shipped in the window, newest first: the
// cards the Shipped stage lists and the older ones it leaves out.
func TestWorkDoneTabListsEveryShippedCard(t *testing.T) {
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	s := Snapshot{Tasks: map[string]Task{}, Facts: map[string]AliasFact{}, Messages: map[string]Message{}}
	const shipped = shippedShown
	var want []string
	for i := range shipped {
		id := "done-" + string(rune('a'+i))
		ref, _ := Bead(id)
		closed := now.Add(-time.Duration(i+1) * time.Hour)
		alias := "beads:/work/.beads:" + id
		s.Tasks[id] = Task{ID: id, Title: id, Authority: alias, Aliases: []string{alias}}
		s.Facts[alias] = AliasFact{Alias: alias, ObservedAt: now, Fact: Item{Source: "beads", Namespace: "/work/.beads", Ref: ref, Title: id, State: StateDone, Structural: true,
			Owner: Owner{Kind: OwnerAgent, Handle: "worker"}, Reason: Reason{Field: "status", Since: closed}, Evidence: []Evidence{{Field: "closed_at", At: closed}}}}
		want = append(want, "<h3>"+id+"</h3>")
	}
	// A review found "No card comes from ..." for a source whose cards are
	// only among the older ones that Done lists: the two oldest shipped
	// cards are merged pull requests.
	var merged []Item
	for i := range 2 {
		ref, _ := GitHubRepoRef("acme/app", 40+i)
		title := "pull-" + string(rune('a'+i))
		at := now.Add(-time.Duration(shipped+i+1) * time.Hour)
		merged = append(merged, Item{Ref: ref, Title: title, State: StateDone, Structural: true, Owner: Owner{Kind: OwnerAgent, Handle: "worker"},
			Reason: Reason{Field: "mergedAt", Since: at}, Evidence: []Evidence{{Field: "type", Value: ForgePullRequest}, {Field: "mergedAt", At: at}}})
		want = append(want, "<h3>"+title+"</h3>")
	}
	// The forge read reached back two days of the seven: both lists end
	// with the time from which the merged pull requests are read.
	floor := now.Add(-48 * time.Hour)
	s.Input.Results = []NamedResult{{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: merged, Coverage: Coverage{Window: forgeShippedWindow + floor.Format(time.RFC3339)}}}}
	var out strings.Builder
	if err := WriteHTML(&out, s.Project(DefaultConfig(), now, "test"), ""); err != nil {
		t.Fatal(err)
	}
	page := withoutEmbeddedAssets(out.String())
	if strings.Contains(page, `No card comes from GitHub`) {
		t.Errorf("the Work page says that no card comes from GitHub, and Done lists two of its cards")
	}
	for _, text := range []string{`<a href="#work-done" data-tab="work-done">Done<span class="tab-count">14</span></a>`, `<a href="#work-done">All 14 in Done</a>`, `Shipped in the last 7 days, newest first.`} {
		if !strings.Contains(page, text) {
			t.Errorf("the Work page does not show %q", text)
		}
	}
	if line := `<p class="work-foot">Shows merged pull requests since ` + pageTime(floor) + `; older ones are not read.</p>`; strings.Count(page, line) != 2 {
		t.Errorf("the Shipped column and the Done list do not each end with %q", line)
	}
	_, done, ok := strings.Cut(page, `<section id="work-done"`)
	if !ok {
		t.Fatal("the Work page has no Done part")
	}
	done, _, _ = strings.Cut(done, "</section>")
	at := 0
	for _, row := range want {
		i := strings.Index(done[at:], row)
		if i < 0 {
			t.Fatalf("Done does not list %s after the newer cards:\n%s", row, done)
		}
		at += i
	}
}

// Live board 2026-11-02: PR #1329 (checks red, In review) showed "age unknown"
// because its reason has no recorded time. Its open age comes from createdAt;
// the time in stage stays unknown.
func TestFlowInReviewPRShowsOpenAgeNotStageAge(t *testing.T) {
	ref, _ := GitHubRepoRef("acme/app", 1329)
	created := time.Date(2026, 10, 31, 9, 0, 0, 0, time.UTC)
	pr := Item{Ref: ref, State: StateActive, Reason: Reason{Field: "reviewDecision", Text: "checks failing"}, Evidence: []Evidence{
		{Field: "type", Value: ForgePullRequest}, {Field: "createdAt", At: created}}}
	stage, since, _, ok := flowStage(pr, []Item{pr}, created.Add(-time.Hour))
	if !ok || stage != StageInReview || !since.IsZero() || !openedAt([]Item{pr}).Equal(created) {
		t.Fatalf("stage=%s since=%v opened=%v ok=%v, want In review, unknown stage time, opened at createdAt", stage, since, openedAt([]Item{pr}), ok)
	}
	// The Work card names that age as the open age of the pull request.
	card := newWorkCard(Card{Title: "Refund page", Stage: stage, StageSince: since, OpenedAt: created, Items: []Item{pr}}, nil, created.Add(3*time.Hour))
	if card.Time != "PR open 3 h" || card.Ref != "PR #1329" {
		t.Errorf("Work card time = %q, reference = %q, want the open age of PR #1329", card.Time, card.Ref)
	}
	// A plain open pull request has its creation as its since. Creation is
	// not the entry into review: the pull request can have been a draft for
	// most of that time, so both faces print the open age, not a stage time.
	pr.Reason = Reason{Text: "open PR", Since: created}
	stage, since, entered, _ := flowStage(pr, []Item{pr}, created.Add(-time.Hour))
	plain := Card{Title: "Refund page", Stage: stage, StageSince: since, StageEntered: stageEntered(since, entered), OpenedAt: created, Items: []Item{pr}}
	if got := newWorkCard(plain, nil, created.Add(3*time.Hour)).Time; got != "PR open 3 h" {
		t.Errorf("Work card time of a plain open pull request = %q, want its open age", got)
	}
	if line := flowCardLine(plain, created.Add(3*time.Hour), false); !strings.Contains(line, " · open 3 h") {
		t.Errorf("flow text line of a plain open pull request = %q, want its open age", line)
	}
}

// Seen in 0.329.0 on real cards: a headline was a label, a reference, the
// start of a list or the release tool's greeting, began with a small letter
// or had raw backticks.
func TestFlowCardHeadlineSpeaksAboutTheCard(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	rows := []struct{ kind, title, summary, headline string }{
		{ForgeIssue, "Close teams", "Agent.", "Close teams"},
		{ForgeIssue, "Refund page", "User outcome.", "Refund page"},
		{ForgeIssue, "feat(board): add the inbox link", "Part 1 of 2 for #3174.", "Add the inbox link"},
		{ForgeIssue, "Relay limits", "Refs #3180 (Track B).", "Relay limits"},
		{ForgeIssue, "Harden the relay", "Addresses #3194 (items 1 and 2) to harden the relay:", "Harden the relay"},
		{ForgeIssue, "One-way answers", "The owner gives a one-way answer (merge and release, delete…", "One-way answers"},
		{ForgeIssue, "List rows", "the `demo list` command shows each row.", "The demo list command shows each row."},
		{ForgePullRequest, "chore(release): v1.2.0", ":robot: I have created a release beep boop ---", "Release v1.2.0"},
		{ForgePullRequest, "fix(relay): close idle links", "On a busy host a link stays open.", "Close idle links"},
	}
	var items []Item
	for i, row := range rows {
		ref, _ := GitHubRepoRef("acme/app", i+1)
		items = append(items, Item{Ref: ref, Title: row.title, State: StateActive, Structural: true, Owner: Owner{Kind: OwnerContributor},
			Evidence: []Evidence{{Field: "type", Value: row.kind}, {Field: FieldSummary, Text: row.summary}}})
	}
	m := Snapshot{Input: Input{Results: []NamedResult{{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: items}}}}}.Project(DefaultConfig(), now, "test")
	var html, text strings.Builder
	if err := WriteHTML(&html, m, ""); err != nil {
		t.Fatal(err)
	}
	if err := WriteViewText(&text, m, "flow"); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if !strings.Contains(html.String(), "<h3>"+row.headline+"</h3>") {
			t.Errorf("the Work card of %q does not have the headline %q", row.title, row.headline)
		}
		if row.headline != row.summary && strings.Contains(text.String(), "      "+row.summary+"\n") != (row.title == "fix(relay): close idle links") {
			t.Errorf("the flow text view of %q has the wrong sentence:\n%s", row.title, text.String())
		}
	}
	if !strings.Contains(text.String(), "      The demo list command shows each row.\n") {
		t.Errorf("the flow text view does not print the sentence:\n%s", text.String())
	}
}
