package board

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// Attach only the evidence needed by stopped seats. The notice projection
// omits the Requests view but reads the same direct replies as that view.
func (s Snapshot) attachStoppedSeatUpdates(m *Model, memo *RequestMemo) {
	stopped := map[Participant]bool{}
	for _, st := range m.Stations {
		if st.State == StationModelError {
			stopped[Participant{Session: st.Session, Handle: st.Handle}] = true
		}
	}
	if len(stopped) == 0 {
		return
	}
	var index *requestIndex
	for i := range m.openWork {
		work := &m.openWork[i]
		if !stopped[work.Owner] {
			continue
		}
		if index == nil {
			x := s.requestIndexFor(memo)
			index = &x
		}
		msg := s.messageEnvelope(work.Key)
		recipient := RequestRecipient{Session: work.Owner.Session, Handle: work.Owner.Handle, Scoped: true, DirectReplies: index.directReplies(msg, work.Owner)}
		work.progress = index.resolveRecipientProgress(msg, recipient)
		if !validHandle(work.Owner.Handle) {
			continue
		}
		for _, c := range msg.Copies {
			if c.Session != work.Owner.Session || !slices.Contains(c.Agents, work.Owner.Handle) || !filepath.IsAbs(c.Root) || hasControl(c.Root) {
				continue
			}
			work.root = c.Root
			if validMessageID(msg.ID) && validThread(msg.Thread) {
				ids := msg.ID
				if p := work.progress; p != nil && validMessageID(p.MessageID) {
					ids += "," + p.MessageID
				}
				work.inspect = Quote([]string{"amq", "thread", "--root", c.Root, "--agents", work.Owner.Handle, "--id", msg.Thread, "--message-ids", ids, "--include-body"})
			}
			break
		}
	}
}

// modelErrorNoticeBody keeps the floor notice to two lines: the stop line
// and the open-request count with one scoped inspect command. Check JSON
// retains the full per-request detail in Problem.Text.
func modelErrorNoticeBody(stopLine string, m Model, st Station) string {
	work := openWorkForSeat(m, st)
	summary := fmt.Sprintf("Open requests: %d", len(work))
	if cmd := modelErrorInspectCommand(m, st, work); cmd != "" {
		summary += "; inspect: " + cmd
	}
	return clean(stopLine) + "\n" + summary
}

func modelErrorInspectCommand(m Model, st Station, work []openWorkAsk) string {
	if validHandle(st.Handle) {
		root := ""
		unique := len(work) > 0
		for _, ask := range work {
			if !filepath.IsAbs(ask.root) || hasControl(ask.root) {
				unique = false
				break
			}
			if root == "" {
				root = ask.root
			} else if root != ask.root {
				unique = false
				break
			}
		}
		if unique && root != "" {
			return Quote([]string{"amq", "thread", "open", "--root", root, "--owed-by", st.Handle})
		}
	}
	cmd := Quote([]string{"amq-board", "check", "--json"})
	if filepath.IsAbs(m.Dir) && !hasControl(m.Dir) {
		return fmt.Sprintf("(cd %s && %s)", Quote([]string{m.Dir}), cmd)
	}
	return cmd
}

func modelErrorAssignments(m Model, st Station, cards map[string]*Card) string {
	var b strings.Builder
	work := openWorkForSeat(m, st)
	fmt.Fprintf(&b, " · Known open requests (%d)", len(work))
	for _, ask := range work {
		fmt.Fprintf(&b, " · %s (%s)", clean(ask.Key), cleanTitle(ask.Subject))
		if p := ask.progress; p != nil {
			fmt.Fprintf(&b, ", last observed status %s", clean(p.MessageID))
			if p.Summary != "" {
				fmt.Fprintf(&b, " (%s)", clean(p.Summary))
			}
		}
		if ask.inspect != "" {
			fmt.Fprintf(&b, ", inspect: %s", ask.inspect)
		} else {
			b.WriteString(", request inspection unavailable")
		}
	}
	complete := func(name string) bool {
		return slices.ContainsFunc(m.Sources, func(src SourceView) bool {
			return src.Name == name && src.Status == StatusOK && !src.ReadFailed && !src.Partial && !src.Coverage.Partial()
		})
	}
	ambiguous := false
	for _, id := range st.Now {
		c := cards[id]
		if c == nil {
			continue
		}
		if (st.HandleSessions > 0 || !complete("amq")) && !slices.ContainsFunc(c.Owners, func(o Owner) bool { return o.Kind == OwnerAgent && o.Session == st.Session && o.Handle == st.Handle }) {
			ambiguous = true
			continue
		}
		fmt.Fprintf(&b, " · Assigned card %s (%s)", clean(id), cleanTitle(c.Title))
		if id != "" && !hasControl(id) && filepath.IsAbs(m.Dir) && !hasControl(m.Dir) {
			fmt.Fprintf(&b, ", inspect: (cd %s && %s)", Quote([]string{m.Dir}), Quote([]string{"amq-board", "catalogue", "--task", id}))
		}
	}
	var gaps []string
	sources := []string{"amq-history", "amq", "beads"}
	for _, src := range m.Sources {
		if src.Status != StatusDisabled && len(src.Feeds) > 0 && !slices.Contains(sources, src.Name) {
			sources = append(sources, src.Name)
		}
	}
	for _, name := range sources {
		if !complete(name) {
			gaps = append(gaps, name)
		}
	}
	if len(gaps) > 0 {
		fmt.Fprintf(&b, " · Additional assignments unknown (incomplete %s coverage)", strings.Join(gaps, ", "))
	}
	if ambiguous {
		b.WriteString(" · Cards assigned only by handle have unknown session ownership")
	}
	return b.String()
}
