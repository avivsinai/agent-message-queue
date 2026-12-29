package board

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func teamEvidenceFixture(t *testing.T, session string, entries ...thread.Entry) Snapshot {
	t.Helper()
	store, project := acquisitionTestStore(t)
	acq := Acquisition{ProjectID: project, Input: Input{Dir: store.BaseRoot}}
	for _, entry := range entries {
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		acq.Evidence = append(acq.Evidence, raw)
		acq.Messages = append(acq.Messages, MessageFromEntry(store.BaseRoot, store.BaseRoot, session, entry, evidenceDigest(raw)))
	}
	if err := store.Commit(context.Background(), acq); err != nil {
		t.Fatal(err)
	}
	state, err := store.ReadView(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return state
}

// teamSent is one direct message with the header amq send writes.
func teamSent(t *testing.T, from, to, threadID string, at time.Time, kind, subject, body string) format.Message {
	t.Helper()
	id, err := format.NewMessageID(at)
	if err != nil {
		t.Fatal(err)
	}
	return format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: id, From: from, To: []string{to}, Thread: threadID,
		Subject: subject, Created: at.UTC().Format(time.RFC3339Nano), Kind: kind}, Body: body}
}

// teamSentEntries delivers each message to its inbox as amq send does and
// reads the entries back with the reader behind amq thread --json, which
// the board's history source runs.
func teamSentEntries(t *testing.T, messages ...format.Message) []thread.Entry {
	t.Helper()
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	files, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = files.Close() }()
	agents := map[string][]string{}
	for _, message := range messages {
		data, err := message.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fsq.DeliverToInboxes(files, message.Header.To, message.Header.ID+".md", data); err != nil {
			t.Fatal(err)
		}
		agents[message.Header.Thread] = append(agents[message.Header.Thread], message.Header.To...)
	}
	var entries []thread.Entry
	for threadID, inboxes := range agents {
		read, err := thread.Collect(root, threadID, inboxes, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, read...)
	}
	return entries
}

func teamTestEntry(id, from, to string, at int, body string) thread.Entry {
	return thread.Entry{ID: id, Thread: teamDirectThread(from, to), From: from, To: []string{to}, Kind: "status", Body: body, Created: time.Date(2026, 12, 8, 12, at, 0, 0, time.UTC).Format(time.RFC3339Nano)}
}

func TestTeamConversationSelectsDeclaredDirectMessages(t *testing.T) {
	entries := []thread.Entry{
		teamTestEntry("01", "hub", "captain", 1, "Mission instructions"),
		teamTestEntry("02", "captain", "hub", 2, "An older report"),
		teamTestEntry("03", "captain", "hub", 3, "Ready with receipts"),
		teamTestEntry("04", "coder-1", "captain", 4, "A coding update"),
	}
	custom := teamTestEntry("05", "coder-1", "captain", 5, "A custom thread is not direct-thread evidence")
	custom.Thread = "custom-review"
	foreign := teamTestEntry("06", "captain", "hub", 6, "Another session is not this team's report")
	broadcast := teamTestEntry("07", "captain", "hub", 7, "A broadcast is not one direct recipient")
	broadcast.To = []string{"hub", "coder-1"}
	state := teamEvidenceFixture(t, "alpha", append(entries, custom, broadcast)...)
	foreignState := teamEvidenceFixture(t, "beta", foreign)
	for key, message := range foreignState.Messages {
		message.Session = "beta"
		state.Messages[key] = message
	}
	members := []teamMemberRef{{Session: "alpha", Handle: "hub", Role: "coordinator"}, {Session: "alpha", Handle: "captain", Role: "lead"}, {Session: "alpha", Handle: "coder-1", Role: "coder"}}
	got := readTeamConversation(state, "alpha", members, nil)
	if len(got.Messages) != 4 || got.LastReport == nil || got.LastReport.Text != "Ready with receipts" {
		t.Fatalf("messages = %+v, last report = %+v", got.Messages, got.LastReport)
	}
	if got.Mission == nil || got.Mission.Text != "Mission instructions" || got.MissionCut || got.MissionLabel() != "The first message from the lead," {
		t.Fatalf("derived mission = %+v, label = %q", got.Mission, got.MissionLabel())
	}
	// The page names the sender in the owner's words; the terminal keeps "the lead".
	if got.PageMissionLabel() != "The first message from the coordinator," {
		t.Fatalf("page mission label = %q", got.PageMissionLabel())
	}
	if got.Lead != "captain" || got.Coordinator != "hub" || got.LeadStatus != "recorded" || got.CoordinatorStatus != "recorded" {
		t.Fatalf("declared identities = %+v", got)
	}
	if got.BodyReadError || got.Threads[0].Read != 3 || got.Threads[1].Read != 1 {
		t.Fatalf("conversation evidence = %+v", got)
	}
	for _, message := range got.Messages {
		if strings.Contains(message.Body, "Another session") || strings.Contains(message.Body, "custom thread") || strings.Contains(message.Body, "broadcast") {
			t.Fatalf("a non-direct message entered Team: %+v", message)
		}
	}
	if got.Messages[len(got.Messages)-1].Badge != "C"+"1" {
		t.Fatalf("coder badge = %+v", got.Messages[len(got.Messages)-1])
	}
}

func TestTeamConversationChoosesEarliestOwnerOrCoordinatorMission(t *testing.T) {
	members := []teamMemberRef{{Session: "alpha", Handle: "hub", Role: "coordinator"}, {Session: "alpha", Handle: "captain", Role: "lead"}}
	for _, test := range []struct {
		name               string
		ownerAt, coordAt   int
		wantFrom, wantText string
		wantLabel          string
	}{
		{name: "owner first", ownerAt: 0, coordAt: 1, wantFrom: reservedHuman, wantText: "Owner mission", wantLabel: "The first message from you,"},
		{name: "coordinator first", ownerAt: 2, coordAt: 1, wantFrom: "hub", wantText: "Coordinator mission", wantLabel: "The first message from the lead,"},
	} {
		t.Run(test.name, func(t *testing.T) {
			owner := teamTestEntry("owner-start", "user", "captain", test.ownerAt, "Start with verified handoffs.")
			owner.Subject = "Owner mission"
			coordinator := teamTestEntry("coordinator-start", "hub", "captain", test.coordAt, "Coordinate the work.")
			coordinator.Subject = "Coordinator mission"
			state := teamEvidenceFixture(t, "alpha", owner, coordinator)
			got := readTeamConversation(state, "alpha", members, nil)
			if got.Mission == nil || got.Mission.Message.From != test.wantFrom || got.Mission.Text != test.wantText || got.MissionLabel() != test.wantLabel {
				t.Fatalf("mission = %+v, label = %q", got.Mission, got.MissionLabel())
			}
			if len(got.Messages) != 1 || got.Messages[0].ID != coordinator.ID || len(got.Threads) != 1 || got.Threads[0].Read != 1 || got.MissionCut {
				t.Fatalf("owner message changed the public message facts: %+v", got)
			}
		})
	}
}

// A team with no declared lead lists the threads between its seats, most
// recent first. Past the thread limit the oldest are cut, and the page, the
// text and the JSON say so. At the limit nothing is cut.
func TestTeamWithoutLeadKeepsItsMostRecentThreads(t *testing.T) {
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	seats := []string{"s1", "s2", "s3", "s4", "s5"}
	for _, active := range []int{teamThreadLimit, teamThreadLimit + 1} {
		t.Run(fmt.Sprintf("%d threads", active), func(t *testing.T) {
			var members []teamMemberRef
			var messages []format.Message
			for i, a := range seats {
				members = append(members, teamMemberRef{Session: "alpha", Handle: a})
				for _, b := range seats[i+1:] {
					if len(messages) < active {
						messages = append(messages, teamSent(t, a, b, "p2p/"+a+"__"+b, at.Add(time.Duration(len(messages))*time.Minute), "", "", a+" to "+b))
					}
				}
			}
			state := teamEvidenceFixture(t, "alpha", teamSentEntries(t, messages...)...)
			got := readTeamConversation(state, "alpha", members, nil)
			cut := active > teamThreadLimit
			newest := messages[active-1].Header.Thread
			oldestKept := slices.ContainsFunc(got.Threads, func(thread TeamThread) bool { return thread.ID == "p2p/s1__s2" })
			if len(got.Threads) != teamThreadLimit || got.Threads[0].ID != newest || oldestKept == cut || got.ThreadsCut != cut {
				t.Fatalf("threads of a team with no lead = %+v, cut = %v", got.Threads, got.ThreadsCut)
			}
			model := Model{TeamPage: TeamViewPage{Sessions: []TeamSessionPage{{ID: "team/alpha", Name: "alpha", Agents: []teamAgentFace{}, Conversation: got}}}}
			var page, text strings.Builder
			if err := WriteHTML(&page, model, ""); err != nil {
				t.Fatal(err)
			}
			writeTeam(&text, model.TeamPage)
			machine, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			for face, out := range map[string]string{"page": page.String(), "text": text.String()} {
				if strings.Contains(out, "Only the 6 threads with the newest messages are shown.") != cut {
					t.Errorf("the %s says that threads are cut: %v, want %v", face, !cut, cut)
				}
			}
			if strings.Contains(string(machine), `"threads_cut":true`) != cut || strings.Contains(string(machine), `"threads_cut":false`) {
				t.Errorf("conversation JSON = %s, want threads_cut only when cut", machine)
			}
		})
	}
}

// A message from a mailbox that is not a seat, on the thread id of two
// seats, does not list that thread. It does not count for the thread limit
// either, so it cannot push out a thread between seats.
func TestTeamWithoutLeadRanksOnlyMessagesBetweenSeats(t *testing.T) {
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	seats := []string{"s1", "s2", "s3", "s4", "s5"}
	var members []teamMemberRef
	var messages []format.Message
	for i, a := range seats {
		members = append(members, teamMemberRef{Session: "alpha", Handle: a})
		for _, b := range seats[i+1:] {
			if (a != "s1" || b != "s2") && len(messages) < teamThreadLimit {
				messages = append(messages, teamSent(t, a, b, "p2p/"+a+"__"+b, at.Add(time.Duration(len(messages))*time.Minute), "", "", a+" to "+b))
			}
		}
	}
	messages = append(messages, teamSent(t, "ghost", "s2", "p2p/s1__s2", at.Add(time.Hour), "", "", "Not from a seat."))
	state := teamEvidenceFixture(t, "alpha", teamSentEntries(t, messages...)...)
	got := readTeamConversation(state, "alpha", members, nil)
	listed := func(id string) bool {
		return slices.ContainsFunc(got.Threads, func(thread TeamThread) bool { return thread.ID == id })
	}
	if len(got.Threads) != teamThreadLimit || got.ThreadsCut || listed("p2p/s1__s2") || !listed("p2p/s1__s3") {
		t.Fatalf("threads of a team with no lead = %+v, cut = %v", got.Threads, got.ThreadsCut)
	}
}

// The general lead was found by its handle in any session, so a seat of
// another session with the same handle showed as the general lead.
func TestTeamConversationMatchesTheGeneralLeadInItsOwnSessionOnly(t *testing.T) {
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name, session, replyTo string
	}{
		// From the base root, amq send --session alpha stamps no reply_to.
		{name: "base root", session: "", replyTo: ""},
		// From the session central, it stamps that session.
		{name: "own session", session: "central", replyTo: "hub@central"},
	} {
		t.Run(test.name, func(t *testing.T) {
			own := teamSent(t, "hub", "captain", "p2p/captain__hub", at, "", "", "Coordinate the work.")
			own.Header.ReplyTo = test.replyTo
			other := teamSent(t, "hub", "captain", "p2p/captain__hub", at.Add(time.Minute), "", "", "Sent by the hub of another session.")
			other.Header.ReplyTo = "hub@other"
			state := teamEvidenceFixture(t, "alpha", teamSentEntries(t, own, other)...)
			members := []teamMemberRef{{Session: test.session, Handle: "hub", Role: "coordinator"}, {Session: "alpha", Handle: "captain", Role: "lead"}}
			got := readTeamConversation(state, "alpha", members, nil)
			if len(got.Messages) != 1 || got.Messages[0].ID != own.Header.ID || got.Messages[0].FromRole != "coordinator" || got.Threads[0].Read != 1 {
				t.Fatalf("messages of the general lead = %+v", got.Messages)
			}
		})
	}
}

func TestTeamConversationIgnoresCoderInstructionsForMission(t *testing.T) {
	coder := teamTestEntry("coder-start", "coder-3", "captain", 0, "Coding notes are not the Mission.")
	coordinator := teamTestEntry("coordinator-start", "hub", "captain", 1, "Coordinate the work.")
	state := teamEvidenceFixture(t, "alpha", coder, coordinator)
	members := []teamMemberRef{{Session: "alpha", Handle: "hub", Role: "coordinator"}, {Session: "alpha", Handle: "captain", Role: "lead"}, {Session: "alpha", Handle: "coder-3", Role: "coder"}}
	got := readTeamConversation(state, "alpha", members, nil)
	if got.Mission == nil || got.Mission.Message.ID != coordinator.ID || len(got.Messages) != 2 {
		t.Fatalf("a coder instruction became the Mission: %+v", got.Mission)
	}
}

func TestTeamConversationDoesNotGuessTheLeadFromItsHandle(t *testing.T) {
	entry := teamTestEntry("wrong-lead", "hub", "captain", 0, "For a handle that looks like a team lead.")
	state := teamEvidenceFixture(t, "alpha", entry)
	members := []teamMemberRef{{Session: "alpha", Handle: "hub", Role: "coordinator"}, {Session: "alpha", Handle: "captain", Role: "coder"}, {Session: "alpha", Handle: "helper", Role: "lead"}}
	got := readTeamConversation(state, "alpha", members, nil)
	if got.Lead != "helper" || got.Mission != nil {
		t.Fatalf("team lead identity = %q, mission = %+v", got.Lead, got.Mission)
	}
}

func TestTeamOwnerQuestionsExcludeAnotherSessionBeforeTheWindow(t *testing.T) {
	state := Snapshot{Messages: map[string]Message{
		"alpha-question": {Key: "alpha-question", ID: "alpha-question", From: "captain", To: []string{reservedHuman}, Session: "alpha", Kind: "question"},
		"beta-question":  {Key: "beta-question", ID: "beta-question", From: "captain", To: []string{reservedHuman}, Session: "beta", Kind: "question"},
	}}
	opened := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	tasks := []Ask{
		{Key: "alpha-question", Human: true, Kind: "question", Subject: "This team", From: Participant{Session: "alpha", Handle: "captain"}, Opened: opened},
		{Key: "beta-question", Human: true, Kind: "question", Subject: "Another session", From: Participant{Session: "beta", Handle: "captain"}, Opened: opened.Add(time.Second)},
	}
	members := []teamMemberRef{{Session: "alpha", Handle: "captain", Role: "lead"}}
	got := readTeamConversation(state, "alpha", members, tasks)
	if len(got.Questions) != 1 || got.Questions[0].ID != "alpha-question" || len(got.events) != 1 {
		t.Fatalf("another session supplied a Team question: %+v", got.Questions)
	}
}

func TestTeamMissionNamesAnOwnerThreadCutForACoordinatorMission(t *testing.T) {
	entries := make([]thread.Entry, 0, teamThreadMessages+1)
	coordinator := teamTestEntry("coordinator-start", "hub", "captain", 1, "Coordinate the work.")
	coordinator.Subject = "Coordinator mission"
	entries = append(entries, coordinator)
	for i := 0; i <= teamThreadMessages; i++ {
		entries = append(entries, teamTestEntry(fmt.Sprintf("owner-%02d", i), "user", "captain", i, fmt.Sprintf("owner-%02d", i)))
	}
	state := teamEvidenceFixture(t, "alpha", entries...)
	members := []teamMemberRef{{Session: "alpha", Handle: "hub", Role: "coordinator"}, {Session: "alpha", Handle: "captain", Role: "lead"}}
	got := readTeamConversation(state, "alpha", members, nil)
	if got.Mission == nil || got.Mission.Message.From != "hub" || !got.MissionCut || got.MissionLabel() != "The first message from the lead among the newest read," {
		t.Fatalf("mission = %+v, label = %q", got.Mission, got.MissionLabel())
	}
}

func TestTeamConversationLabelsAnOwnerMissionInsideItsWindow(t *testing.T) {
	entries := make([]thread.Entry, teamThreadMessages+1)
	for i := range entries {
		entries[i] = teamTestEntry(fmt.Sprintf("owner-%02d", i), "user", "captain", i, fmt.Sprintf("owner-%02d", i))
	}
	state := teamEvidenceFixture(t, "alpha", entries...)
	members := []teamMemberRef{{Session: "alpha", Handle: "hub", Role: "coordinator"}, {Session: "alpha", Handle: "captain", Role: "lead"}}
	got := readTeamConversation(state, "alpha", members, nil)
	if got.Mission == nil || got.Mission.Text != "owner-01" || !got.MissionCut || got.MissionLabel() != "The first message from you among the newest read," {
		t.Fatalf("bounded owner mission = %+v, label = %q", got.Mission, got.MissionLabel())
	}
	if len(got.Messages) != 0 {
		t.Fatalf("owner messages entered the public list: %+v", got.Messages)
	}
}

func TestTeamConversationAppliesTheThreadBoundBeforeReadingBodies(t *testing.T) {
	entries := make([]thread.Entry, 51)
	for i := range entries {
		entries[i] = teamTestEntry(fmt.Sprintf("%02d", i), "hub", "captain", i, fmt.Sprintf("body-%02d", i))
	}
	state := teamEvidenceFixture(t, "alpha", entries...)
	got := readTeamConversation(state, "alpha", []teamMemberRef{{Session: "alpha", Handle: "hub", Role: "coordinator"}, {Session: "alpha", Handle: "captain", Role: "lead"}}, nil)
	if len(got.Messages) != teamThreadMessages || got.Messages[0].Body != "body-01" || got.Messages[len(got.Messages)-1].Body != "body-50" {
		t.Fatalf("bounded messages = %d, first = %q, last = %q", len(got.Messages), got.Messages[0].Body, got.Messages[len(got.Messages)-1].Body)
	}
	if len(got.Threads) != 1 || got.Threads[0].Read != teamThreadMessages || !got.Threads[0].Cut {
		t.Fatalf("thread bound = %+v", got.Threads)
	}
	if got.Mission == nil || got.Mission.Text != "body-01" || !got.MissionCut || got.MissionLabel() != "The first message from the lead among the newest read," {
		t.Fatalf("bounded mission = %+v, label = %q", got.Mission, got.MissionLabel())
	}
	model := Model{TeamPage: TeamViewPage{Sessions: []TeamSessionPage{{ID: "team/alpha", Name: "alpha", Agents: []teamAgentFace{}, Conversation: got}}}}
	var page strings.Builder
	if err := WriteHTML(&page, model, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(page.String(), "Older owner questions beyond the 50-question member window are omitted.") {
		t.Fatal("separate owner-question cut text remained")
	}
	if !strings.Contains(page.String(), "Only the newest 50 messages between hub and captain are shown.") {
		t.Fatal("the cut thread has no source-specific message bound")
	}
	var text strings.Builder
	writeTeam(&text, model.TeamPage)
	if !strings.Contains(text.String(), "Only the newest 50 messages between hub and captain are shown.") {
		t.Fatal("text face has no source-specific message bound")
	}
	if got.BodyReadError || len(state.evidence.values) != teamThreadMessages {
		t.Fatalf("body reads = %d, error = %v, evidence error = %v", len(state.evidence.values), got.BodyReadError, state.EvidenceError())
	}
}

func TestTeamOwnerQuestionsShareTheirMembersWindow(t *testing.T) {
	asks := make([]Ask, 0, 53)
	state := Snapshot{Messages: map[string]Message{}}
	for i := 0; i <= teamThreadMessages; i++ {
		key := fmt.Sprintf("owner-q-%02d", i)
		state.Messages[key] = Message{ID: key, Key: key}
		asks = append(asks, Ask{Key: key, Kind: "question", Human: true, Subject: "Question " + key,
			From: Participant{Session: "alpha", Handle: "captain"}, Opened: time.Date(2026, 12, 8, 12, i, 0, 0, time.UTC)})
	}
	asks[4].OwnerReplied = true
	asks[5].Ruling = true
	asks = append(asks,
		Ask{Key: "coordinator-q", Kind: "question", Human: true, From: Participant{Session: "alpha", Handle: "hub"}},
		Ask{Key: "other-q", Kind: "question", Human: true, From: Participant{Session: "beta", Handle: "captain"}},
	)
	got := readTeamConversation(state, "alpha", []teamMemberRef{
		{Session: "alpha", Handle: "captain", Role: "lead"},
		{Session: "", Handle: "hub", Role: "coordinator"},
	}, asks)
	if !got.QuestionsCut || len(got.Questions) != teamThreadMessages || len(got.events) != teamThreadMessages {
		t.Fatalf("question window = %d entries, cut = %v", len(got.Questions), got.QuestionsCut)
	}
	if got.Questions[0].ID != "owner-q-01" || got.Questions[len(got.Questions)-1].ID != "owner-q-50" {
		t.Fatalf("retained questions = %q through %q", got.Questions[0].ID, got.Questions[len(got.Questions)-1].ID)
	}
	var page strings.Builder
	if err := WriteHTML(&page, Model{TeamPage: TeamViewPage{Sessions: []TeamSessionPage{{ID: "team/alpha", Name: "alpha", Agents: []teamAgentFace{}, Conversation: got}}}}, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(page.String(), "Older owner questions beyond the 50-question member window are omitted.") {
		t.Fatal("owner-question limit adds a second, incorrect conversation cut notice")
	}
	states := map[string]TeamOwnerQuestion{}
	for _, question := range got.Questions {
		states[question.ID] = question
		if question.FromSession != "alpha" || question.By != "captain" {
			t.Fatalf("unrelated owner question leaked in: %+v", question)
		}
	}
	if states["owner-q-04"].State != "answered" || states["owner-q-04"].Waiting {
		t.Fatalf("answered question = %+v", states["owner-q-04"])
	}
	if states["owner-q-05"].State != "auto_accepted" || states["owner-q-05"].Waiting {
		t.Fatalf("default-accepted question = %+v", states["owner-q-05"])
	}
	if got.Questions[0].State != "open" || !got.Questions[0].Waiting || got.Questions[0].Created != "2026-12-08T12:01:00Z" {
		t.Fatalf("waiting question = %+v", got.Questions[0])
	}
	if len(got.Messages) != 0 || len(got.Threads) != 1 || got.Threads[0].Read != 0 {
		t.Fatalf("questions changed message facts: %+v", got)
	}
}

func TestTeamOwnerQuestionsAllowTheBaseSessionMember(t *testing.T) {
	question := Ask{Key: "base-q", Kind: "question", Human: true, Subject: "Approve the base plan",
		From: Participant{Session: "", Handle: "captain"}, Opened: time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)}
	state := Snapshot{Messages: map[string]Message{"base-q": {ID: "base-q"}}}
	got := readTeamConversation(state, "", []teamMemberRef{{Session: "", Handle: "captain", Role: "lead"}}, []Ask{question})
	if len(got.Questions) != 1 || got.Questions[0].ID != "base-q" || got.Questions[0].Title != question.Subject {
		t.Fatalf("base-session questions = %+v", got.Questions)
	}
}

func TestTeamConversationWithholdsUnverifiableTextButKeepsMetadata(t *testing.T) {
	entry := teamTestEntry("report-1", "captain", "hub", 1, "Verified report body")
	state := teamEvidenceFixture(t, "alpha", entry)
	var key string
	for key = range state.Messages {
	}
	evidence := filepath.Join(state.evidence.store.Dir, "evidence", state.Messages[key].EvidenceHash+".json")
	if err := os.Remove(evidence); err != nil {
		t.Fatal(err)
	}
	got := readTeamConversation(state, "alpha", []teamMemberRef{{Session: "alpha", Handle: "captain", Role: "lead"}, {Session: "alpha", Handle: "hub", Role: "coordinator"}}, nil)
	if !got.BodyReadError || got.LastReport == nil || got.LastReport.Text != "Message text unavailable." {
		t.Fatalf("unavailable report = %+v, conversation error = %v", got.LastReport, got.BodyReadError)
	}
	message := got.LastReport.Message
	if message.ID != "report-1" || message.From != "captain" || !message.BodyReadError || message.Body != "" {
		t.Fatalf("unverified message = %+v", message)
	}
}

func TestTeamConversationUsesRosterWideCoordinator(t *testing.T) {
	mission := teamTestEntry("mission-global", "hub", "captain", 7, "Instructions from the base lead")
	report := teamTestEntry("report-global", "captain", "hub", 8, "The base-root lead has this report")
	state := teamEvidenceFixture(t, "alpha", mission, report)
	got := readTeamConversation(state, "alpha", []teamMemberRef{
		{Session: "alpha", Handle: "captain", Role: "lead"},
		{Session: "alpha", Handle: "coder-1", Role: "coder"},
		{Session: "", Handle: "hub", Role: "coordinator"},
	}, nil)
	if got.Mission == nil || got.Mission.Message.Body != mission.Body {
		t.Fatalf("global coordinator mission = %+v", got.Mission)
	}
	if got.Coordinator != "hub" || got.CoordinatorStatus != "recorded" || got.LastReport == nil || got.LastReport.Message.Body != report.Body {
		t.Fatalf("global coordinator conversation = %+v", got)
	}
}

func TestTeamCoordinatorIdentityIsDeclarativeAndUnique(t *testing.T) {
	state := Snapshot{Messages: map[string]Message{}}
	for _, test := range []struct {
		name, want string
		count      int
		roster     []teamMemberRef
	}{
		{name: "absent", want: "not_recorded", roster: []teamMemberRef{{Handle: "coordinator", Session: "alpha", Role: ""}}},
		{name: "ambiguous", want: "ambiguous", count: 2, roster: []teamMemberRef{{Handle: "hub", Session: "alpha", Role: "coordinator"}, {Handle: "hub", Session: "beta", Role: "coordinator"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := readTeamConversation(state, "alpha", test.roster, nil)
			if got.Coordinator != "" || got.CoordinatorStatus != test.want || got.CoordinatorCount != test.count {
				t.Fatalf("coordinator = %+v, want %s count %d", got, test.want, test.count)
			}
		})
	}
}
