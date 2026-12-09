package board

import (
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	teamThreadLimit       = 6
	teamThreadMessages    = 50
	teamMessageRunesLimit = 4096
	teamCollapsedRunes    = 700
)

// teamMemberRef carries declared identity only. Role is never derived from a
// handle, harness, presence claim, or mailbox owner.
type teamMemberRef struct {
	Session string
	Handle  string
	Role    string
}

// TeamThread is one canonical direct-message read between declared members.
type TeamThread struct {
	ID      string   `json:"id"`
	Between []string `json:"between"`
	Read    int      `json:"read"`
	Cut     bool     `json:"cut"`
}

// TeamChatMessage contains only fields rendered by the reference view. Body
// is verified evidence selected after the thread bounds are applied.
type TeamChatMessage struct {
	ID                string   `json:"id"`
	From              string   `json:"from"`
	FromRole          string   `json:"from_role"`
	To                []string `json:"to"`
	Subject           string   `json:"subject"`
	Kind              string   `json:"kind"`
	Created           string   `json:"created"`
	Body              string   `json:"body"`
	BodyCut           bool     `json:"cut"`
	BodyReadError     bool     `json:"body_read_error,omitempty"`
	Badge, BadgeClass string   `json:"-"`
}

// TeamQuote is the compact report shown beside the conversation.
type TeamQuote struct {
	Message TeamChatMessage `json:"message"`
	Text    string          `json:"text"`
}

// TeamConversation holds bounded, direct, same-session messages. Coordinator
// states distinguish missing and ambiguous declared general-lead identities.
type TeamConversation struct {
	Messages          []TeamChatMessage `json:"messages"`
	Threads           []TeamThread      `json:"threads"`
	LastReport        *TeamQuote        `json:"last_report,omitempty"`
	Lead              string            `json:"team_lead"`
	LeadStatus        string            `json:"team_lead_status"`
	LeadCount         int               `json:"team_lead_count"`
	Coordinator       string            `json:"coordinator"`
	CoordinatorStatus string            `json:"coordinator_status"`
	CoordinatorCount  int               `json:"coordinator_count"`
	BodyReadError     bool              `json:"body_read_error,omitempty"`
	members           map[string]teamMemberRef
}

type teamMessageCandidate struct {
	message Message
	at      time.Time
	validAt bool
}

func readTeamConversation(s Snapshot, session string, roster []teamMemberRef) TeamConversation {
	if s.evidence != nil {
		// Optional text failures are represented on this view's messages.
		// Do not turn them into an error for unrelated views sharing the
		// message source in this projection.
		evidence := *s.evidence
		s.evidence = &evidence
	}
	out := TeamConversation{Messages: []TeamChatMessage{}, Threads: []TeamThread{}, LeadStatus: "not_recorded", CoordinatorStatus: "not_recorded", members: make(map[string]teamMemberRef)}
	var members []teamMemberRef
	var coordinators []teamMemberRef
	seen := make(map[[2]string]bool)
	for _, member := range roster {
		key := [2]string{member.Session, member.Handle}
		if member.Handle == "" || seen[key] {
			continue
		}
		seen[key] = true
		if member.Role == "coordinator" {
			coordinators = append(coordinators, member)
		}
		if member.Session == session {
			members = append(members, member)
			out.members[member.Handle] = member
		}
	}
	out.CoordinatorCount = len(coordinators)
	if len(coordinators) == 1 {
		out.Coordinator = coordinators[0].Handle
		out.CoordinatorStatus = "recorded"
	} else if len(coordinators) > 1 {
		out.CoordinatorStatus = "ambiguous"
	}
	coordinator := ""
	if len(coordinators) == 1 {
		// The general lead is roster-wide and may sit in the base root. Its
		// messages must still have direct evidence in this team's session.
		coordinator = coordinators[0].Handle
		out.members[coordinator] = coordinators[0]
	}
	var lead string
	var coders []string
	for _, member := range members {
		if member.Role == "lead" {
			out.LeadCount++
			lead = member.Handle
		}
	}
	if out.LeadCount != 1 {
		lead = ""
		if out.LeadCount > 1 {
			out.LeadStatus = "ambiguous"
		}
	} else {
		out.LeadStatus = "recorded"
	}
	out.Lead = lead
	for _, member := range members {
		if member.Session == session && member.Role == "coder" {
			coders = append(coders, member.Handle)
		}
	}
	var pairs [][2]string
	if coordinator != "" {
		pairs = append(pairs, [2]string{coordinator, lead})
	}
	for _, coder := range coders {
		pairs = append(pairs, [2]string{lead, coder})
	}
	if coordinator != "" {
		for _, coder := range coders {
			pairs = append(pairs, [2]string{coordinator, coder})
		}
	}
	pairs = teamUniquePairs(pairs)
	if len(pairs) > teamThreadLimit {
		pairs = pairs[:teamThreadLimit]
	}
	wanted := make(map[string]bool)
	for _, pair := range pairs {
		wanted[teamDirectThread(pair[0], pair[1])] = true
		out.Threads = append(out.Threads, TeamThread{ID: teamDirectThread(pair[0], pair[1]), Between: []string{pair[0], pair[1]}})
	}
	var candidates []teamMessageCandidate
	for key, message := range s.Messages {
		if !teamMessageInSession(message, session) || out.members[message.From].Handle == "" || !wanted[message.Thread] || len(message.To) != 1 || out.members[message.To[0]].Handle == "" {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, message.Created)
		message.Key = key
		candidates = append(candidates, teamMessageCandidate{message: message, at: at, validAt: err == nil})
	}
	sort.Slice(candidates, func(i, j int) bool { return teamMessageBefore(candidates[i], candidates[j]) })
	for i := range out.Threads {
		thread := &out.Threads[i]
		var selected []teamMessageCandidate
		for _, candidate := range candidates {
			if candidate.message.Thread == thread.ID {
				selected = append(selected, candidate)
			}
		}
		if len(selected) > teamThreadMessages {
			selected = selected[len(selected)-teamThreadMessages:]
			thread.Cut = true
		}
		thread.Read = len(selected)
		for _, candidate := range selected {
			verified, ok := s.verifiedMessageStatus(candidate.message.Key)
			if !ok {
				out.BodyReadError = true
				unavailable := candidate.message
				unavailable.Body = ""
				message := teamChatMessage(unavailable, out.members[candidate.message.From])
				message.BodyReadError = true
				out.Messages = append(out.Messages, message)
				continue
			}
			message := teamChatMessage(verified, out.members[candidate.message.From])
			out.Messages = append(out.Messages, message)
		}
	}
	sort.SliceStable(out.Messages, func(i, j int) bool {
		a, aerr := time.Parse(time.RFC3339Nano, out.Messages[i].Created)
		b, berr := time.Parse(time.RFC3339Nano, out.Messages[j].Created)
		if aerr == nil && berr == nil && !a.Equal(b) {
			return a.Before(b)
		}
		if out.Messages[i].Created != out.Messages[j].Created {
			return out.Messages[i].Created < out.Messages[j].Created
		}
		return out.Messages[i].ID < out.Messages[j].ID
	})
	if lead != "" && coordinator != "" {
		for i := len(out.Messages) - 1; i >= 0; i-- {
			message := out.Messages[i]
			if message.From == lead && len(message.To) == 1 && message.To[0] == coordinator {
				out.LastReport = &TeamQuote{Message: message, Text: teamQuoteText(message)}
				break
			}
		}
	}
	return out
}

func teamMessageInSession(message Message, session string) bool {
	if message.Session == session {
		return true
	}
	for _, copy := range message.Copies {
		if copy.Session == session {
			return true
		}
	}
	return false
}

func teamUniquePairs(input [][2]string) [][2]string {
	var output [][2]string
	seen := make(map[[2]string]bool)
	for _, pair := range input {
		if pair[0] == "" || pair[1] == "" || pair[0] == pair[1] {
			continue
		}
		key := [2]string{pair[0], pair[1]}
		if key[0] > key[1] {
			key[0], key[1] = key[1], key[0]
		}
		if !seen[key] {
			seen[key] = true
			output = append(output, pair)
		}
	}
	return output
}

func teamDirectThread(a, b string) string {
	a, b = strings.ToLower(a), strings.ToLower(b)
	if a > b {
		a, b = b, a
	}
	return "p2p/" + a + "__" + b
}

func teamMessageBefore(a, b teamMessageCandidate) bool {
	if a.validAt && b.validAt && !a.at.Equal(b.at) {
		return a.at.Before(b.at)
	}
	if a.message.Created != b.message.Created {
		return a.message.Created < b.message.Created
	}
	if a.message.ID != b.message.ID {
		return a.message.ID < b.message.ID
	}
	return a.message.Key < b.message.Key
}

func teamChatMessage(message Message, member teamMemberRef) TeamChatMessage {
	body, cut := teamClipRunes(message.Body, teamMessageRunesLimit)
	subject, _ := teamClipRunes(message.Subject, 200)
	kind, _ := teamClipRunes(message.Kind, 40)
	out := TeamChatMessage{ID: message.ID, From: message.From, FromRole: member.Role, To: append([]string(nil), message.To...), Subject: teamMaskText(subject), Kind: kind, Created: message.Created, Body: teamMaskText(body), BodyCut: cut}
	switch member.Role {
	case "lead":
		out.Badge, out.BadgeClass = "TL", "team_lead"
	case "coordinator":
		out.Badge, out.BadgeClass = "L", "lead"
	case "coder":
		out.Badge, out.BadgeClass = "C", "coder"
		if len(message.From) > 0 && message.From[len(message.From)-1] >= '0' && message.From[len(message.From)-1] <= '9' {
			start := len(message.From) - 1
			if start > 0 && message.From[start-1] >= '0' && message.From[start-1] <= '9' {
				start--
			}
			out.Badge += message.From[start:]
		}
	default:
		out.Badge, out.BadgeClass = "?", "other"
	}
	return out
}

func teamClipRunes(text string, limit int) (string, bool) {
	if utf8.RuneCountInString(text) <= limit {
		return text, false
	}
	prefix := string([]rune(text)[:limit])
	if end := strings.LastIndexFunc(prefix, unicode.IsSpace); end > 0 {
		prefix = strings.TrimRightFunc(prefix[:end], unicode.IsSpace)
	}
	return prefix, true
}

func teamQuoteText(message TeamChatMessage) string {
	if title := clean(message.Subject); title != "" {
		return title
	}
	body := []rune(clean(message.Body))
	if len(body) > 160 {
		body = append(body[:159], '…')
	}
	if len(body) > 0 {
		return string(body)
	}
	if message.BodyReadError {
		return "Message text unavailable."
	}
	return "(no text)"
}

func (message TeamChatMessage) Long() bool {
	return utf8.RuneCountInString(message.Body) > teamCollapsedRunes || strings.Count(message.Body, "\n") >= 10
}

func (message TeamChatMessage) KindLabel() string {
	return strings.ReplaceAll(clean(message.Kind), "_", " ")
}

func (message TeamChatMessage) When() string {
	at, err := time.Parse(time.RFC3339Nano, message.Created)
	if err != nil {
		return "time not recorded"
	}
	return at.Local().Format("2 Jan 15:04")
}
