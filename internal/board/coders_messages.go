package board

import (
	"sort"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// CoderLastMessage is a public last-message fact, never a body.
type CoderLastMessage struct {
	Subject string `json:"subject,omitempty"`
	At      string `json:"at,omitempty"`
}

type coderMessagePair struct{ coder, lead usage.RosterKey }

// lastCoderMessages selects from an already-loaded snapshot. It never opens
// the queue or message history. A malformed timestamp makes recency unknown
// for that coder; an older, dated message must not replace that unknown.
func lastCoderMessages(messages map[string]Message, links map[usage.RosterKey]usage.RosterKey) map[usage.RosterKey]CoderLastMessage {
	pairsBySession := map[string][]coderMessagePair{}
	for coder, lead := range links {
		if coder.Session != lead.Session || coder.Handle == "" || lead.Handle == "" {
			continue
		}
		session := coder.Session
		pairsBySession[session] = append(pairsBySession[session], coderMessagePair{coder: coder, lead: lead})
	}
	keys := make([]string, 0, len(messages))
	for key := range messages {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	type selected struct {
		at   time.Time
		key  string
		last CoderLastMessage
	}
	best := map[usage.RosterKey]selected{}
	undated := map[usage.RosterKey]bool{}
	for _, key := range keys {
		message := messages[key]
		for _, pair := range pairsBySession[message.Session] {
			if message.From != pair.coder.Handle || message.Thread != coderMessageThread(pair.coder.Handle, pair.lead.Handle) || len(message.To) != 1 || message.To[0] != pair.lead.Handle {
				continue
			}
			at, err := time.Parse(time.RFC3339Nano, message.Created)
			if err != nil {
				undated[pair.coder] = true
				delete(best, pair.coder)
				continue
			}
			if undated[pair.coder] {
				continue
			}
			current, found := best[pair.coder]
			if !found || at.After(current.at) || at.Equal(current.at) && key > current.key {
				best[pair.coder] = selected{at: at, key: key, last: CoderLastMessage{Subject: message.Subject, At: message.Created}}
			}
		}
	}
	result := map[usage.RosterKey]CoderLastMessage{}
	for coder, current := range best {
		result[coder] = current.last
	}
	return result
}

// coderMessageThread is the canonical p2p thread for two base-roster handles.
func coderMessageThread(coder, lead string) string {
	if coder > lead {
		coder, lead = lead, coder
	}
	return "p2p/" + coder + "__" + lead
}
