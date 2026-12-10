package board

import (
	"fmt"
	"strings"
	"time"
)

// atLimitOpenWorkNotice keeps obligation ownership unchanged while showing
// requesters how to start a separate review or task with a live session peer.
func atLimitOpenWorkNotice(text string, m Model, limited Problem, now time.Time) string {
	var peers []string
	for _, st := range m.Stations {
		if st.Session != limited.Session || st.Handle == limited.Handle || !st.Wake.Live || st.State == StationLimit || st.State == StationOff {
			continue
		}
		peers = append(peers, st.Handle)
	}
	var requests []openWorkAsk
	for _, ask := range m.openWork {
		if ask.Kind != "review_request" && ask.Kind != "todo" {
			continue
		}
		if ask.Owner.Project == "" && ask.Owner.Session == limited.Session && ask.Owner.Handle == limited.Handle {
			requests = append(requests, ask)
		}
	}
	var b strings.Builder
	b.WriteString(text)
	if len(peers) == 0 {
		fmt.Fprintf(&b, "\nNo live same-session alternate. Inspect: amq thread open --owed-by %s", Quote([]string{limited.Handle}))
		return b.String()
	}
	b.WriteString("\nNew request to a live peer; this does not transfer the original obligation:")
	for _, ask := range requests {
		fmt.Fprintf(&b, "\n- %s %s, requester %s, open %s", Quote([]string{ask.Thread}), Quote([]string{ask.Subject}), Quote([]string{ask.Requester}), limitAge(now, ask.Opened))
		for _, peer := range peers {
			kind := "review request"
			if ask.Kind == "todo" {
				kind = "task"
			}
			body := fmt.Sprintf("Please handle this %s as a new request; the original requester closed its prior obligation or arranged this replacement. Reference: %s", kind, ask.Key)
			fmt.Fprintf(&b, "\n  %s", Quote([]string{"amq", "send", "--me", ask.Requester, "--to", peer, "--kind", ask.Kind, "--refs", ask.Key, "--thread", ask.Thread, "--subject", ask.Subject, "--body", body}))
		}
	}
	return b.String()
}

func limitAge(now, opened time.Time) string {
	if opened.IsZero() {
		return "unknown age"
	}
	return age(max(now.Sub(opened), 0))
}
