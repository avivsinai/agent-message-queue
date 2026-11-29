package board

import (
	"fmt"
	"io"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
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

func kindWord(kind string, ruling bool) string {
	if ruling {
		return "ruling"
	}
	return strings.ReplaceAll(kind, "_", " ")
}

// deadlineSuffix includes its separator so an untimed agent request adds no
// text. The time reads in the viewer's local clock at minutes precision and
// the words name the distance once, the same words the page prints: a future
// due says "(in 11m)", a past due "(overdue 20m)".
func deadlineSuffix(kind string, human bool, due time.Time, now time.Time) string {
	takesDefault := human && (kind == "question" || kind == "ruling")
	if due.IsZero() {
		if takesDefault {
			return " · no default"
		}
		return ""
	}
	prefix := " · reply by "
	if takesDefault {
		prefix = " · default at "
	}
	suffix := prefix + clockWords(due)
	if !now.IsZero() {
		if due.Before(now) {
			suffix += " (overdue " + age(now.Sub(due)) + ")"
		} else {
			suffix += " (in " + age(due.Sub(now)) + ")"
		}
	}
	return suffix
}

// clockWords is the one server-side formatter for a deadline clock on the
// page: the header's snapshot-time format, so a page opened on another
// machine reads the same zone word and cannot misread the due time.
func clockWords(t time.Time) string {
	return t.Local().Format("Jan 2, 15:04 MST")
}

func requestDeadline(r Request) string {
	return requestDeadlineAt(r, time.Time{})
}

func requestDeadlineAt(r Request, now time.Time) string {
	human := slices.Contains(r.Message.To, reservedHuman)
	return deadlineSuffix(kindWord(r.Message.Kind, r.Ruling), human, r.ReplyBy, now)
}

// needsYou reads the Inbox: its item count is the one "needs you" number,
// and its rows are the first items in the Inbox's order (blocking first,
// then oldest).
type ownerAttention struct {
	count int
	rows  []string
	more  string
}

func (v ownerAttention) columnCount(c ColumnView) int {
	if c.ID == ColumnWaiting {
		return v.count
	}
	return len(c.Cards)
}

func needsYou(m Model) ownerAttention {
	var view ownerAttention
	view.count = len(m.Inbox.Items)
	for _, it := range m.Inbox.Items {
		if len(view.rows) >= viewLimit {
			view.more = omittedLine(view.count-len(view.rows), "item")
			break
		}
		line := cleanTitle(it.Title)
		if it.Door != "" {
			line = "[One-way door] " + line
		}
		if it.Blocking {
			line = "[blocking] " + line
		}
		switch {
		case it.Bead != "":
			line += " · bead " + clean(it.Bead)
		case it.Kind == "review_request":
			line += " · review " + clean(it.ID)
		case it.Kind == "task":
			line += " · task " + clean(it.ID)
		case it.From != "":
			line += " · from " + clean(it.From)
		}
		if !it.Since.IsZero() {
			line += " · " + age(time.Since(it.Since)) + itemUnconfirmedNote(it)
		}
		if it.ReplyBy != nil {
			line += " · reply by " + it.ReplyBy.UTC().Format(time.RFC3339)
			if it.ReplyBy.Before(m.GeneratedAt) {
				line += " (overdue)"
			}
		}
		view.rows = append(view.rows, line)
	}
	return view
}

// writeInbox prints what waits on the owner, blocking first, each decision
// with its options and the command that answers it; then the owner's unread
// mail, one line per session, which is never an item. It shows at most
// viewLimit items; --json keeps every one.
func writeInbox(b *strings.Builder, inbox Inbox, now time.Time) {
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
	shown := inbox.Items[:min(len(inbox.Items), viewLimit)]
	for _, it := range shown {
		line := cleanTitle(it.Title)
		if it.Door != "" {
			line = "[One-way door] " + line
		}
		if it.Blocking {
			line = "[blocking] " + line
		}
		switch {
		case it.Bead != "":
			line += " · bead " + clean(it.Bead)
		case it.Kind == "task":
			line += " · task " + clean(it.ID)
		case it.From != "":
			line += " · from " + clean(it.From)
		}
		if !it.Since.IsZero() {
			line += " · " + age(now.Sub(it.Since)) + itemUnconfirmedNote(it)
		}
		if it.ReplyBy != nil {
			line += " · reply by " + it.ReplyBy.UTC().Format(time.RFC3339)
			if it.ReplyBy.Before(now) {
				line += " (overdue)"
			}
		}
		fmt.Fprintf(b, "  %s\n", line)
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
				fmt.Fprintf(b, "    answer %s: %s\n", optionLetter(i), a.Command)
				answered = true
			}
		}
		if !answered && len(it.Options) == 0 && len(it.Answer) > 0 {
			fmt.Fprintf(b, "    answer: %s\n", it.Answer[0].Command)
			answered = true
		}
		if it.NoAnswer != "" {
			fmt.Fprintf(b, "    %s\n", clean(it.NoAnswer))
		}
		if !answered && it.Read != nil {
			fmt.Fprintf(b, "    read: %s\n", it.Read.Command)
		}
	}
	writeOmitted(b, len(inbox.Items)-len(shown), "item")
	if len(inbox.Answered) > 0 {
		fmt.Fprintf(b, "\nAnswered · last 12h\n")
		for _, it := range inbox.Answered {
			fmt.Fprintf(b, "  %s · answered %s: %s\n", cleanTitle(it.Title), it.AnsweredAt.Format(time.RFC3339), clean(it.Answer))
			if it.ReadBy != "" {
				fmt.Fprintf(b, "    read by %s at %s\n", clean(it.ReadBy), it.ReadAt.Format(time.RFC3339))
			} else {
				fmt.Fprintf(b, "    delivered, not read yet\n")
			}
			if it.Read != nil {
				fmt.Fprintf(b, "    read: %s\n", it.Read.Command)
			}
		}
	}
	if len(inbox.Decided) > 0 {
		fmt.Fprintf(b, "\nDecided without you · last %s\n", decidedWindowFor(inbox))
		shownDecided := inbox.Decided[:min(len(inbox.Decided), decidedViewLimit)]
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
				fmt.Fprintf(b, "    %s: %s\n", a.Label, a.Command)
			}
			if rec.Replied == "" && rec.NoOverrule != "" {
				fmt.Fprintf(b, "    no overrule command: %s\n", clean(rec.NoOverrule))
			}
			if rec.Read != nil {
				fmt.Fprintf(b, "    read: %s\n", rec.Read.Command)
			}
		}
		if n := len(inbox.Decided) - len(shownDecided); n > 0 {
			fmt.Fprintf(b, "  %d more: amq-board --json\n", n)
		}
	}
	if len(inbox.Decided) > 0 && len(inbox.Mail) > 0 {
		fmt.Fprintln(b)
	}
	for _, mail := range inbox.Mail {
		line := fmt.Sprintf("mail: %s %d unread, oldest %s", clean(mail.Session), mail.Unread, age(seconds(mail.OldestAgeSeconds)))
		if mail.Read != nil {
			line += " · " + mail.Read.Command
		}
		fmt.Fprintf(b, "  %s\n", line)
	}
	if om := inbox.OldMail; om != nil {
		fmt.Fprintf(b, "  mail older than the obligation age: %d unread in %d sessions, oldest %s\n", om.Unread, om.Sessions, age(seconds(om.OldestAgeSeconds)))
	}
}

func optionLetter(i int) string { return string(rune('A' + i)) }

func writeHeader(b *strings.Builder, m Model, attention ownerAttention) {
	// One stale predicate: the model computes Stale and the age once, and
	// every face prints from those two fields.
	if m.Stale {
		b.WriteString(StalenessText(m) + "\n")
	}

	project := m.Project
	if project == "" {
		project = m.Dir
	}
	var counts []string
	for _, c := range m.Columns {
		count := attention.columnCount(c)
		counts = append(counts, fmt.Sprintf("%s %d", strings.ToLower(c.Title), count))
	}
	header := fmt.Sprintf("%s · %d session%s · %s", clean(project), len(m.Sessions), plural(len(m.Sessions)), strings.Join(counts, " · "))
	if health := HealthLine(m, m.GeneratedAt); health != "" {
		header += " · " + health
	}
	fmt.Fprintf(b, "%s · generated %s\n", header, m.GeneratedAt.Format(time.RFC3339))
}

func writeSourceLine(b *strings.Builder, m Model) {
	var strip []string
	for _, s := range m.Sources {
		tok := s.Name + " " + string(s.Status)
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
		case s.Status == StatusDegraded || s.Status == StatusUnavailable:
			fmt.Fprintf(b, "  %s %s: %s\n", s.Name, s.Status, sourceGap(s).Gap)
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
		for _, column := range m.Columns {
			for _, card := range column.Cards {
				byID[card.ID] = card
			}
		}
		for i, next := range m.Next {
			if i == 5 {
				break
			}
			fmt.Fprintf(b, "  %s: %s\n", clean(next.Reason), cleanTitle(byID[next.CardID].Title))
			if actions := byID[next.CardID].Actions; len(actions) > 0 {
				fmt.Fprintf(b, "    copy command: %s\n", actions[0].Command)
			}
		}
	}
}

// WriteText renders the model for a terminal, in the page's order: header,
// sources, Waiting on you, the other columns, roster, footer.
func WriteText(w io.Writer, m Model) error {
	var b strings.Builder
	now := m.GeneratedAt
	attention := needsYou(m)
	writeHeader(&b, m, attention)
	writeSources(&b, m)
	writeUsage(&b, m)
	live := rosterLiveness(m)
	writeInbox(&b, m.Inbox, now)
	writeNext(&b, m)
	writeFlow(&b, m, now)
	writeFloor(&b, m, now)

	for _, c := range m.Columns {
		count := attention.columnCount(c)
		fmt.Fprintf(&b, "\n== %s (%d) ==\n", c.Title, count)
		if c.ID == ColumnWaiting {
			// Mail is said once: newer mail per session in the Inbox
			// section, old mail as the folded line there. Nothing about
			// mail here.
			for _, line := range attention.rows {
				fmt.Fprintf(&b, "    %s\n", line)
			}
			if attention.more != "" {
				fmt.Fprintf(&b, "  %s\n", attention.more)
			}
		}
		if count == 0 {
			fmt.Fprintf(&b, "  %s\n", clean(c.Empty))
		}
		// Backlog is a parking list: one line per card names it, its
		// owner and its age; the full fact sheet stays in --json.
		if c.ID == ColumnUnclaimed {
			shown := c.Cards[:min(len(c.Cards), textRowsShown)]
			for _, card := range shown {
				who := "no owner"
				if len(card.Owners) > 0 {
					who = "owner " + personWords(card.Owners[0])
				}
				since := "age unknown"
				if !card.Reason.Since.IsZero() {
					since = age(now.Sub(card.Reason.Since)) + " ago"
				}
				fmt.Fprintf(&b, "  * %s · %s · %s\n", cleanTitle(card.Title), clean(who), since)
			}
			writeJSONHasEvery(&b, len(c.Cards)-len(shown), c.Title+" card")
			continue
		}
		shown := c.Cards[:min(len(c.Cards), textRowsShown)]
		for _, card := range shown {
			writeCard(&b, card, now, live)
		}
		writeJSONHasEvery(&b, len(c.Cards)-len(shown), c.Title+" card")
	}

	if len(m.Suggestions) > 0 {
		b.WriteString("\n== Suggestions — AMQ quality not yet measured ==\n")
		fmt.Fprintf(&b, "  %s: %s\n", clean(m.SuggestionDiagnostic.Status), clean(m.SuggestionDiagnostic.Detail))
		for _, p := range m.Suggestions[:min(len(m.Suggestions), textRowsShown)] {
			fmt.Fprintf(&b, "  %s: %s\n    exact quote: %s\n    selected IDs: %s\n", clean(p.ID), clean(p.Unit.MessageKey), clean(p.Unit.Quote), strings.Join(p.Selected, ", "))
			for _, c := range p.Choices {
				fmt.Fprintf(&b, "    %s: %s %s %s\n", clean(c.ID), clean(c.Kind), clean(c.TaskID), clean(c.Role))
			}
			for _, a := range p.Commands {
				fmt.Fprintf(&b, "    %s: %s\n", clean(a.Label), clean(a.Command))
			}
		}
		writeJSONHasEvery(&b, len(m.Suggestions)-min(len(m.Suggestions), textRowsShown), "suggestion")
	}
	// History prints one line per card: closed work needs its name and
	// age, not its full fact sheet. --json keeps every field.
	fmt.Fprintf(&b, "\n== Historical tasks (%d, outside current work counts) ==\n", len(m.Historical))
	historical := newestCards(m.Historical)[:min(len(m.Historical), textRowsShown)]
	for _, card := range historical {
		fmt.Fprintf(&b, "  * %s\n", cleanTitle(card.Title))
	}
	writeJSONHasEvery(&b, len(m.Historical)-len(historical), "older historical task")
	writeRequests(&b, m, now)
	b.WriteString("\n== Roster ==\n")
	if m.RosterNote != "" {
		fmt.Fprintf(&b, "  %s\n", clean(m.RosterNote))
	}
	rosterShown := 0
	for _, rs := range m.Roster {
		fmt.Fprintf(&b, "  %s:", rs.Session)
		if len(rs.Agents) == 0 {
			b.WriteString(" no live agents")
		}
		b.WriteString("\n")
		for _, a := range rs.Agents {
			if rosterShown >= textRowsShown {
				continue
			}
			rosterShown++
			fmt.Fprintf(&b, "    %s\n", clean(chip(a)))
			if u := usageLine(a, now); u != "" {
				fmt.Fprintf(&b, "      %s\n", u)
			}
			if line := contextLine(a, now); line != "" {
				fmt.Fprintf(&b, "      %s\n", clean(line))
			}
		}
		if len(rs.Quiet) > 0 {
			uncounted := 0
			for _, a := range rs.Quiet {
				if !a.Counted && a.CountError == "" {
					uncounted++
				}
			}
			line := fmt.Sprintf("%d quiet", len(rs.Quiet))
			if uncounted > 0 {
				line += fmt.Sprintf(" (%d not in config.json: unread not counted)", uncounted)
			}
			fmt.Fprintf(&b, "    %s\n", line)
		}
	}
	rosterTotal := 0
	for _, rs := range m.Roster {
		rosterTotal += len(rs.Agents)
	}
	writeJSONHasEvery(&b, rosterTotal-rosterShown, "agent")

	fmt.Fprintf(&b, "\nregenerate: amq-board · %s\n", m.Version)
	_, err := io.WriteString(w, b.String())
	return err
}

// writeFlow prints one line per Flow card under its stage: flags, title,
// owner, PR and CI, and time in stage.
func writeFlow(b *strings.Builder, m Model, now time.Time) {
	if len(m.Flow) == 0 {
		return
	}
	fmt.Fprintf(b, "\n== Flow ==\n  %s\n", flowLegend)
	cards := m.FlowCards()
	for _, v := range m.Flow {
		fmt.Fprintf(b, "  %s (%d)\n", v.Title, len(v.CardIDs)+v.Omitted)
		for _, id := range v.CardIDs {
			c := cards[id]
			f := summarizeFlow(c, now)
			parts := []string{cleanTitle(c.Title), f.Owner}
			if f.PR != "" {
				parts = append(parts, strings.TrimSpace(f.PR+" "+f.CI))
			}
			stageAge := f.Age
			if c.StageSince.IsZero() && !c.OpenedAt.IsZero() {
				stageAge = "open " + age(now.Sub(c.OpenedAt))
			}
			parts = append(parts, stageAge)
			if f.Names != "" {
				parts = append(parts, f.Names)
			}
			flags := ""
			if f.NeedsYou {
				flags += "◆ Needs you · "
			}
			fmt.Fprintf(b, "    %s%s\n", flags, clean(strings.Join(parts, " · ")))
			for _, line := range c.Facts {
				fmt.Fprintf(b, "      %s\n", clean(line))
			}
			if line := partOfWords(c); line != "" {
				fmt.Fprintf(b, "      %s\n", clean(line))
			}
			if c.Summary != "" {
				fmt.Fprintf(b, "      %s\n", clean(c.Summary))
			}
		}
		writeOmitted(b, v.Omitted, "older shipped card")
	}
}

// writeFloor prints one line per station under its session: state, handle,
// harness, why, current work, inbox, self-report, and limit; then the
// dormant mailboxes.
func writeFloor(b *strings.Builder, m Model, now time.Time) {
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
			fmt.Fprintf(b, "    %s: %s\n", problemLabel(p.Kind), clean(p.Text))
		}
	} else if problemsNote != "" {
		b.WriteString("  " + problemsNote + "\n")
	}
	cards := m.FlowCards()
	session := ""
	for _, st := range m.Stations {
		if st.Session != session {
			session = st.Session
			fmt.Fprintf(b, "  %s\n", clean(session))
		}
		f := summarizeStation(st, cards, m.Config, now)
		parts := []string{st.State.Glyph() + " " + st.State.Title(), clean(st.Handle)}
		if f.Harness != "" {
			parts = append(parts, f.Harness)
		}
		if why := clean(st.StateWhy); why != "" {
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
		parts = append(parts, work, "inbox "+f.Inbox, f.Wake)
		if f.Says != "" {
			parts = append(parts, "says “"+f.Says+"”")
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
			by = append(by, clean(d.Session)+" "+strconv.Itoa(d.Count))
		}
		fmt.Fprintf(b, "  %s: %s\n", dormant, strings.Join(by, ", "))
	}
}

func writeCard(b *strings.Builder, c Card, now time.Time, live map[[2]string]string) {
	fmt.Fprintf(b, "  * %s\n", cleanTitle(c.Title))
	if c.Summary != "" {
		fmt.Fprintf(b, "    %s\n", clean(c.Summary))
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
			fmt.Fprintf(b, "    %s: %s\n", asks[0].Action.Label+" of the newest request", asks[0].Action.Command)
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
		fmt.Fprintf(b, "    %s: %s\n", a.Label, a.Command)
	}
}

// textRowsShown bounds the long sections of the default text view
// (History, Requests, Suggestions, Roster): a count plus the newest rows,
// then one pointer to --json, so a terminal read stays a few screens.
const textRowsShown = 5

// writeJSONHasEvery prints the one pointer line after a bounded section.
func writeJSONHasEvery(b *strings.Builder, hidden int, noun string) {
	if hidden > 0 {
		fmt.Fprintf(b, "  %s not shown; %s\n", pluralize(hidden, noun), "amq-board --json has every record")
	}
}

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
		}
		if rest := len(g.Requests) - len(shown); rest > 0 {
			fmt.Fprintf(b, "      %s\n", omittedLine(rest, "request"))
		}
	}
	writeJSONHasEvery(b, 0, "record")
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
	to := make([]string, 0, len(r.Recipients))
	for _, rec := range r.Recipients {
		if rec.Scoped {
			to = append(to, rec.participant().Handle+" in "+rec.Session)
		} else {
			to = append(to, rec.Handle+" (scope unknown)")
		}
	}
	line := clean(kindWord(m.Kind, r.Ruling)) + " · " + cleanTitle(m.Subject) + " · from " + clean(from) + " → " + clean(strings.Join(to, ", ")) + " · " + when
	return line + deadlineSuffix(kindWord(m.Kind, r.Ruling), slices.Contains(m.To, reservedHuman), r.ReplyBy, now)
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

// askTasks maps each request key to the current cards that it names.
func askTasks(columns []ColumnView) map[string][]Card {
	out := map[string][]Card{}
	for _, column := range columns {
		for _, card := range column.Cards {
			for _, t := range card.Related {
				if t.Ref.Kind == RefAMQMessage {
					out[t.Ref.ID] = append(out[t.Ref.ID], card)
				}
			}
		}
	}
	return out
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

func chip(a RosterAgent) string {
	parts := []string{a.Handle}
	if !a.ValidHandle {
		parts = append(parts, "invalid mailbox name")
	}
	if a.Human {
		parts = append(parts, "human")
	} else if a.Liveness != "" {
		parts = append(parts, a.Liveness)
	}
	switch {
	case a.CountError != "":
		parts = append(parts, "not counted: "+a.CountError)
	case !a.Counted:
		parts = append(parts, "unread not counted")
	}
	if a.UnreadCount > 0 {
		parts = append(parts, fmt.Sprintf("%d unread (oldest %s)", a.UnreadCount, age(seconds(a.OldestUnreadAgeSeconds))))
	}
	if a.DLQCount > 0 {
		parts = append(parts, strconv.Itoa(a.DLQCount)+" in DLQ")
	}
	if a.Obligations > 0 {
		parts = append(parts, fmt.Sprintf("owes %d", a.Obligations))
	}
	return strings.Join(parts, " · ")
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

// clean makes one data value safe for a terminal line: control characters,
// including newlines and escape sequences, become "?", so source text can
// neither move the cursor nor forge a line such as a command.
func clean(s string) string {
	if !hasControl(s) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if isControl(r) {
			b.WriteByte('?')
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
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
	sentLabel = regexp.MustCompile(`^[A-Za-z][\w/-]*(?: [\w/-]+){0,2}:(?:\s+|$)`)
)

// Private markers that keep a code-span semicolon and a bullet join out of
// the sentence cut.
const (
	codeSemicolon = "\x01"
	bulletJoin    = "\x02"
)

// Sentence reduces prose to one plain sentence: comments, headings, markdown
// syntax, reference-only lines and a short leading label are dropped, the text
// stops at the first sentence end, and the result is cut on a word boundary at
// SentenceLimit runes.
func Sentence(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = mdComment.ReplaceAllString(text, "")
	text = mdHeading.ReplaceAllString(text, "")
	text = mdRefLine.ReplaceAllString(text, "")
	text = mdLink.ReplaceAllString(text, "$1")
	text = mdCode.ReplaceAllStringFunc(text, func(c string) string { return strings.ReplaceAll(c, ";", codeSemicolon) })
	text = mdQuote.ReplaceAllString(text, "")
	text = mdMark.Replace(text)
	var para []string
	labelled := false
	for _, p := range strings.Split(strings.TrimSpace(text), "\n\n") {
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
		if i := strings.Index(text, sep); i >= 0 && i < end {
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

// WriteViewText uses the same section and coverage lines as the full board.
func WriteViewText(w io.Writer, m Model, view string) error {
	var b strings.Builder
	writeHeader(&b, m, needsYou(m))
	if view != "sources" && slices.ContainsFunc(m.Sources, func(s SourceView) bool {
		old := s.Status != StatusDisabled && !s.ObservedAt.IsZero() && m.GeneratedAt.Sub(s.ObservedAt) > FreshnessWindow(m.Config)
		return old || s.Partial || s.ReadFailed || s.Status == StatusDegraded || s.Status == StatusUnavailable
	}) {
		writeSourceLine(&b, m)
	}
	switch view {
	case "inbox":
		writeInbox(&b, m.Inbox, m.GeneratedAt)
	case "flow":
		writeFlow(&b, m, m.GeneratedAt)
	case "floor":
		writeFloor(&b, m, m.GeneratedAt)
	case "cost":
		writeUsage(&b, m)
	case "requests":
		writeRequests(&b, m, m.GeneratedAt)
	case "sources":
		writeSources(&b, m)
	case "next":
		writeNext(&b, m)
	default:
		return fmt.Errorf("unknown board view %q", view)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// WriteCardText prints the full text view's fact sheet for one task.
func WriteCardText(w io.Writer, m Model, c Card, redirectedFrom string) error {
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
