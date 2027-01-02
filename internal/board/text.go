package board

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/term"
	"golang.org/x/text/width"
)

// itemUnconfirmedNote is an unconfirmed prompt item's meta note: the
// marker's age is not proof the prompt closed, and the item says so
// wherever its age shows.
func itemUnconfirmedNote(it OwnerItem) string {
	if it.Kind == "prompt" && !it.Blocking {
		return " · not confirmed"
	}
	return ""
}

// unreadLine is the age-plus-split form of a seat's unread count, used
// by the text view and the page alike:
//   - eligible > 0, passive = 0: "2 unread messages, oldest 5 min"
//   - eligible > 0, passive > 0: "2 unread messages, oldest 5 min (3 passive)"
//   - eligible = 0, passive > 0: "3 passive" (no "0 unread", no age: the
//     age of passive mail is not evidence about anyone acting on it)
func unreadLine(eligible int, oldestEligible time.Duration, passive int) string {
	switch {
	case eligible > 0 && passive == 0:
		return pluralize(eligible, "unread message") + ", oldest " + age(oldestEligible)
	case eligible > 0 && passive > 0:
		return pluralize(eligible, "unread message") + ", oldest " + age(oldestEligible) + " (" + strconv.Itoa(passive) + " passive)"
	case passive > 0:
		return strconv.Itoa(passive) + " passive"
	}
	return "no unread"
}

func kindWord(kind string, ruling bool) string {
	if ruling {
		return "ruling"
	}
	return strings.ReplaceAll(kind, "_", " ")
}

// SessionLabel names a session group for display. An empty session (the
// base queue) reads "base root"; a named session is returned as-is.
// Text and HTML renderers use this for any user-facing session label.
func SessionLabel(name string) string {
	if name == "" {
		return "base root"
	}
	return name
}

// sessionLabel is the package-local alias.
func sessionLabel(name string) string { return SessionLabel(name) }

// floorSessionAnchor is the floor group heading's id suffix for one
// session. A valid session name is used as-is. The unnamed base root uses
// "-base" so the id is `floor--base`: a session name never starts with
// '-', so no session can collide with it, and the id is a valid fragment
// target.
func floorSessionAnchor(name string) string {
	if name == "" {
		return "-base"
	}
	return name
}

// deadlineSuffix includes its separator so an untimed agent request adds no
// text. The time reads in the viewer's local clock at minutes precision and
// the words name the distance once, the same words the page prints: a future
// due says "(in 11m)", a past due "(overdue 20m)".
func deadlineSuffix(kind string, human bool, due time.Time, now time.Time) string {
	takesDefault := human && kind == "ruling"
	if due.IsZero() {
		if takesDefault {
			return " · no default"
		}
		return ""
	}
	suffix := " · " + deadlineLabel(takesDefault) + " " + clockWords(due)
	if !now.IsZero() {
		suffix += " (" + deadlineDistance(due, now) + ")"
	}
	return suffix
}

func deadlineLabel(takesDefault bool) string {
	if takesDefault {
		return "default at"
	}
	return "reply by"
}

func deadlineDistance(due, now time.Time) string {
	if due.Before(now) {
		return "overdue " + age(now.Sub(due))
	}
	return "in " + age(due.Sub(now))
}

// clockWords is the one server-side formatter for a deadline clock on the
// page: the header's snapshot-time format, so a page opened on another
// machine reads the same zone word and cannot misread the due time.
func clockWords(t time.Time) string {
	return clockWordsIn(t, time.Local)
}

func clockWordsIn(t time.Time, zone *time.Location) string {
	return t.In(zone).Format("Jan 2, 15:04 MST")
}

func requestDeadlineAt(r Request, now time.Time) string {
	human := slices.Contains(r.Message.To, reservedHuman)
	return deadlineSuffix(kindWord(r.Message.Kind, r.Ruling), human, r.ReplyBy, now)
}

// writeInbox prints what waits on the owner, blocking first, each decision
// with its options and the command that answers it; then the owner's unread
// mail, one line per session, which is never an item. It shows at most
// viewLimit items; --json keeps every one.
func writeInbox(b *strings.Builder, inbox Inbox, now time.Time, detail bool) {
	b.WriteString("\n== Inbox ==  ")
	if n := len(inbox.Items); n == 0 {
		b.WriteString("nothing waits on you\n")
	} else {
		blocking := 0
		for _, it := range inbox.Items {
			if it.Blocking {
				blocking++
			}
		}
		fmt.Fprintf(b, "%d wait%s on you", n, map[bool]string{true: "s", false: ""}[n == 1])
		if blocking > 0 {
			fmt.Fprintf(b, " (%d blocking)", blocking)
		}
		b.WriteString("\n")
	}
	if inbox.ToolApprovalsUnavailable {
		fmt.Fprintf(b, "  %s\n", toolApprovalsUnavailableNotice())
	}
	if inbox.AwayUntil != nil {
		fmt.Fprintf(b, "  Away until %s\n", inbox.AwayUntil.Format(time.RFC3339))
	}
	shown := inbox.Items[:min(len(inbox.Items), viewLimit)]
	for _, it := range shown {
		var facts []string
		if detail {
			title := cleanTitle(it.Title)
			if it.Door != "" {
				title = "[One-way door] " + title
			}
			if it.Blocking {
				title = "[blocking] " + title
			}
			facts = append(facts, title)
		}
		switch {
		case it.Bead != "":
			facts = append(facts, "bead "+clean(it.Bead))
		case it.Kind == "task":
			facts = append(facts, "task "+clean(it.ID))
		case it.From != "":
			facts = append(facts, "from "+clean(it.From))
		}
		if !detail {
			if it.Door != "" {
				facts = append(facts, "[One-way door]")
			}
			if it.Blocking {
				facts = append(facts, "[blocking]")
			}
		}
		if !it.Since.IsZero() {
			facts = append(facts, age(now.Sub(it.Since))+itemUnconfirmedNote(it))
		}
		if detail {
			if effort := triageEffortWords(it.Effort); effort != "" {
				facts = append(facts, effort)
			}
		}
		line := strings.Join(facts, " · ")
		if it.ReplyBy != nil {
			line += deadlineSuffix(kindWord(it.Kind, it.ruling), true, *it.ReplyBy, now)
		}
		if !detail {
			title := clean(it.Title)
			if line != "" {
				title = line + " · " + title
			}
			fmt.Fprintf(b, "  %s\n", title)
			if it.teamRequest != nil && it.teamRequest.TeamRequest.TrustRequired {
				fmt.Fprintf(b, "    %s\n", teamRequestTrustLine(*it.teamRequest.TeamRequest))
			}
			continue
		}
		fmt.Fprintf(b, "  %s\n", line)
		if it.teamRequest != nil && it.teamRequest.TeamRequest.TrustRequired {
			fmt.Fprintf(b, "    %s\n", teamRequestTrustLine(*it.teamRequest.TeamRequest))
			for _, note := range teamRequestTrustNotes(*it.teamRequest.TeamRequest) {
				fmt.Fprintf(b, "    %s\n", note.Command)
			}
		}
		if it.LookFor != "" {
			fmt.Fprintf(b, "    Look for: %s\n", clean(it.LookFor))
		}
		for _, link := range it.Links {
			fmt.Fprintf(b, "    %s (%s): %s\n", clean(link.Label), clean(link.Host()), clean(link.URL))
		}
		answers := map[string]Action{}
		for _, a := range it.Answer {
			answers[a.Label] = a
		}
		for i, o := range it.Options {
			text := optionLetter(i) + ") " + clean(o.Label)
			if o.Label == it.Recommended {
				text += " (recommended)"
			}
			if o.Summary != "" {
				text += ": " + clean(o.Summary)
			}
			fmt.Fprintf(b, "    %s\n", text)
			if o.Label == it.Recommended && it.Why != "" {
				fmt.Fprintf(b, "    Why recommended: %s\n", clean(it.Why))
			}
		}
		if it.IfLater != "" {
			fmt.Fprintf(b, "    if later: %s\n", clean(it.IfLater))
		}
		answered := false
		for i, o := range it.Options {
			if it.Recommended != "" && o.Label != it.Recommended {
				continue
			}
			if a, ok := answers["answer "+o.Label]; ok {
				fmt.Fprintf(b, "    answer %s: %s\n", optionLetter(i), a.commandWithHint())
				answered = true
			}
		}
		if !answered && len(it.Options) == 0 && len(it.Answer) > 0 {
			fmt.Fprintf(b, "    answer: %s\n", it.Answer[0].commandWithHint())
			answered = true
		}
		if it.NoAnswer != "" {
			fmt.Fprintf(b, "    %s\n", clean(it.NoAnswer))
		}
		if !answered && it.Read != nil {
			fmt.Fprintf(b, "    read: %s\n", it.Read.commandWithHint())
		}
	}
	writeOmitted(b, len(inbox.Items)-len(shown), "item")
	if len(inbox.Answered) > 0 && !detail {
		fmt.Fprintf(b, "  Answered · %d in the last 12h\n", len(inbox.Answered))
	}
	if len(inbox.Answered) > 0 && detail {
		fmt.Fprintf(b, "\nAnswered · last 12h\n")
		for _, it := range inbox.Answered {
			if it.settledInChat {
				fmt.Fprintf(b, "  %s · settled in chat %s\n", cleanTitle(it.Title), it.AnsweredAt.Format(time.RFC3339))
			} else {
				fmt.Fprintf(b, "  %s · answered %s: %s\n", cleanTitle(it.Title), it.AnsweredAt.Format(time.RFC3339), clean(it.Answer))
				if !it.journalOnly {
					if it.ReadBy != "" {
						fmt.Fprintf(b, "    read by %s at %s\n", clean(it.ReadBy), it.ReadAt.Format(time.RFC3339))
					} else {
						fmt.Fprintf(b, "    delivered, not read yet\n")
					}
				}
			}
			if it.Read != nil {
				fmt.Fprintf(b, "    read: %s\n", it.Read.commandWithHint())
			}
		}
	}
	awayDecided := make([]DecidedRecord, 0, len(inbox.Decided))
	regularDecided := make([]DecidedRecord, 0, len(inbox.Decided))
	for _, rec := range inbox.Decided {
		if rec.Away {
			awayDecided = append(awayDecided, rec)
		} else {
			regularDecided = append(regularDecided, rec)
		}
	}
	if len(awayDecided) > 0 {
		fmt.Fprintf(b, "  Decided while you were away · %d in the paused window\n", len(awayDecided))
		if detail {
			for _, rec := range awayDecided {
				fmt.Fprintf(b, "    %s · %s chose %q\n", cleanTitle(rec.Title), clean(rec.From), clean(rec.Decided))
			}
		}
	}
	if len(regularDecided) > 0 && !detail {
		fmt.Fprintf(b, "  Decided without you · %d in the last %s\n", len(regularDecided), decidedWindowFor(inbox))
	}
	if len(regularDecided) > 0 && detail {
		fmt.Fprintf(b, "\nDecided without you · last %s\n", decidedWindowFor(inbox))
		shownDecided := regularDecided[:min(len(regularDecided), decidedViewLimit)]
		for _, rec := range shownDecided {
			line := cleanTitle(rec.Title)
			if rec.From != "" {
				line = fmt.Sprintf("%s chose \"%s\"", clean(rec.From), clean(rec.Decided))
				if line2 := cleanTitle(rec.Title); line2 != "" {
					line = line2 + " · " + line
				}
			}
			if !rec.Since.IsZero() {
				line += " · " + age(now.Sub(rec.Since))
			}
			fmt.Fprintf(b, "  %s\n", line)
			if len(rec.NotTaken) > 0 {
				quoted := make([]string, len(rec.NotTaken))
				for i, o := range rec.NotTaken {
					quoted[i] = fmt.Sprintf("%q", clean(o))
				}
				fmt.Fprintf(b, "    Not chosen: %s.\n", strings.Join(quoted, ", "))
			}
			if rec.Undo != "" {
				fmt.Fprintf(b, "    To undo: %s\n", clean(rec.Undo))
			}
			if rec.TaskRef != "" {
				fmt.Fprintf(b, "    Task: %s\n", clean(rec.TaskRef))
			}
			if rec.Replied != "" {
				fmt.Fprintf(b, "    You replied%s: %s\n", repliedAge(rec.RepliedAge), clean(rec.Replied))
			}
			for _, a := range rec.Overrule {
				fmt.Fprintf(b, "    %s: %s\n", a.Label, a.commandWithHint())
			}
			if rec.Replied == "" && rec.NoOverrule != "" {
				fmt.Fprintf(b, "    no overrule command: %s\n", clean(rec.NoOverrule))
			}
			if rec.Read != nil {
				fmt.Fprintf(b, "    read: %s\n", rec.Read.commandWithHint())
			}
		}
		if n := len(regularDecided) - len(shownDecided); n > 0 {
			fmt.Fprintf(b, "  %d more: amq-board --json\n", n)
		}
	}
	if detail && len(regularDecided) > 0 && len(inbox.Mail) > 0 {
		fmt.Fprintln(b)
	}
	for _, mail := range inbox.Mail {
		fmt.Fprintf(b, "  mail: %s %d unread, oldest %s\n", clean(sessionLabel(mail.Session)), mail.Unread, age(seconds(mail.OldestAgeSeconds)))
		if detail && mail.Read != nil {
			fmt.Fprintf(b, "    read: %s\n", mail.Read.commandWithHint())
		}
	}
	if older := inbox.Older; older != nil {
		fmt.Fprintf(b, "\n  Open before the %s obligation window: %d · %d for you · %d for live agent seats · %d for off or dormant seats · %d for unknown seats\n", formatConfiguredDuration(older.Window), older.Total, len(older.Owner), older.Live, older.OffOrDormant, older.Unknown)
		fmt.Fprintln(b, "    Not current waiting items, Floor alerts, or owed mail. Off or dormant does not claim retirement; unknown means station evidence is missing or unreadable.")
		for _, it := range older.Owner {
			fmt.Fprintf(b, "    %s · from %s · %s\n", cleanTitle(it.Title), clean(it.From), age(now.Sub(it.Since)))
			for _, action := range it.Answer {
				fmt.Fprintf(b, "      %s: %s\n", action.Label, action.Command)
			}
			if it.Read != nil {
				fmt.Fprintf(b, "      read: %s\n", it.Read.Command)
			}
		}
		for _, agent := range older.Agents {
			state := strings.ReplaceAll(string(agent.State), "_", " ")
			fmt.Fprintf(b, "    %s: %d · %s\n", clean(participantLabel(agent.Participant)), agent.Count, state)
		}
	}
	if om := inbox.OldMail; om != nil {
		fmt.Fprintf(b, "  mail older than the obligation age: %d unread in %d sessions, oldest %s\n", om.Unread, om.Sessions, age(seconds(om.OldestAgeSeconds)))
	}
	if !detail {
		b.WriteString("  details: amq-board --view inbox\n")
	}
}

func optionLetter(i int) string { return string(rune('A' + i)) }

func writeHeader(b *strings.Builder, m Model, counts []string, overview bool, notice string) {
	// One stale predicate: the model computes Stale and the age once, and
	// every face prints from those two fields.
	if m.Stale {
		b.WriteString(StalenessText(m) + "\n")
	}

	project := projectLabel(m.Project, m.Dir)
	if health := HealthLine(m, m.GeneratedAt); health != "" {
		if overview {
			counts = append([]string{health}, counts...)
		} else {
			counts = append(counts, health)
		}
	}
	fmt.Fprintf(b, "%s · %d session%s · %s · generated %s\n", clean(project), len(m.Sessions), plural(len(m.Sessions)), strings.Join(counts, " · "), m.GeneratedAt.Format(time.RFC3339))
	if notice != "" {
		b.WriteString(notice + "\n")
	}
}

func writeSourceLine(b *strings.Builder, m Model) {
	var strip []string
	for _, s := range m.Sources {
		tok := s.Name + " " + string(s.Status)
		if statusAbsentTool(s) {
			tok = s.Name + " not present"
		}
		if s.Partial {
			tok += " (partial)"
		}
		if !s.ObservedAt.IsZero() {
			tok += " " + age(m.GeneratedAt.Sub(s.ObservedAt)) + " ago"
		}
		strip = append(strip, tok)
	}
	fmt.Fprintf(b, "sources: %s\n", strings.Join(strip, " · "))
}

func writeSources(b *strings.Builder, m Model) {
	writeSourceLine(b, m)
	for _, s := range m.Sources {
		switch {
		case statusAbsentTool(s):
			fmt.Fprintf(b, "  %s not present: %s\n", s.Name, sourceGap(s))
		case s.Status == StatusDegraded || s.Status == StatusUnavailable:
			fmt.Fprintf(b, "  %s %s: %s\n", s.Name, s.Status, sourceGap(s))
		case s.Partial && s.Coverage.Detail != "":
			fmt.Fprintf(b, "  %s not assessed: %s\n", s.Name, clean(s.Coverage.Detail))
		}
		if s.Coverage.Scope != "" {
			fmt.Fprintf(b, "  %s reads: %s\n", s.Name, clean(s.Coverage.Scope))
		}
	}
}

func rosterLiveness(m Model) map[[2]string]string {
	live := map[[2]string]string{}
	for _, rs := range m.Roster {
		for _, a := range append(append([]RosterAgent{}, rs.Agents...), rs.Quiet...) {
			live[[2]string{a.Session, a.Handle}] = a.Liveness
		}
	}
	return live
}

func writeNext(b *strings.Builder, m Model) {
	// The Next block stays in text: lead agents read the terminal face,
	// though the page no longer carries a Next view.
	if len(m.Next) > 0 {
		b.WriteString("\n== Next ==\n")
		byID := map[string]Card{}
		for _, card := range m.Forge {
			byID[card.ID] = card
		}
		for _, column := range m.Columns {
			for _, card := range column.Cards {
				byID[card.ID] = card
			}
		}
		for i, next := range m.Next {
			if i == 5 {
				break
			}
			title := byID[next.CardID].Title
			fmt.Fprintf(b, "  %s: %s\n", clean(next.Reason), cleanTitle(title))
			if cmd := nextCopyCommand(byID[next.CardID]); cmd != "" {
				fmt.Fprintf(b, "    copy command: %s\n", cmd)
			}
		}
	}
	if len(m.Unreleased) > 0 {
		b.WriteString("\n== Unreleased ==\n")
		for _, row := range m.Unreleased {
			fmt.Fprintf(b, "  %s: %s\n", clean(row.Repo), clean(row.description(m.GeneratedAt)))
		}
	}
}

func nextCopyCommand(card Card) string {
	if card.Column == ColumnUnclaimed {
		for _, a := range card.Actions {
			if a.Label == "claim bead" && a.IsContext() {
				return a.commandWithHint()
			}
		}
	}
	if len(card.Actions) > 0 {
		return card.Actions[0].commandWithHint()
	}
	return ""
}

// WriteText prints the owner's first look at the published board.
func WriteText(w io.Writer, m Model) error {
	return WriteTextWithNotice(w, m, "")
}

// WriteTextWithNotice keeps the first-look terminal policy intact while the
// reader adds a display-only publication warning. The model and selected
// views have no such warning.
func WriteTextWithNotice(w io.Writer, m Model, notice string) error {
	m = publicPathModel(m)
	columns := 0
	if file, ok := w.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
		columns, _, _ = term.GetSize(int(file.Fd()))
		if columns <= 0 {
			columns = 80
		}
	}
	return writeOverviewText(w, m, columns, notice)
}

func writeOverview(w io.Writer, m Model, columns int) error {
	return writeOverviewText(w, m, columns, "")
}

func writeOverviewText(w io.Writer, m Model, columns int, notice string) error {
	var b strings.Builder
	counts := []string{fmt.Sprintf("needs you %d", len(m.Inbox.Items))}
	for _, id := range []Stage{StageInProgress, StageInReview, StageBlocked, StageReady} {
		v := flowStageView(m.Flow, id)
		counts = append(counts, fmt.Sprintf("%s %d", strings.ToLower(id.Title()), len(v.CardIDs)+v.Omitted))
	}
	writeHeader(&b, m, counts, true, notice)
	writeInbox(&b, m.Inbox, m.GeneratedAt, false)
	writeFloor(&b, m, m.GeneratedAt, true)
	writeFlowOverview(&b, m)
	headline := fleetCostHeadline(m.Usage, m.GeneratedAt)
	if headline == "" {
		headline = noUsageNote(m.Usage)
	}
	fmt.Fprintln(&b, headline)
	var gaps []string
	for _, s := range m.Sources {
		status := string(s.Status)
		switch {
		case s.Status == StatusDisabled || statusAbsentTool(s):
			continue
		case s.ReadFailed:
			status = "read failed"
		case s.Status == StatusUnavailable || s.Status == StatusDegraded:
		case !s.ObservedAt.IsZero() && m.GeneratedAt.Sub(s.ObservedAt) > FreshnessWindow(m.Config):
			status = "stale"
		case s.Partial && (s.Coverage.Window == "" || s.Coverage.Skipped+s.Coverage.Unresolved+s.Coverage.Truncated > 0):
			status = "partial"
		default:
			continue
		}
		gaps = append(gaps, clean(s.Name)+" "+status)
	}
	if len(gaps) != 0 {
		fmt.Fprintln(&b, "sources:", strings.Join(gaps, " · "))
	}
	b.WriteString("more: --view flow|floor|cost|requests|sources|next · --task ID · --json\n")
	text := b.String()
	if columns > 0 {
		var clipped strings.Builder
		for line := range strings.Lines(text) {
			clipped.WriteString(clipOverviewLine(strings.TrimSuffix(line, "\n"), columns))
			clipped.WriteByte('\n')
		}
		text = clipped.String()
	}
	_, err := io.WriteString(w, text)
	return err
}

// clipOverviewLine leaves a cell for the ellipsis only when the row overflows.
func clipOverviewLine(line string, columns int) string {
	cells, cut := 0, 0
	for i, r := range line {
		if cells < columns {
			cut = i
		}
		switch {
		case r == '\uFE0F' || r == '\u20E3':
			// Conservatively allow for emoji presentation of a narrow base.
			cells++
		case unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r):
		default:
			switch width.LookupRune(r).Kind() {
			case width.EastAsianWide, width.EastAsianFullwidth:
				cells += 2
			default:
				cells++
			}
		}
		if cells > columns {
			return line[:cut] + "…"
		}
	}
	return line
}

func flowStageView(flow []StageView, id Stage) StageView {
	for _, v := range flow {
		if v.ID == id {
			return v
		}
	}
	return StageView{ID: id, Title: id.Title()}
}

func writeFlowOverview(b *strings.Builder, m Model) {
	var counts []string
	for _, id := range Stages {
		v := flowStageView(m.Flow, id)
		counts = append(counts, fmt.Sprintf("%s %d", id.Title(), len(v.CardIDs)+v.Omitted))
	}
	fmt.Fprintln(b, "\n== Flow == ", strings.Join(counts, " · "))
	cards := m.FlowCards()
	shown := map[string]bool{}
	for _, it := range m.Inbox.Items[:min(len(m.Inbox.Items), viewLimit)] {
		shown[it.ID] = true
	}
	for _, id := range []Stage{StageBlocked, StageInReview, StageReady} {
		v := flowStageView(m.Flow, id)
		n := 0
		for _, key := range v.CardIDs {
			if shown[key] {
				continue
			}
			shown[key] = true
			n++
			if n <= textRowsShown {
				fmt.Fprintf(b, "  %s · %s\n", v.Title, flowCardLine(cards[key], m.GeneratedAt, true))
			}
		}
		if n > textRowsShown {
			fmt.Fprintf(b, "  %s · +%d more\n", v.Title, n-textRowsShown)
		}
	}
}

// writeFlow prints one line per Flow card under its stage: flags, title,
// owner, PR and CI, and the time in the stage when the model holds the time
// at which the card entered it. A card with an open pull request and no such
// time shows the open age of the pull request; any other card shows no age.
func writeFlow(b *strings.Builder, m Model, now time.Time) {
	planView := loadWorkPlan(m, now)
	if len(m.Flow) == 0 && planView == nil {
		return
	}
	fmt.Fprintf(b, "\n== Flow ==\n")
	if planView != nil {
		writeWorkPlan(b, planView)
	}
	if len(m.Flow) == 0 {
		return
	}
	fmt.Fprintf(b, "  %s\n", flowLegend)
	cards := m.FlowCards()
	projection := buildWorkPageWithPlan(m, true, planView)
	projected := map[string]workCard{}
	for _, column := range projection.Columns {
		for _, card := range column.Cards {
			projected[card.cardID] = card
		}
	}
	for _, card := range projection.Blocked {
		projected[card.cardID] = card.workCard
	}
	for _, v := range m.Flow {
		fmt.Fprintf(b, "  %s (%d)\n", v.Title, len(v.CardIDs)+v.Omitted)
		for _, id := range v.CardIDs {
			c := cards[id]
			fmt.Fprintf(b, "    %s\n", flowCardLine(c, now, false))
			for _, line := range c.Facts {
				fmt.Fprintf(b, "      %s\n", clean(line))
			}
			if line := partOfWords(c); line != "" {
				fmt.Fprintf(b, "      %s\n", clean(line))
			}
			if c.Summary != "" {
				fmt.Fprintf(b, "      %s\n", cardSentence(c))
			}
			if c.Stage == StageReady || c.Stage == StageInProgress || c.Stage == StageInReview || c.Stage == StageBlocked {
				if card, ok := projected[c.ID]; ok {
					writeWorkNextText(b, card)
				}
			}
		}
		if v.Omitted > 0 {
			fmt.Fprintf(b, "    +%s · see --json\n", pluralize(v.Omitted, "older shipped card"))
		}
	}
}

func writeWorkNextText(b *strings.Builder, card workCard) {
	if card.Next != "" {
		fmt.Fprintf(b, "      %s\n", card.Next)
	}
	if card.Wait.Consequence != "" {
		fmt.Fprintf(b, "      If you wait: %s\n", card.Wait.Consequence)
	}
	if card.Wait.Age != "" {
		fmt.Fprintf(b, "      %s\n", card.Wait.Age)
	}
	if card.Destination.Href != "" {
		if card.Destination.External {
			fmt.Fprintf(b, "      %s: %s\n", card.Destination.Label, card.Destination.Href)
		} else {
			fmt.Fprintf(b, "      %s\n", card.Destination.Label)
		}
	}
}

func flowCardLine(c Card, now time.Time, overview bool) string {
	f := summarizeFlow(c, now)
	parts := []string{f.Owner}
	if !overview {
		parts = []string{cleanTitle(c.Title), f.Owner}
	}
	if f.PR != "" {
		parts = append(parts, strings.TrimSpace(f.PR+" "+f.CI))
	}
	switch {
	case f.Age != "":
		parts = append(parts, f.Age)
	case !c.OpenedAt.IsZero():
		parts = append(parts, "open "+age(now.Sub(c.OpenedAt)))
	case !askedAt(c).IsZero():
		parts = append(parts, "asked "+age(now.Sub(askedAt(c))))
	}
	if overview {
		parts = append(parts, clean(c.Title))
	}
	if f.Names != "" {
		parts = append(parts, f.Names)
	}
	flags := ""
	if f.NeedsYou {
		flags += "◆ Needs you · "
	}
	return flags + clean(strings.Join(parts, " · "))
}

// writeFloor prints one line per station under its session: state, handle,
// harness, why, current work, inbox, self-report, and limit; then the
// dormant mailboxes.
func writeFloor(b *strings.Builder, m Model, now time.Time, overview bool) {
	var problemsNote string
	if m.Stations == nil {
		return
	}
	states, dormant := floorCounts(m)
	if len(states) == 0 {
		states = []string{"no seat with recent evidence"}
	}
	fmt.Fprintf(b, "\n== Floor ==\n  %s\n", strings.Join(states, " · "))
	for _, u := range m.UnreachableRequesters {
		fmt.Fprintf(b, "  %s\n", clean(unreachableRequesterSentence(u)))
	}
	if problems := floorProblems(m, now, &problemsNote); len(problems) > 0 {
		b.WriteString("  problems:\n")
		for _, p := range problems {
			text := p.Text
			if overview && p.summary != "" {
				text = p.summary
			}
			fmt.Fprintf(b, "    %s: %s\n", problemLabel(p.Kind), clean(text))
		}
	} else if problemsNote != "" {
		b.WriteString("  " + problemsNote + "\n")
	}
	cards := m.FlowCards()
	session := "\x00first"
	for _, st := range m.Stations {
		if st.Session != session {
			session = st.Session
			fmt.Fprintf(b, "  %s\n", clean(sessionLabel(session)))
		}
		f := summarizeStation(st, cards, m.Config, now)
		state, handle := st.State.Glyph()+" "+st.State.Title(), clean(st.Handle)
		parts := []string{state, handle}
		if overview {
			parts = []string{handle, state}
			if !st.LastActivity.IsZero() {
				parts = append(parts, clean(f.Activity))
			}
		}
		if f.Harness != "" {
			parts = append(parts, f.Harness)
		}
		if why := clean(st.StateWhy); !overview && why != "" {
			parts = append(parts, why)
		}
		work := "now: " + f.Now
		if f.NowStage != "" {
			work += " (" + f.NowStage + ")"
		}
		if f.NowMore != "" {
			work += " " + f.NowMore
		}
		if f.Shared != "" {
			work += " · " + f.Shared
		}
		if overview {
			parts = append(parts, "inbox "+f.Inbox, f.Wake)
			if why := clean(st.StateWhy); why != "" {
				parts = append(parts, why)
			}
			parts = append(parts, work)
		} else {
			parts = append(parts, work, "inbox "+f.Inbox, f.Wake)
		}
		if len(st.NotCounted) > 0 {
			parts = append(parts, "not counted: "+clean(strings.Join(st.NotCounted, ", ")))
		}
		if f.Says != "" {
			parts = append(parts, "says “"+f.Says+"”")
		}
		if f.HookLine != "" {
			parts = append(parts, "hook: "+f.HookLine)
		}
		if f.DoorbellLine != "" {
			line := "doorbell: " + f.DoorbellLine
			// The released doorbell line names no base-root wake check.
			if inspect, ok := WakeCheck(filepath.Join(m.BaseRoot, st.Session), st.Session, st.Handle); ok && st.Session != "" {
				line += " · inspect: " + inspect.commandWithHint()
			}
			parts = append(parts, line)
		}
		if f.Status != "" {
			parts = append(parts, "status “"+f.Status+"”")
		}
		if f.Older != "" {
			parts = append(parts, "older notes: "+f.Older)
		}
		if f.Limit != "" {
			parts = append(parts, f.Limit)
		}
		fmt.Fprintf(b, "    %s\n", strings.Join(parts, " · "))
	}
	if dormant != "" {
		var by []string
		for _, d := range m.Dormant {
			by = append(by, clean(sessionLabel(d.Session))+" "+strconv.Itoa(d.Count))
		}
		fmt.Fprintf(b, "  %s: %s\n", dormant, strings.Join(by, ", "))
	}
	if len(m.RemovableWorktrees) > 0 {
		b.WriteString("  removable worktrees (merged, clean):\n")
		for _, wt := range m.RemovableWorktrees {
			seat := "seat unknown"
			if s := clean(wt.Seat); s != "" {
				seat = "added by " + s
			}
			if wt.RemoveCommand != "" {
				fmt.Fprintf(b, "    %s · %s · %s (%s)\n", clean(wt.Label), seat, clean(wt.RemoveCommand), projectFolderHint)
			} else {
				fmt.Fprintf(b, "    %s · %s · %s\n", clean(wt.Label), seat, clean(wt.RemoveReason))
			}
		}
	}
}

func writeCard(b *strings.Builder, c Card, now time.Time, live map[[2]string]string) {
	fmt.Fprintf(b, "  * %s\n", cleanTitle(c.Title))
	if c.Summary != "" {
		fmt.Fprintf(b, "    %s\n", cardSentence(c))
	}
	fmt.Fprintf(b, "    Task ID: %s\n", clean(c.ID))
	if c.HistoryStatus != "" {
		fmt.Fprintf(b, "    History: %s\n", clean(c.HistoryStatus))
	}
	for _, binding := range c.ModelAttachments {
		fmt.Fprintf(b, "    Inferred attachment (%s), %s [%d:%d]: %s\n", clean(binding.Role), clean(binding.Unit.MessageKey), binding.Unit.Start, binding.Unit.End, clean(binding.Unit.Quote))
	}
	var refs []string
	for _, it := range c.Items {
		refs = append(refs, refLabel(it))
	}
	fmt.Fprintf(b, "    %s\n", clean(strings.Join(refs, " · ")))
	since := "since unknown"
	if !c.Reason.Since.IsZero() {
		since = age(now.Sub(c.Reason.Since)) + " ago"
	}
	checked := ""
	if !c.SourceObservedAt.IsZero() {
		checked = " · " + c.ReasonSource + " checked " + age(now.Sub(c.SourceObservedAt)) + " ago"
	}
	fmt.Fprintf(b, "    %s %s%s\n", clean(c.Reason.Text), since, checked)
	var who []string
	for _, o := range c.Owners {
		who = append(who, "owner "+personWords(o))
	}
	if len(c.Owners) == 0 {
		who = append(who, "no owner")
	}
	for _, o := range c.WaitsOn {
		who = append(who, "waits on "+ownerLabel(o, live))
	}
	if c.Requester != nil {
		who = append(who, "requested by "+ownerLabel(*c.Requester, nil))
	}
	who = append(who, c.Marks...)
	fmt.Fprintf(b, "    %s\n", clean(strings.Join(who, " · ")))
	others, asks := splitRelated(c.Related)
	if len(others) > 0 {
		var rel []string
		for _, t := range others {
			rel = append(rel, tokenLabel(t))
		}
		fmt.Fprintf(b, "    related: %s\n", clean(strings.Join(rel, " · ")))
	}
	if len(asks) > 0 {
		fmt.Fprintf(b, "    %s\n", clean(askSummary(asks)))
		if asks[0].Action != nil {
			fmt.Fprintf(b, "    %s: %s\n", asks[0].Action.Label+" of the newest request", asks[0].Action.commandWithHint())
		}
	}
	// One source fact and one command name where a card came from; the
	// rest stay in --json, so a card costs a fixed few lines.
	if len(c.SourceFacts) > 0 {
		fact := c.SourceFacts[0]
		fmt.Fprintf(b, "    source %s: %s; %s\n", clean(fact.Alias), clean(string(fact.Fact.State)), cleanTitle(fact.Fact.Title))
	}
	for _, attachment := range c.Attachments {
		state := "attached"
		if attachment.Cancelled {
			state = "action cancelled by owner"
		}
		fmt.Fprintf(b, "    %s: %s\n      %s\n", state, clean(attachment.Message.Key), cleanTitle(attachment.Message.Subject))
	}
	for _, a := range c.Actions {
		fmt.Fprintf(b, "    %s: %s\n", a.Label, a.commandWithHint())
	}
}

// textRowsShown bounds attention-stage cards and recent requests per addressee.
const textRowsShown = 5

// viewLimit bounds each growing group in the default text and HTML views.
// The views show the group's count and its newest entries without message
// bodies; --json and model.json remain the complete export.
const viewLimit = 25

// jsonPointer names where the complete records are.
const jsonPointer = "run amq-board --json for every record and message body"

func omittedLine(n int, noun string) string {
	return pluralize(n, noun) + " not shown; " + jsonPointer
}

func writeOmitted(b *strings.Builder, n int, noun string) {
	if n > 0 {
		fmt.Fprintf(b, "  %s\n", omittedLine(n, noun))
	}
}

// newestCards returns at most viewLimit cards, most recently updated first.
func newestCards(cards []Card) []Card {
	out := append([]Card(nil), cards...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out[:min(len(out), viewLimit)]
}

// ShownRequests returns the requests displayed for one addressee.
func (g RequestGroup) ShownRequests() []Request {
	return g.Requests[:min(len(g.Requests), textRowsShown)]
}

// writeRequests prints the request headline, then Recent requests by
// addressee, the newest five each on one line (title · from → to · age ·
// the deadline words when a deadline exists), each addressee's count of the
// rest, and the Older and Undated counts; --json has every record and its
// commands.
func writeRequests(b *strings.Builder, m Model, now time.Time) {
	v := m.Requests
	fmt.Fprintf(b, "\n== Requests (outside task counts) ==\n")
	fmt.Fprintf(b, "  %s\n", requestHeadline(m.Inbox, "in the Inbox"))
	writeToolApprovals(b, m.ToolApprovals, now)
	for _, note := range requestBookkeeping(v) {
		fmt.Fprintf(b, "    %s\n", clean(note))
	}
	for _, u := range m.UnreachableRequesters {
		fmt.Fprintf(b, "  %s\n", clean(unreachableRequesterSentence(u)))
	}
	fmt.Fprintf(b, "  recent (%d days) %d · older %d · undated %d\n", int(RequestWindow/(24*time.Hour)), len(v.Recent), len(v.Older), len(v.Undated))
	for _, g := range v.RecentGroups() {
		fmt.Fprintf(b, "  %s (%d)\n", clean(g.Addressee), len(g.Requests))
		shown := g.ShownRequests()
		for _, r := range shown {
			fmt.Fprintf(b, "    %s\n", requestLine(r, now))
			writeRequestProgressLines(b, r, now)
		}
		if rest := len(g.Requests) - len(shown); rest > 0 {
			fmt.Fprintf(b, "      %s\n", omittedLine(rest, "request"))
		}
	}
	if n := len(v.Older) + len(v.Undated); n > 0 {
		fmt.Fprintf(b, "  %s not listed; %s\n", pluralize(n, "older or undated request"), jsonPointer)
	}
}

// requestLine reads one line: kind and subject, sender → recipients, the
// age, and the deadline words when a deadline exists. The observations,
// opinions, and commands of the row stay on the page and in --json.
func requestLine(r Request, now time.Time) string {
	m := r.Message
	when := "time unknown"
	if at, ok := messageTime(m); ok {
		when = age(now.Sub(at)) + " ago"
	}
	from := m.From
	if r.Sender != nil {
		from = participantLabel(*r.Sender)
	}
	line := clean(kindWord(m.Kind, r.Ruling)) + " · " + cleanTitle(m.Subject) + " · from " + clean(from) + " → " + clean(requestRecipients(r)) + " · " + when
	if r.ReplacedBy != nil {
		line += " · replaced by " + clean(r.ReplacedBy.ID) + " · " + cleanTitle(r.ReplacedBy.Subject)
	}
	return line + requestDeadlineAt(r, now)
}

// writeRequestProgressLines prints the obligation state, bound tracker states,
// and each scoped recipient's latest nonclosing status reply when present.
func writeRequestProgressLines(b *strings.Builder, r Request, now time.Time) {
	var progress []*RequestProgress
	for _, rec := range r.Recipients {
		if rec.LatestProgress != nil {
			progress = append(progress, rec.LatestProgress)
		}
	}
	if len(progress) == 0 && len(r.Tasks) == 0 {
		return
	}
	parts := []string{formatObligationState(r)}
	for _, t := range r.Tasks {
		parts = append(parts, "task "+clean(t.TaskID)+" ("+clean(formatRequestTaskState(t))+")")
	}
	fmt.Fprintf(b, "      %s\n", strings.Join(parts, " · "))
	for _, p := range progress {
		when := "time unknown"
		if !p.Created.IsZero() {
			when = age(now.Sub(p.Created)) + " ago"
		}
		line := "latest status · " + clean(participantLabel(p.Seat)) + " · " + when
		if p.Deviation {
			line += " · deviated: " + clean(p.Summary)
		} else if summary := clean(p.Summary); summary != "" {
			line += ": " + summary
		} else if p.Read != nil {
			line += " · " + p.Read.commandWithHint()
		} else {
			line += " · summary and local read unavailable"
		}
		fmt.Fprintf(b, "      %s\n", line)
	}
}

// splitRelated separates the requests that name a card from its other
// related records. Requests keep their newest-first order.
func splitRelated(tokens []Token) (others, asks []Token) {
	for _, t := range tokens {
		if t.Ref.Kind == RefAMQMessage {
			asks = append(asks, t)
		} else {
			others = append(others, t)
		}
	}
	return others, asks
}

// askSummary is the one line a card shows for the requests that name it.
func askSummary(asks []Token) string {
	verb := " name"
	if len(asks) == 1 {
		verb = " names"
	}
	return pluralize(len(asks), "request") + verb + " this task. Newest " + asks[0].Basis
}

func refLabel(it Item) string {
	switch it.Ref.Kind {
	case RefBead:
		return "bead " + it.Ref.ID
	case RefForge:
		for _, e := range it.Evidence {
			if e.Field == "type" && e.Text != "" {
				return e.Text
			}
		}
	case RefExternal:
		return it.Source + " " + strings.TrimPrefix(it.Ref.ID, strings.TrimPrefix(it.Source, "ext:")+":")
	case RefObligation:
		kind := ""
		for _, e := range it.Evidence {
			if e.Field == "kind" {
				kind = e.Value
			}
		}
		return "amq " + kind + " -> " + ownerLabel(it.Owner, nil)
	}
	return it.Ref.String()
}

func tokenLabel(t Token) string {
	label := t.Ref.String()
	switch t.Ref.Kind {
	case RefBead:
		label = "bead " + t.Ref.ID
	case RefAMQThread:
		return t.Basis
	case RefBranch:
		if i := strings.LastIndexByte(t.Ref.ID, ':'); i >= 0 {
			label = "branch " + t.Ref.ID[i+1:]
		}
	case RefForge:
		if _, n, ok := strings.Cut(t.Ref.ID, "#"); ok {
			label = "#" + n
		}
	}
	var notes []string
	if t.Relation == string(RelationSameWork) {
		notes = append(notes, "same work")
	}
	notes = append(notes, t.Basis)
	if t.Ambiguous {
		notes = append(notes, "ambiguous")
	}
	if t.Closed {
		notes = append(notes, "closed")
	}
	return label + " (" + strings.Join(notes, ", ") + ")"
}

// personWords is the one name for a person on a card face (bead
// the words the source recorded
// for a push ("your account", "contributor") stand; the owner words "you"
// and "not mapped:" never name who pushed a pull request.
func personWords(o Owner) string {
	if o.Kind == OwnerContributor {
		return "contributor"
	}
	switch o.Display {
	case "your account", "contributor":
		return o.Display
	}
	return ownerLabel(o, nil)
}

func ownerLabel(o Owner, live map[[2]string]string) string {
	switch o.Kind {
	case OwnerHuman:
		return "you"
	case OwnerNone:
		return "nobody"
	case OwnerContributor:
		return "contributor"
	case OwnerUnmapped:
		return "not mapped: " + o.Display
	}
	s := o.Display
	if s == "" {
		s = o.Handle
	}
	if o.Session != "" {
		s += " in " + o.Session
		if l := live[[2]string{o.Session, o.Handle}]; l != "" {
			s += " (" + l + ")"
		}
	}
	return s
}

// cleanTitle bounds source display text without changing the stored title.
// Every title shares this terminal boundary, regardless of its source.
func cleanTitle(s string) string {
	const limit = 160
	runes := make([]rune, 0, limit)
	for _, r := range s {
		if len(runes) == limit {
			return string(runes[:limit-1]) + "…"
		}
		if isControl(r) {
			r = '?'
		}
		runes = append(runes, r)
	}
	return string(runes)
}

// Clean makes one data value safe for a terminal line: control characters,
// including newlines and escape sequences, become "?", so source text can
// neither move the cursor nor forge a line such as a command. Invalid UTF-8
// bytes become U+FFFD, so the result is always valid UTF-8.
func Clean(s string) string { return clean(s) }

func clean(s string) string {
	if utf8.ValidString(s) && !hasDisplayControl(s) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if isDisplayControl(r) {
			b.WriteByte('?')
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func hasDisplayControl(s string) bool {
	for _, r := range s {
		if isDisplayControl(r) {
			return true
		}
	}
	return false
}

func seconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

func age(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "<1 min"
	case d < time.Hour:
		return strconv.Itoa(int(d/time.Minute)) + " min"
	case d < 48*time.Hour:
		return strconv.Itoa(int(d/time.Hour)) + " h"
	}
	return strconv.Itoa(int(d/(24*time.Hour))) + " d"
}

// SentenceLimit bounds a one-sentence summary in runes.
const SentenceLimit = 120

var (
	mdComment = regexp.MustCompile(`(?s)<!--.*?-->`)
	mdLink    = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	mdHeading = regexp.MustCompile(`(?m)^[ \t]*#{1,6}[ \t].*$`)
	mdCode    = regexp.MustCompile("`[^`\n]*`")
	mdBullet  = regexp.MustCompile(`(?m)^[ \t]*(?:[-*+]|\d+[.)])[ \t]+`)
	mdQuote   = regexp.MustCompile(`(?m)^[ \t]*>[ \t]?`)
	mdMark    = strings.NewReplacer("`", "", "**", "", "__", "", "*", "")
	// mdRefLine is a line that only points at other work ("Closes #12").
	mdRefLine = regexp.MustCompile(`(?im)^[ \t]*(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?|part of|refs?|related to)[ \t:]+(?:[\w./-]*#\d+[ \t,]*(?:and[ \t]+)?)+[ \t]*$`)
	// refSentence is a sentence that only points at other work ("Part 1 of 2
	// for #12.", "Refs #12 (the API)."): it says nothing about its own item.
	refSentence = regexp.MustCompile(`(?i)^(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?|address(?:es|ed)?|part(?: \d+)?(?: of \d+)?(?: of| for)?|refs?|related to)[ :]+(?:[\w./-]*#\d+(?:,? and |[, ]*))+(?:\([^()]*\)?)?[.…]?$`)
	sentLabel   = regexp.MustCompile(`^[A-Za-z][\w/-]*(?: [\w/-]+){0,2}:(?:\s+|$)`)
)

// Private markers that keep a code-span semicolon and a bullet join out of
// the sentence cut.
const (
	codeSemicolon = "\x01"
	bulletJoin    = "\x02"
)

// sentenceEnd is the first place where sep ends a sentence, or -1. The dot of
// an abbreviation inside a sentence ends none.
func sentenceEnd(text, sep string) int {
	for from := 0; ; {
		i := strings.Index(text[from:], sep)
		if i < 0 {
			return -1
		}
		i += from
		from = i + len(sep)
		word := text[strings.LastIndexAny(text[:i], " \n\t([")+1 : i+1]
		next, _ := utf8.DecodeRuneInString(strings.TrimLeft(text[from:], " \n\t"))
		switch strings.ToLower(word) {
		case "e.g.", "i.e.", "vs.":
			continue
		case "etc.":
			if unicode.IsLower(next) || next == '(' || next == '[' {
				continue
			}
		}
		return i
	}
}

// Sentence reduces prose to one plain sentence: comments, headings, markdown
// syntax, reference-only lines and a short leading label are dropped, the text
// stops at the first sentence end, and the result is cut on a word boundary at
// SentenceLimit runes.
func Sentence(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	// Evidence verification summarizes every body. Skip full-body rewrites
	// when their required delimiters are absent at that step.
	if strings.Contains(text, "<!--") {
		text = mdComment.ReplaceAllString(text, "")
	}
	if strings.ContainsRune(text, '#') {
		text = mdHeading.ReplaceAllString(text, "")
		text = mdRefLine.ReplaceAllString(text, "")
	}
	if strings.Contains(text, "](") {
		text = mdLink.ReplaceAllString(text, "$1")
	}
	if strings.ContainsRune(text, '`') && strings.ContainsRune(text, ';') {
		text = mdCode.ReplaceAllStringFunc(text, func(c string) string { return strings.ReplaceAll(c, ";", codeSemicolon) })
	}
	if strings.ContainsRune(text, '>') {
		text = mdQuote.ReplaceAllString(text, "")
	}
	if strings.ContainsAny(text, "`*") || strings.Contains(text, "__") {
		text = mdMark.Replace(text)
	}
	var para []string
	labelled := false
	for p := range strings.SplitSeq(strings.TrimSpace(text), "\n\n") {
		// A label alone on its paragraph introduces the next one.
		p = strings.TrimSpace(p)
		bare := strings.TrimSpace(sentLabel.ReplaceAllString(p, ""))
		labelled = labelled || bare != p
		if bare != "" {
			para = append(para, bare)
			break
		}
	}
	if len(para) == 0 {
		return ""
	}
	text = para[0]
	// What followed a dropped label starts the sentence; other text keeps
	// its own case (iOS, npm), as does a leading URL or path.
	if lead, _, _ := strings.Cut(text, " "); labelled && !strings.Contains(lead, "://") && !strings.Contains(lead, "/") {
		if r, n := utf8.DecodeRuneInString(text); r != utf8.RuneError {
			text = string(unicode.ToUpper(r)) + text[n:]
		}
	}
	first := true
	text = mdBullet.ReplaceAllStringFunc(text, func(string) string {
		if first {
			first = false
			return ""
		}
		return bulletJoin
	})
	end := len(text)
	for _, sep := range []string{". ", "? ", "! ", ";", ".\n", "?\n", "!\n"} {
		if i := sentenceEnd(text, sep); i >= 0 && i < end {
			end = i
			if sep != ";" {
				end = i + 1
			}
		}
	}
	text = strings.Join(strings.Fields(text[:end]), " ")
	text = strings.ReplaceAll(text, " "+bulletJoin, "; ")
	text = strings.ReplaceAll(text, bulletJoin, "; ")
	text = strings.ReplaceAll(text, codeSemicolon, ";")
	if utf8.RuneCountInString(text) <= SentenceLimit {
		return text
	}
	cut := string([]rune(text)[:SentenceLimit-1])
	// Prefer ending at a clause boundary in the second half, so the cut
	// reads as a clause rather than a dangling word.
	for _, sep := range []string{", ", " — ", " - ", ": "} {
		if i := strings.LastIndex(cut, sep); i > len(cut)/2 {
			return cut[:i] + "…"
		}
	}
	if i := strings.LastIndexByte(cut, ' '); i > 0 {
		return cut[:i] + "…"
	}
	return cut + "…"
}

// repliedAge suffixes a reply age the way the text view prints it: the
// words age() gives, prefixed with a space (" 24 h ago").
func repliedAge(age string) string {
	if age == "" {
		return ""
	}
	return " " + age + " ago"
}

// windowForPeople writes a configured window the way a person reads it:
// under an hour in minutes, whole hours in hours, and two days and more in
// exact days, else hours. The config check refuses a window under one
// minute with the other non-positive values.
func windowForPeople(d time.Duration) string {
	switch {
	case d <= 0:
		return ""
	case d < time.Hour:
		return strconv.Itoa(int(d/time.Minute)) + " min"
	case d < 48*time.Hour:
		if d%time.Hour == 0 {
			return strconv.Itoa(int(d/time.Hour)) + " h"
		}
		return strconv.Itoa(int(d/time.Hour)) + " h " + strconv.Itoa(int((d%time.Hour)/time.Minute)) + " min"
	case d%(24*time.Hour) == 0:
		return strconv.Itoa(int(d/(24*time.Hour))) + " d"
	default:
		return strconv.Itoa(int(d/time.Hour)) + " h"
	}
}

// sourceStale says the source's last read is older than the freshness window.
func sourceStale(s SourceView, cfg Config, now time.Time) bool {
	return s.Status != StatusDisabled && !s.ObservedAt.IsZero() && now.Sub(s.ObservedAt) > FreshnessWindow(cfg)
}

// sourceReadIncomplete says the board misses facts of the source. A source
// that is not set up has none to miss.
func sourceReadIncomplete(s SourceView, cfg Config, now time.Time) bool {
	if statusAbsentTool(s) {
		return false
	}
	return sourceStale(s, cfg, now) || s.Partial || s.ReadFailed || s.Status == StatusDegraded || s.Status == StatusUnavailable
}

// WriteViewText uses the same section and coverage lines as the full board.
func WriteViewText(w io.Writer, m Model, view string) error {
	spec, err := boardViews.lookup(view)
	if err != nil {
		return err
	}
	return spec.WriteText(w, m)
}

// WriteText renders a selected view with its publication header.
func (spec ViewSpec) WriteText(w io.Writer, m Model) error {
	m = publicPathModel(m)
	var b strings.Builder
	counts := make([]string, 0, len(m.Columns))
	for _, c := range m.Columns {
		count := len(c.Cards)
		if c.ID == ColumnWaiting {
			count = len(m.Inbox.Items)
		}
		counts = append(counts, fmt.Sprintf("%s %d", strings.ToLower(c.Title), count))
	}
	writeHeader(&b, m, counts, false, "")
	if !spec.includesSources && slices.ContainsFunc(m.Sources, func(s SourceView) bool {
		return statusAbsentTool(s) || sourceReadIncomplete(s, m.Config, m.GeneratedAt)
	}) {
		writeSourceLine(&b, m)
	}
	spec.text(&b, m)
	_, err := io.WriteString(w, b.String())
	return err
}

// WriteCardText prints the full text view's fact sheet for one task.
func WriteCardText(w io.Writer, m Model, c Card, redirectedFrom string) error {
	c = PublicCard(m, c)
	var b strings.Builder
	if m.Stale {
		b.WriteString(StalenessText(m) + "\n")
	}
	if redirectedFrom != "" {
		fmt.Fprintf(&b, "Redirected %q to %q\n", redirectedFrom, c.ID)
	}
	writeCard(&b, c, m.GeneratedAt, rosterLiveness(m))
	_, err := io.WriteString(w, b.String())
	return err
}
