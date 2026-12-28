package board

import (
	"cmp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/picture"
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

// teamCoder applies the declared member rule. Role labels are never inferred
// from handles; an empty role is presented explicitly as unknown.
func teamCoder(role string) bool {
	return role != "" && role != "lead" && role != "coordinator" && role != "consultant"
}

// TeamOwnerQuestion reuses one existing owner ask without another read.
// Exact sender attribution is required; a shared handle is not sufficient.
type TeamOwnerQuestion struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	By          string `json:"by"`
	FromSession string `json:"from_session"`
	State       string `json:"state"`
	Created     string `json:"created"`
	StateLabel  string `json:"-"`
	Waiting     bool   `json:"-"`
	key         string
}

// TeamTimelineEntry merges messages and attributed owner questions for the
// page. The JSON face exposes the source records separately, without copying
// every message body a second time.
type TeamTimelineEntry struct {
	Message  *TeamChatMessage
	Question *TeamOwnerQuestion
	created  string
	id       string
	at       time.Time
	validAt  bool
}

// TeamConversation holds bounded direct messages and exactly attributed
// owner questions. Coordinator states distinguish missing and ambiguous
// declared general-lead identities. ThreadsCut says a team with no declared
// lead has more threads with messages than the thread limit.
type TeamConversation struct {
	Messages          []TeamChatMessage   `json:"messages"`
	Threads           []TeamThread        `json:"threads"`
	Mission           *TeamQuote          `json:"mission,omitempty"`
	MissionCut        bool                `json:"mission_cut"`
	LastReport        *TeamQuote          `json:"last_report,omitempty"`
	Lead              string              `json:"team_lead"`
	LeadStatus        string              `json:"team_lead_status"`
	LeadCount         int                 `json:"team_lead_count"`
	Coordinator       string              `json:"coordinator"`
	CoordinatorStatus string              `json:"coordinator_status"`
	CoordinatorCount  int                 `json:"coordinator_count"`
	BodyReadError     bool                `json:"body_read_error,omitempty"`
	WaitingForOwner   bool                `json:"waiting_for_owner,omitempty"`
	Questions         []TeamOwnerQuestion `json:"questions"`
	QuestionsCut      bool                `json:"questions_cut"`
	ThreadsCut        bool                `json:"threads_cut,omitempty"`
	waiting           []TeamOwnerQuestion
	// reviews are the review requests that wait for the owner. Only the page
	// counts them; the JSON and text keep waiting to questions.
	reviews         []TeamOwnerQuestion
	members         map[[2]string]teamMemberRef
	events          []TeamTimelineEntry
	missionMessages []TeamChatMessage
	missionOwnerCut bool
	// pageMission is the mission the page shows for a team without one
	// lead. Mission, in the JSON and text, needs one recorded lead.
	pageMission *TeamQuote
}

type teamMessageCandidate struct {
	message      Message
	question     *TeamOwnerQuestion
	ownerMission bool
	at           time.Time
	validAt      bool
}

func readTeamConversation(s Snapshot, session string, roster []teamMemberRef, asks []Ask) TeamConversation {
	if s.evidence != nil {
		// Optional text failures are represented on this view's messages.
		// Do not turn them into an error for unrelated views sharing the
		// message source in this projection.
		evidence := *s.evidence
		s.evidence = &evidence
	}
	out := TeamConversation{Messages: []TeamChatMessage{}, Threads: []TeamThread{}, Questions: []TeamOwnerQuestion{}, LeadStatus: "not_recorded", CoordinatorStatus: "not_recorded", members: make(map[[2]string]teamMemberRef)}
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
			out.members[[2]string{member.Session, member.Handle}] = member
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
	var coordinatorMember teamMemberRef
	if len(coordinators) == 1 {
		// The general lead is roster-wide and may sit in the base root. Its
		// messages must still have direct evidence in this team's session.
		coordinatorMember = coordinators[0]
		coordinator = coordinatorMember.Handle
	}
	memberFor := func(session, handle string) teamMemberRef {
		if member, ok := out.members[[2]string{session, handle}]; ok {
			return member
		}
		if handle == coordinator {
			return coordinatorMember
		}
		return teamMemberRef{}
	}
	// seatMessage is a direct message between two seats of this team. AMQ
	// stamps reply_to (handle@session) on a send from another session and
	// reply_project on a send from another project. Such a sender can have
	// the handle of a seat here, so its seat is looked up in its own session.
	seatMessage := func(message Message) bool {
		if !teamMessageInSession(message, session) || len(message.To) != 1 || message.FromProject != "" || message.ReplyProject != "" {
			return false
		}
		from := message.Session
		_, routed, isRouted := strings.Cut(message.ReplyTo, "@")
		if isRouted {
			from = routed
		}
		// memberFor finds the general lead by its handle in any session. A
		// routed sender is the general lead only from the lead's own session.
		sender := memberFor(from, message.From)
		return sender.Handle != "" && (!isRouted || sender.Session == from) && memberFor(message.Session, message.To[0]).Handle != ""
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
		if member.Session == session && teamCoder(member.Role) {
			coders = append(coders, member.Handle)
		}
	}
	var pairs [][2]string
	if coordinator != "" {
		pairs = append(pairs, [2]string{coordinator, lead})
	}
	if lead != "" {
		for _, coder := range coders {
			pairs = append(pairs, [2]string{lead, coder})
		}
	}
	if coordinator != "" {
		for _, coder := range coders {
			pairs = append(pairs, [2]string{coordinator, coder})
		}
	}
	pairs = teamUniquePairs(pairs)
	if out.LeadCount == 0 {
		active := s.teamSeatPairs(coordinator, members, seatMessage)
		out.ThreadsCut = len(active) > teamThreadLimit
		pairs = teamUniquePairs(append(active, pairs...))
	}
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
		if !teamMessageInSession(message, session) || len(message.To) != 1 {
			continue
		}
		ownerMission := lead != "" && message.From == reservedHuman && message.To[0] == lead && message.Thread == teamDirectThread(message.From, lead)
		if !ownerMission && (!wanted[message.Thread] || !seatMessage(message)) {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, message.Created)
		message.Key = key
		candidates = append(candidates, teamMessageCandidate{message: message, ownerMission: ownerMission, at: at, validAt: err == nil})
	}
	ownerReplies := ownerReplyIndex(s.Messages)
	for _, ask := range asks {
		member := memberFor(ask.From.Session, ask.From.Handle)
		// In a team with no declared lead, a seat with no declared role shows
		// its questions too. No role is inferred for it.
		roleless := out.LeadCount == 0 && member.Handle != "" && member.Role == ""
		timelineMember := member.Role == "lead" || member.Role == "consultant" || teamCoder(member.Role) || roleless
		if member.Session != ask.From.Session || (!timelineMember && member.Role != "coordinator") {
			continue
		}
		question, review, ok := teamOwnerAsk(s, ownerReplies, ask)
		if !ok {
			continue
		}
		if review {
			if question.Waiting {
				out.reviews = append(out.reviews, question)
			}
			continue
		}
		if question.Waiting {
			out.waiting = append(out.waiting, question)
		}
		if !timelineMember {
			continue
		}
		out.WaitingForOwner = out.WaitingForOwner || question.Waiting
		candidates = append(candidates, teamMessageCandidate{
			message:  Message{Key: ask.Key, Session: ask.From.Session, Thread: teamDirectThread(ask.From.Handle, reservedHuman)},
			question: &question, at: ask.Opened, validAt: !ask.Opened.IsZero(),
		})
	}
	sort.Slice(candidates, func(i, j int) bool { return teamMessageBefore(candidates[i], candidates[j]) })
	threadIDs := make([]string, 0, len(out.Threads))
	threadFaces := make(map[string]*TeamThread)
	for i := range out.Threads {
		threadIDs = append(threadIDs, out.Threads[i].ID)
		threadFaces[out.Threads[i].ID] = &out.Threads[i]
	}
	for _, candidate := range candidates {
		id := candidate.message.Thread
		if (candidate.question != nil || candidate.ownerMission) && candidate.message.Thread != "" {
			if _, exists := threadFaces[id]; !exists {
				threadFaces[id] = nil
				threadIDs = append(threadIDs, id)
			}
		}
	}
	for _, id := range threadIDs {
		thread := threadFaces[id]
		var selected []teamMessageCandidate
		for _, candidate := range candidates {
			if candidate.message.Thread == id {
				selected = append(selected, candidate)
			}
		}
		if len(selected) > teamThreadMessages {
			for _, candidate := range selected[:len(selected)-teamThreadMessages] {
				if candidate.question != nil {
					out.QuestionsCut = true
				}
				if candidate.ownerMission {
					out.missionOwnerCut = true
				}
			}
			selected = selected[len(selected)-teamThreadMessages:]
			if thread != nil {
				thread.Cut = true
			}
		}
		if thread != nil {
			thread.Read = len(selected)
		}
		for _, candidate := range selected {
			if candidate.question != nil {
				question := *candidate.question
				out.Questions = append(out.Questions, question)
				out.events = append(out.events, TeamTimelineEntry{Question: &question, created: question.Created, id: question.ID, at: candidate.at, validAt: candidate.validAt})
				continue
			}
			verified, ok := s.verifiedMessageStatus(candidate.message.Key)
			if !ok {
				out.BodyReadError = true
				candidate.message.Body = ""
			} else {
				candidate.message = verified
			}
			message := teamChatMessage(candidate.message, memberFor(candidate.message.Session, candidate.message.From))
			message.BodyReadError = !ok
			out.missionMessages = append(out.missionMessages, message)
			if candidate.ownerMission {
				continue
			}
			out.Messages = append(out.Messages, message)
			out.events = append(out.events, TeamTimelineEntry{Message: &message, created: message.Created, id: message.ID, at: candidate.at, validAt: candidate.validAt})
		}
	}
	sortTeamChatMessages(out.Messages)
	sortTeamChatMessages(out.missionMessages)
	sort.SliceStable(out.events, func(i, j int) bool {
		a, b := out.events[i], out.events[j]
		if a.validAt && b.validAt && !a.at.Equal(b.at) {
			return a.at.Before(b.at)
		}
		if a.created != b.created {
			return a.created < b.created
		}
		return a.id < b.id
	})
	if lead != "" {
		for _, message := range out.missionMessages {
			if (message.From == coordinator || message.From == reservedHuman) && len(message.To) == 1 && message.To[0] == lead {
				out.Mission = &TeamQuote{Message: message, Text: teamQuoteText(message)}
				out.MissionCut = out.missionOwnerCut || out.threadCut(lead, coordinator)
				break
			}
		}
	}
	if lead == "" {
		out.pageMission = s.missionWithoutLead(session, coordinator, out.members, memberFor)
	}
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

// missionWithoutLead is the first direct message the coordinator or the
// owner sent to one of the leads of a team with more than one lead. A message
// to a coder or a consultant is not a mission, so a team with no lead has
// none.
func (s Snapshot) missionWithoutLead(session, coordinator string, members map[[2]string]teamMemberRef, memberFor func(session, handle string) teamMemberRef) *TeamQuote {
	var first *teamMessageCandidate
	for key, message := range s.Messages {
		if !teamMessageInSession(message, session) || len(message.To) != 1 || message.From != reservedHuman && (coordinator == "" || message.From != coordinator) {
			continue
		}
		seat, ok := members[[2]string{session, message.To[0]}]
		if !ok || seat.Role != "lead" || message.Thread != teamDirectThread(message.From, seat.Handle) {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, message.Created)
		message.Key = key
		candidate := teamMessageCandidate{message: message, at: at, validAt: err == nil}
		if first == nil || teamMessageBefore(candidate, *first) {
			first = &candidate
		}
	}
	if first == nil {
		return nil
	}
	message, ok := s.verifiedMessageStatus(first.message.Key)
	if !ok {
		message = first.message
		message.Body = ""
	}
	chat := teamChatMessage(message, memberFor(message.Session, message.From))
	chat.BodyReadError = !ok
	return &TeamQuote{Message: chat, Text: teamQuoteText(chat)}
}

func sortTeamChatMessages(messages []TeamChatMessage) {
	sort.SliceStable(messages, func(i, j int) bool {
		a, aerr := time.Parse(time.RFC3339Nano, messages[i].Created)
		b, berr := time.Parse(time.RFC3339Nano, messages[j].Created)
		if aerr == nil && berr == nil && !a.Equal(b) {
			return a.Before(b)
		}
		if messages[i].Created != messages[j].Created {
			return messages[i].Created < messages[j].Created
		}
		return messages[i].ID < messages[j].ID
	})
}

// teamOwnerAsk reads an ask as a question or a review request to the owner.
// ok is false for any other ask, and for an ask from another project.
func teamOwnerAsk(s Snapshot, ownerReplies map[string][]Message, ask Ask) (question TeamOwnerQuestion, review, ok bool) {
	review = ask.Kind == format.KindReviewRequest
	if !ask.Human || ask.Kind != "question" && !review || ask.From.Project != "" {
		return TeamOwnerQuestion{}, false, false
	}
	envelope := s.messageEnvelope(ask.Key)
	question = readTeamOwnerQuestion(envelope, ask)
	if reply, found := latestOwnerReply(ownerReplies[envelope.ID]); !review && found && slices.Contains(reply.Labels, "discuss") {
		question.State, question.StateLabel, question.Waiting = "discuss", "Marked to discuss", true
	}
	return question, review, true
}

// teamOwnerAsks are the questions and the review requests that wait for the
// owner, from every seat. The Teams List gives them to a seat that no chart
// team shows.
func teamOwnerAsks(s Snapshot, asks []Ask) (waiting, reviews []TeamOwnerQuestion) {
	if s.evidence != nil {
		// As in readTeamConversation: a failed optional read stays out of
		// the other views.
		evidence := *s.evidence
		s.evidence = &evidence
	}
	ownerReplies := ownerReplyIndex(s.Messages)
	for _, ask := range asks {
		question, review, ok := teamOwnerAsk(s, ownerReplies, ask)
		switch {
		case !ok || !question.Waiting:
		case review:
			reviews = append(reviews, question)
		default:
			waiting = append(waiting, question)
		}
	}
	return waiting, reviews
}

func readTeamOwnerQuestion(message Message, ask Ask) TeamOwnerQuestion {
	title, _ := teamClipRunes(ask.Subject, 200)
	title = teamMaskText(title)
	if title == "" {
		title = "Question from " + ask.From.Handle
	}
	state, label, waiting := "open", "Waits for you", true
	if ask.OwnerReplied {
		state, label, waiting = "answered", "Answered", false
	} else if ask.Ruling {
		state, label, waiting = "auto_accepted", "Accepted by default", false
	}
	created := ""
	if !ask.Opened.IsZero() {
		created = ask.Opened.Format(time.RFC3339Nano)
	}
	return TeamOwnerQuestion{
		ID: message.ID, Title: title, By: ask.From.Handle, FromSession: ask.From.Session,
		State: state, StateLabel: label, Waiting: waiting, Created: created, key: ask.Key,
	}
}

func (conversation TeamConversation) waitingFor(session, handle string) []TeamOwnerQuestion {
	return seatAsks(conversation.waiting, session, handle)
}

func (conversation TeamConversation) reviewsFor(session, handle string) []TeamOwnerQuestion {
	return seatAsks(conversation.reviews, session, handle)
}

func seatAsks(asks []TeamOwnerQuestion, session, handle string) []TeamOwnerQuestion {
	var out []TeamOwnerQuestion
	for _, ask := range asks {
		if ask.FromSession == session && ask.By == handle {
			out = append(out, ask)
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

// teamSeatPairs gives a team with no declared lead the direct threads
// between any two of its seats and the general lead. Only pairs with a
// message between seats are kept, most recent first. No role is inferred.
func (s Snapshot) teamSeatPairs(coordinator string, members []teamMemberRef, seatMessage func(Message) bool) [][2]string {
	latest := make(map[string]time.Time)
	for _, message := range s.Messages {
		if !seatMessage(message) {
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, message.Created)
		if last, seen := latest[message.Thread]; !seen || at.After(last) {
			latest[message.Thread] = at
		}
	}
	handles := []string{coordinator}
	for _, member := range members {
		handles = append(handles, member.Handle)
	}
	var pairs [][2]string
	for i, a := range handles {
		for _, b := range handles[i+1:] {
			if _, seen := latest[teamDirectThread(a, b)]; seen {
				pairs = append(pairs, [2]string{a, b})
			}
		}
	}
	pairs = teamUniquePairs(pairs)
	slices.SortStableFunc(pairs, func(a, b [2]string) int {
		return latest[teamDirectThread(b[0], b[1])].Compare(latest[teamDirectThread(a[0], a[1])])
	})
	return pairs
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
	body, cut := teamClipRunes(picture.RedactBody(message.Body), teamMessageRunesLimit)
	subject, _ := teamClipRunes(message.Subject, 200)
	kind, _ := teamClipRunes(message.Kind, 40)
	out := TeamChatMessage{ID: message.ID, From: message.From, FromRole: member.Role, To: append([]string(nil), message.To...), Subject: teamMaskText(subject), Kind: kind, Created: message.Created, Body: teamMaskText(body), BodyCut: cut}
	switch member.Role {
	case "lead":
		out.Badge, out.BadgeClass = "TL", "team_lead"
	case "coordinator":
		out.Badge, out.BadgeClass = "L", "lead"
	default:
		if teamCoder(member.Role) {
			out.Badge, out.BadgeClass = "C", "coder"
		} else {
			out.Badge, out.BadgeClass = "?", "other"
		}
	}
	if out.BadgeClass == "coder" {
		if len(message.From) > 0 && message.From[len(message.From)-1] >= '0' && message.From[len(message.From)-1] <= '9' {
			start := len(message.From) - 1
			if start > 0 && message.From[start-1] >= '0' && message.From[start-1] <= '9' {
				start--
			}
			out.Badge += message.From[start:]
		}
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
		body = body[:160]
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

// MissionLabel distinguishes the first instruction from the first in a
// truncated read window.
func (c TeamConversation) MissionLabel() string { return c.missionLabel("the lead") }

// PageMissionLabel is MissionLabel in the page's words.
func (c TeamConversation) PageMissionLabel() string { return c.missionLabel("the coordinator") }

func (c TeamConversation) missionLabel(sender string) string {
	if mission := cmp.Or(c.Mission, c.pageMission); mission != nil && mission.Message.From == reservedHuman {
		sender = "you"
	}
	if c.MissionCut {
		return "The first message from " + sender + " among the newest read,"
	}
	return "The first message from " + sender + ","
}

func (c TeamConversation) threadCut(a, b string) bool {
	thread := teamDirectThread(a, b)
	for _, candidate := range c.Threads {
		if candidate.ID == thread && candidate.Cut {
			return true
		}
	}
	return false
}

func (message TeamChatMessage) KindLabel() string {
	return strings.ReplaceAll(clean(message.Kind), "_", " ")
}

func (question TeamOwnerQuestion) When() string {
	return teamMessageTime(question.Created)
}

func (message TeamChatMessage) When() string {
	return teamMessageTime(message.Created)
}

func teamMessageTime(created string) string {
	at, err := time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return "time not recorded"
	}
	return at.Local().Format("3:04 PM")
}
