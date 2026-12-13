package board

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/format"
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
		msg := s.messageEnvelope(work.Key)
		if msg.Kind == format.KindTodo && msg.ContextError == "" && m.Known != nil {
			if id, ok := msg.Context[format.TaskRefKey].(string); ok && id != "" && msg.Thread == format.DispatchThreadID(id) && m.Known[id] != "" && strings.ToLower(m.Known[id]) != "closed" {
				work.BeadID, work.BeadTitle = id, msg.Subject
			}
		}
		if work.progressKnown {
			if work.progressKey != "" {
				recipient := RequestRecipient{Session: work.Owner.Session, Handle: work.Owner.Handle, Scoped: true, DirectReplies: []string{work.progressKey}}
				work.progress = requestIndex{s: s}.resolveRecipientProgress(msg, recipient)
			}
		} else {
			if index == nil {
				x := s.requestIndexFor(memo)
				index = &x
			}
			recipient := RequestRecipient{Session: work.Owner.Session, Handle: work.Owner.Handle, Scoped: true, DirectReplies: index.directReplies(msg, work.Owner)}
			work.progress = index.resolveRecipientProgress(msg, recipient)
		}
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
				work.inspect = projectCommand(work.root, work.Owner.Session, "", []string{"amq", "thread", "--agents", work.Owner.Handle, "--id", msg.Thread, "--message-ids", ids, "--include-body"})
			}
			break
		}
	}
}

// The notice gives a copyable model swap and one hand-back line per resolved
// open bead. Unresolved requests retain the scoped inspection command.
func modelErrorNoticeBody(stopLine string, m Model, st Station) string {
	work := openWorkForSeat(m, st)
	summary := fmt.Sprintf("Open requests: %d", len(work))
	if cmd := modelErrorInspectCommand(m, st, work); cmd != "" {
		summary += "; inspect: " + cmd + " (" + projectFolderHint + ")"
	}
	if st.Session != "" && validHandle(st.Handle) {
		handback := modelErrorHandBackCommands(work, st)
		if handback != "" {
			handback += "\n"
		}
		swap := fmt.Sprintf("Model swap: %s\n", projectCommandIsolated(filepath.Join(m.BaseRoot, st.Session), st.Session, "", []string{"amq", "launch", "seat", "replace", "--session", st.Session, "--handle", st.Handle, "--model", "<working-model-id>", "--keep-conversation"}))
		return clean(stopLine) + "\n" + swap + handback + summary
	}
	return clean(stopLine) + "\n" + summary
}

func modelErrorHandBackCommands(work []openWorkAsk, st Station) string {
	var commands []string
	seen := map[string]bool{}
	for _, ask := range work {
		requester := ask.Requester
		if ask.BeadID == "" || seen[ask.BeadID] {
			continue
		}
		seen[ask.BeadID] = true
		if len(commands) == 3 {
			continue
		}
		if !validHandle(requester) || !validHandle(st.Handle) || st.Session == "" {
			continue
		}
		// ask.root is the message copy's exact session root. Pass the session
		// separately for identity verification without joining it twice.
		commands = append(commands, fmt.Sprintf("Move %s: %s", cleanTitle(ask.BeadTitle), projectCommand(ask.root, st.Session, requester, []string{"amq", "dispatch", "move", ask.BeadID, "--me", requester, "--to", "<replacement-seat>", "--reason", "model outage"})))
	}
	if len(seen) > len(commands) {
		commands = append(commands, fmt.Sprintf("+%d more: %s", len(seen)-len(commands), projectCommand(filepath.Dir(work[0].root), "", "", []string{"amq-board", "check", "--json"})))
	}
	return strings.Join(commands, "\n")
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
			return projectCommand(root, st.Session, "", []string{"amq", "thread", "open", "--owed-by", st.Handle})
		}
	}
	return projectCommand(m.BaseRoot, "", "", []string{"amq-board", "check", "--json"})
}

func modelErrorAssignments(m Model, st Station, cards map[string]*Card) string {
	var b strings.Builder
	work := openWorkForSeat(m, st)
	fmt.Fprintf(&b, " · Requests (%d)", len(work))
	for _, ask := range work {
		fmt.Fprintf(&b, " · %s (%s)", clean(publicMessageKey(ask.Key, m.labelKey)), cleanTitle(ask.Subject))
		if p := ask.progress; p != nil {
			fmt.Fprintf(&b, ", last observed status %s", clean(p.MessageID))
			if p.Summary != "" {
				fmt.Fprintf(&b, " (%s)", clean(p.Summary))
			}
		}
		if ask.inspect != "" {
			fmt.Fprintf(&b, ", inspect: %s (%s)", ask.inspect, projectFolderHint)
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
			fmt.Fprintf(&b, ", inspect: %s (%s)", projectCommand(m.BaseRoot, "", "", []string{"amq-board", "catalogue", "--task", id}), projectFolderHint)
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
		fmt.Fprintf(&b, " · More assignments may exist (%s incomplete)", strings.Join(gaps, ", "))
	}
	if ambiguous {
		b.WriteString(" · Cards assigned only by handle have unknown session ownership")
	}
	return b.String()
}
