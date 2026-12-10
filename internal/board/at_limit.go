package board

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// atLimitOpenWorkNotice keeps obligation ownership unchanged while showing
// requesters how to start a separate review or task with a live session peer.
func atLimitOpenWorkNotice(text string, m Model, limited Problem, now time.Time, sender string) string {
	var requests []openWorkAsk
	for _, ask := range m.openWork {
		if ask.Owner.Project == "" && ask.Owner.Session == limited.Session && ask.Owner.Handle == limited.Handle && (ask.Kind == "review_request" || ask.Kind == "todo") {
			requests = append(requests, ask)
		}
	}
	if len(requests) == 0 {
		return text
	}
	var peers []string
	for _, st := range m.Stations {
		if st.Session == limited.Session && st.Handle != limited.Handle && validHandle(st.Handle) && st.Wake.Live && st.State != StationLimit && st.State != StationOff {
			peers = append(peers, st.Handle)
		}
	}
	var b strings.Builder
	b.WriteString(text)
	b.WriteString("\nOpen requests; a new request does not transfer or close the original obligation:")
	commands := false
	for _, ask := range requests {
		requester := ask.Requester
		if hasControl(requester) {
			requester = "unavailable"
		}
		fmt.Fprintf(&b, "\n- %s (%s), requester %s, open %s", boundedNoticeText(ask.Subject), boundedNoticeText(ask.Thread), boundedNoticeText(requester), limitAge(now, ask.Opened))
		id := atLimitMessageID(ask.Key)
		if id == "" || !validHandle(requester) || hasControl(ask.Subject) {
			continue
		}
		if ask.Thread != "" && !strings.HasPrefix(ask.Thread, "p2p/") && !validThread(ask.Thread) {
			continue
		}
		for _, peer := range peers {
			if peer == requester || peer == sender {
				continue
			}
			args := []string{"amq", "send", "--me", requester, "--to", peer, "--kind", ask.Kind, "--refs", id, "--subject", ask.Subject}
			if ask.Thread != "" && !strings.HasPrefix(ask.Thread, "p2p/") && validThread(ask.Thread) {
				args = append(args, "--thread", ask.Thread)
			}
			args = append(args, "--body", "Please handle this as a new request; the original obligation is unchanged. Reference: "+id)
			fmt.Fprintf(&b, "\n  %s (%s)", projectCommand(ask.root, limited.Session, requester, args), projectFolderHint)
			commands = true
		}
	}
	if !commands {
		root := filepath.Join(m.BaseRoot, limited.Session)
		if filepath.IsAbs(requests[0].root) {
			root = requests[0].root
		}
		fmt.Fprintf(&b, "\nNo live same-session alternate with a valid requester route. Inspect: %s (%s)", projectCommand(root, limited.Session, "", []string{"amq", "thread", "open", "--owed-by", limited.Handle}), projectFolderHint)
	}
	return b.String()
}

func atLimitMessageID(key string) string {
	_, id, found := strings.Cut(key, "#")
	if !found || !validMessageID(id) {
		return ""
	}
	return id
}

func boundedNoticeText(text string) string {
	if text == "" {
		return "(none)"
	}
	return fmt.Sprintf("%q", cleanTitle(text))
}

func limitAge(now, opened time.Time) string {
	if opened.IsZero() {
		return "unknown age"
	}
	return age(max(now.Sub(opened), 0))
}
