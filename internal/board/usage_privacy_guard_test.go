package board

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"
	"unsafe"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/passkey"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

const nativeMarkerSuffix = "--native-fixture-marker"

// Task-detail JSON is the one approved full-repository-path face. Other
// public faces may expose only its repository label.
const nativeModelTaskRepoPath = "ModelHistory.Tasks[0].Repo"

func nativeFaceRenderers(model Model, snapshots ...Snapshot) map[string]func() ([]byte, error) {
	faces := map[string]func() ([]byte, error){
		"model/json": func() ([]byte, error) { return json.Marshal(model) },
		"page-model": func() ([]byte, error) { return json.Marshal(buildPageModel(model)) },
		"html": func() ([]byte, error) {
			var out strings.Builder
			err := WriteHTML(&out, model, "fixture")
			return []byte(out.String()), err
		},
		"pane": func() ([]byte, error) { return PaneJSON(model) },
		"check": func() ([]byte, error) {
			problems, err := Check(model, DefaultConfig(), model.GeneratedAt)
			if err != nil {
				return nil, err
			}
			publicProblems := slices.Clone(problems)
			for i := range publicProblems {
				publicProblems[i].Request = publicMessageKey(publicProblems[i].Request, testLabelKey)
			}
			return json.Marshal(publicProblems)
		},
	}
	if len(snapshots) > 0 {
		snapshot := snapshots[0]
		faces["catalogue/json"] = func() ([]byte, error) { return json.Marshal(snapshot.Catalogue()) }
	}
	for _, view := range boardViews {
		view := view
		faces[view.ID+"/json"] = func() ([]byte, error) { return json.Marshal(view.JSONFields(model)) }
		faces[view.ID+"/text"] = func() ([]byte, error) {
			var out strings.Builder
			err := view.WriteText(&out, model)
			return []byte(out.String()), err
		}
		if view.ID == "models" {
			faces["models/html"] = func() ([]byte, error) {
				var out strings.Builder
				err := writePage(&out, model, buildPage(model, "fixture"), viewRegistry{view}, pageTemplate())
				return []byte(out.String()), err
			}
		}
	}
	faces["overview/text"] = func() ([]byte, error) {
		var out strings.Builder
		err := WriteTextWithNotice(&out, model, "")
		return []byte(out.String()), err
	}
	live := &Live{
		WriteToken: "fixture-write-authority", Ctx: context.Background(),
		Now:  func() time.Time { return model.GeneratedAt },
		Logf: func(string, ...any) {},
		Load: func() (FileConfig, []string) { return FileConfig{Board: DefaultConfig()}, nil },
		Build: func(context.Context, FileConfig) Model {
			return model
		},
	}
	if !live.Refresh(context.Background()) {
		panic("native-face fixture refresh did not run")
	}
	handler := live.Handler("fixture-read-token", "board.example")
	for route, name := range map[string]string{"": "served/html", "model.json": "served/model-json", "pane.json": "served/pane-json"} {
		faces[name] = func() ([]byte, error) {
			req := httptest.NewRequest(http.MethodGet, "http://board.example/fixture-read-token/"+route, nil)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			if response.Code != http.StatusOK {
				return nil, fmt.Errorf("%s: HTTP %d", route, response.Code)
			}
			return response.Body.Bytes(), nil
		}
	}

	// The Usage view is registered as cost. Render each selector window in
	// both CLI faces; HTML already includes the complete Cost face above.
	for _, window := range []string{"5h", "7d", "30d", "all"} {
		window := window
		faces["cost/"+window+"/json"] = func() ([]byte, error) {
			return json.Marshal(costViewFields(WithMachineHistoryWindow(model, window)))
		}
		faces["cost/"+window+"/text"] = func() ([]byte, error) {
			var out strings.Builder
			writeUsage(&out, WithMachineHistoryWindow(model, window))
			return []byte(out.String()), nil
		}
		faces["cost/"+window+"/html"] = func() ([]byte, error) {
			var out strings.Builder
			err := WriteHTML(&out, WithMachineHistoryWindow(model, window), "fixture")
			return []byte(out.String()), err
		}
	}
	return faces
}

// fixtureToolApprovalSet includes every state and both queue and native
// pending requests. The native session is also planted in stored/private
// bindings; only allowed public facts may survive the board projection.
func fixtureToolApprovalSet() *ToolApprovals {
	at := time.Date(2026, time.December, 10, 2, 0, 0, 0, time.UTC)
	states := []actiongate.Status{actiongate.Pending, actiongate.Approved, actiongate.Denied, actiongate.Expired, actiongate.Spent, actiongate.Pending}
	records := make([]actiongate.Request, 0, len(states))
	for i, state := range states {
		native := i%2 == 1
		record := actiongate.Request{
			ID: fmt.Sprintf("g-%032x", i+1), Status: state,
			Actor: "fixture-seat", HarnessSession: fixtureNativeSessionID, Harness: "claude",
			Action: "merge", Target: "fixture-target", RequestedAt: at, ExpiresAt: at.Add(time.Hour),
			ToolCallID: fixtureNativeSessionID + "-tool-call", ToolDigest: fixtureNativeSessionID + "-digest",
			DialogBinding: fixtureNativeSessionID,
		}
		if native {
			record.Actor = actiongate.NativeActor
			record.HarnessSession = fixtureNativeSessionID
		} else {
			record.BaseRoot = "/fixture/queue"
			record.QueueSession = "fixture-coop"
		}
		if state == actiongate.Approved || state == actiongate.Denied {
			decided := at.Add(time.Minute)
			record.DecidedAt = &decided
			record.EvidenceChannel = "board"
		}
		if state == actiongate.Spent {
			spent := at.Add(2 * time.Minute)
			record.SpentAt = &spent
		}
		records = append(records, record)
	}
	projected := toolApprovalsFromState(records)
	for i := range projected {
		if projected[i].Actor == actiongate.NativeActor {
			projected[i].Route = &ToolApprovalRoute{Path: "/fixture/native/" + fixtureNativeSessionID + ".root", RootID: "fixture-native-root"}
		} else {
			projected[i].Route = &ToolApprovalRoute{Path: "/fixture/queue", RootID: "fixture-queue-root",
				Scope: actiongate.RootScope{BaseRoot: "/fixture/queue", QueueSession: "fixture-coop"}}
		}
	}
	set := ReadToolApprovals(func(time.Time) ([]ToolApproval, error) { return projected, nil }, at)
	set.OutsideBoard = 2
	return set
}

func nativeOwnerAuditMarkerFaces(marked map[string]bool) map[string]func() ([]byte, error) {
	audit := markNativeStrings(reflect.ValueOf(OwnerAudit{}), "OwnerAudit", marked).Interface().(OwnerAudit)
	batch := OwnerAuditBatch{
		Version: 1, Task: "demo-1", ReviewedEvent: ownerAuditMessageID(1), Session: "owner",
		Findings: []OwnerAuditBatchFinding{{Index: 0, Severity: "med", Miss: "X2", InBrief: true, Summary: "The failed read path is untested."}},
		root:     "/fixture/base/owner",
		review:   &Message{Root: "/fixture/base/owner", Namespace: "/fixture/base", Subject: "private review title", Body: "private review prose " + fixtureNativeSessionID},
	}
	batch = markNativeStrings(reflect.ValueOf(batch), "OwnerAuditBatch", marked).Interface().(OwnerAuditBatch)
	question := markNativeStrings(reflect.ValueOf(NewOwnerAuditQuestion(batch)), "OwnerAuditQuestion", marked).Interface().(OwnerAuditQuestion)
	item := OwnerItem{ID: "owner-audit", Kind: "question", Title: "Owner review audit", Audit: &batch}
	model := Model{Inbox: Inbox{Items: []OwnerItem{item}}, Config: DefaultConfig(), Version: "fixture", GeneratedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	// The unexported source pointer survives the public projection. Check its
	// evidence explicitly because reflection cannot plant markers in it.
	guard := func(name string, render func() ([]byte, error)) func() ([]byte, error) {
		return func() ([]byte, error) {
			data, err := render()
			if err != nil {
				return nil, err
			}
			for _, private := range []string{"/fixture/base", "private review title", "private review prose", fixtureNativeSessionID} {
				if bytes.Contains(data, []byte(private)) {
					return nil, fmt.Errorf("%s exposed private review evidence", name)
				}
			}
			return data, nil
		}
	}
	return map[string]func() ([]byte, error){
		"retro-owner-audits/json":      func() ([]byte, error) { return json.Marshal([]OwnerAudit{audit}) },
		"retro-owner-audit-batch/json": guard("owner-audit batch JSON", func() ([]byte, error) { return json.Marshal(question) }),
		"inbox-owner-audit/json":       guard("owner-audit inbox JSON", func() ([]byte, error) { return json.Marshal(item) }),
		"inbox-owner-audit/html": guard("owner-audit inbox HTML", func() ([]byte, error) {
			var out strings.Builder
			err := WriteHTML(&out, model, "fixture")
			return []byte(out.String()), err
		}),
	}
}

// The generic markers cannot reach an owner question: they rewrite the user
// recipient and the context keys. Plant markers in one valid triage block and
// project it through the real Inbox path.
func nativeInboxTriageMarkerFaces(t *testing.T, marked map[string]bool) map[string]func() ([]byte, error) {
	mark := func(path string) string {
		marked[path] = true
		return path + nativeMarkerSuffix
	}
	ask := requestMessage("triage", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
	ask.Context = map[string]any{format.TriageKey: map[string]any{
		"look_for": mark("InboxTriage.LookFor"),
		"links":    []any{map[string]any{"label": mark("InboxTriage.Label"), "url": "https://example.com/" + mark("InboxTriage.URL")}},
	}}
	model := requestSnapshot(ask).Project(DefaultConfig(), requestNow, "fixture")
	if len(model.Inbox.Items) != 1 || model.Inbox.Items[0].LookFor == "" {
		t.Fatalf("triage marker fixture did not project: %+v", model.Inbox.Items)
	}
	return map[string]func() ([]byte, error){
		"inbox-triage/json": func() ([]byte, error) { return json.Marshal(model.Inbox) },
		"inbox-triage/html": func() ([]byte, error) {
			var out strings.Builder
			err := WriteHTML(&out, model, "fixture")
			return []byte(out.String()), err
		},
	}
}

// Dialog privacy review: cards reuse only these reviewed OwnerItem
// fields. The full DialogItem, request digest and binding stay server-only.
func nativeDialogMarkerFaces(marked map[string]bool) map[string]func() ([]byte, error) {
	mark := func(path string) string {
		marked[path] = true
		return path + nativeMarkerSuffix
	}
	req := dialog.Request{ID: dialog.NewID(), Harness: "claude", Kind: dialog.HistoryKindQuestion, FreeText: true, QuestionCount: 1, Session: fixtureNativeSessionID,
		Text: mark("OwnerItem.Title") + "\n" + mark("OwnerItem.Summary"), OpenedAt: time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC),
		Options: []dialog.Option{{N: 1, Label: mark("OwnerItem.Options[0].Label")}}}
	generated := req.OpenedAt.Add(10 * time.Minute)
	model := Model{GeneratedAt: generated, PublishedAt: generated, Config: DefaultConfig(), Version: "fixture"}
	AttachDialogs(&model, []DialogItem{{ID: req.ID, Binding: "/private/binding", Request: req, Digest: "sha256:private-dialog-digest"}})
	if len(model.Inbox.Items) != 1 {
		panic("dialog privacy fixture did not project one card")
	}
	item := &model.Inbox.Items[0]
	item.ID, item.Kind = mark("OwnerItem.ID"), mark("OwnerItem.Kind")
	item.From = mark("OwnerItem.From")
	item.NoAnswer = mark("OwnerItem.NoAnswer")
	faces := nativeFaceRenderers(model)
	out := make(map[string]func() ([]byte, error), len(faces))
	for name, render := range faces {
		out["dialog/"+name] = render
	}
	return out
}

// nativePageOnlyMarkerFaces marks the page-only fields that the main fixture
// leaves empty: the mission of a team with two leads and the read command
// that drains the owner's base-root mail. Both come from the production
// builders; only their strings are marked.
func nativePageOnlyMarkerFaces(t *testing.T, marked map[string]bool) map[string]func() ([]byte, error) {
	t.Helper()
	now := requestNow
	seat := func(handle, role string) RosterAgent {
		return RosterAgent{RosterEntry: RosterEntry{Session: "duo", Handle: handle, Role: role}}
	}
	mission := Message{Key: "m1", ID: "m1", Session: "duo", From: "hub", To: []string{"duo-b"}, Thread: teamDirectThread("hub", "duo-b"),
		Body: "Port the queue.", Created: now.Add(-time.Hour).Format(time.RFC3339)}
	base := requestMessage("base", "status", "p2p/lead__user", "lead", []string{reservedHuman}, "", now.Add(-time.Hour))
	base.Root, base.Copies[0].Root = "/base", "/base"
	s := requestSnapshot(base, mission)
	s.BaseRoot = "/base"
	s.Input.Results[0].Result.AMQ.Gates = []Gate{{Session: "", OpenCount: 1, OldestAgeSeconds: time.Hour.Seconds()}}
	m := s.Project(DefaultConfig(), now, "fixture")
	m.GeneratedAt, m.PublishedAt = now, now
	m.Roster = []RosterSession{{Session: "", Agents: []RosterAgent{{RosterEntry: RosterEntry{Handle: "hub", Role: "coordinator"}}}},
		{Session: "duo", Agents: []RosterAgent{seat("duo-a", "lead"), seat("duo-b", "lead"), seat("duo-1", "coder")}}}
	s.fillTeam(&m)
	missions := 0
	for i := range m.TeamPage.Sessions {
		if quote := m.TeamPage.Sessions[i].Conversation.pageMission; quote != nil {
			marked := markNativeStrings(reflect.ValueOf(quote).Elem(), "TeamConversation.pageMission", marked, true).Interface().(TeamQuote)
			m.TeamPage.Sessions[i].Conversation.pageMission = &marked
			missions++
		}
	}
	reads := 0
	for i := range m.Inbox.Mail {
		if read := m.Inbox.Mail[i].pageRead; read != nil {
			marked := markNativeStrings(reflect.ValueOf(read).Elem(), "OwnerMail.pageRead", marked, true).Interface().(Action)
			m.Inbox.Mail[i].pageRead = &marked
			reads++
		}
	}
	if missions != 1 || reads != 1 {
		t.Fatalf("page-only fixture built %d missions and %d read commands, want one each", missions, reads)
	}
	faces := nativeFaceRenderers(m)
	out := make(map[string]func() ([]byte, error), len(faces))
	for name, render := range faces {
		out["page-only/"+name] = render
	}
	return out
}

func nativeCoderRemovalMarkerFaces(marked map[string]bool) map[string]func() ([]byte, error) {
	_ = markNativeStrings(reflect.ValueOf(OwnerModelChange{}), "CoderRemovalJournal", marked)
	_ = markNativeStrings(reflect.ValueOf(OwnerModelReplacement{}), "ModelReplacementJournal", marked)
	evidence := markNativeStrings(reflect.ValueOf(CoderRemovalEvidence{}), "CoderRemovalEvidence", marked).Interface().(CoderRemovalEvidence)
	return map[string]func() ([]byte, error){
		"coder-removal-context/json": func() ([]byte, error) {
			return json.Marshal(map[string]any{"coder_removal": evidence})
		},
	}
}

// markNativeStrings clones every reachable value while planting a unique
// marker in strings, string slices and string map keys. A future exported
// string field is marked without editing the fixture. Unexported page-only
// fields (pageFrom, pageRepo, pageModel ...) hold the words only the page
// shows, so they are marked too. Binary and time values remain bytes rather
// than being treated as identifiers. With keepEmpty, redacted empty strings
// stay empty so their visibility is tested correctly.
func markNativeStrings(value reflect.Value, path string, marked map[string]bool, keepEmpty ...bool) reflect.Value {
	switch value.Kind() {
	case reflect.Pointer:
		if value.IsNil() {
			return value
		}
		out := reflect.New(value.Type().Elem())
		out.Elem().Set(markNativeStrings(value.Elem(), path, marked, keepEmpty...))
		return out
	case reflect.Interface:
		if value.IsNil() {
			return value
		}
		out := reflect.New(value.Type()).Elem()
		out.Set(markNativeStrings(value.Elem(), path, marked, keepEmpty...))
		return out
	case reflect.Struct:
		if value.Type() == reflect.TypeOf(time.Time{}) {
			return value
		}
		out := reflect.New(value.Type()).Elem()
		out.Set(value)
		for i := range value.NumField() {
			field, name := out.Field(i), value.Type().Field(i).Name
			if !field.CanSet() {
				if !pageOnlyField(name) {
					continue
				}
				field = reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem()
			}
			field.Set(markNativeStrings(field, path+"."+name, marked, keepEmpty...))
		}
		return out
	case reflect.String:
		marked[path] = true
		if len(keepEmpty) == 1 && keepEmpty[0] && value.String() == "" {
			return value
		}
		out := reflect.New(value.Type()).Elem()
		out.SetString(path + nativeMarkerSuffix)
		return out
	case reflect.Slice:
		if value.IsNil() || value.Type().Elem().Kind() == reflect.Uint8 {
			return value
		}
		out := reflect.MakeSlice(value.Type(), value.Len(), value.Len())
		for i := range value.Len() {
			out.Index(i).Set(markNativeStrings(value.Index(i), fmt.Sprintf("%s[%d]", path, i), marked, keepEmpty...))
		}
		return out
	case reflect.Array:
		out := reflect.New(value.Type()).Elem()
		for i := range value.Len() {
			out.Index(i).Set(markNativeStrings(value.Index(i), fmt.Sprintf("%s[%d]", path, i), marked, keepEmpty...))
		}
		return out
	case reflect.Map:
		if value.IsNil() {
			return value
		}
		out := reflect.MakeMapWithSize(value.Type(), value.Len())
		iter := value.MapRange()
		for iter.Next() {
			key := iter.Key()
			keyPath, valuePath := path, path
			if key.Kind() == reflect.String {
				keyPath = path + ".mapKey[" + strconv.Quote(key.String()) + "]"
				valuePath = path + ".value[" + strconv.Quote(key.String()) + "]"
			} else if key.CanInterface() {
				keyPath = fmt.Sprintf("%s.mapKey[%v]", path, key.Interface())
				valuePath = fmt.Sprintf("%s.value[%v]", path, key.Interface())
			}
			out.SetMapIndex(
				markNativeStrings(key, keyPath, marked, keepEmpty...),
				markNativeStrings(iter.Value(), valuePath, marked, keepEmpty...),
			)
		}
		return out
	default:
		return value
	}
}

// pageOnlyField reports an unexported field that holds the page's own words,
// named page followed by a capital letter.
func pageOnlyField(name string) bool {
	return len(name) > len("page") && strings.HasPrefix(name, "page") && unicode.IsUpper(rune(name[len("page")]))
}

func nativeCoderServedFaces(t *testing.T, model Model) map[string]func() ([]byte, error) {
	t.Helper()
	const token, host = "fixture-route-token", "board.fixture:4444"
	var html strings.Builder
	if err := writeLiveHTML(&html, model, token, ""); err != nil {
		t.Fatalf("render live model HTML: %v", err)
	}
	if !strings.Contains(html.String(), "Ask the coordinator to read this thread to you.") {
		t.Fatal("served HTML fixture does not contain the model-request thread instruction")
	}
	pane, err := PaneJSON(model)
	if err != nil {
		t.Fatal(err)
	}
	handler := (&Live{model: model, page: []byte(html.String()), paneJSON: pane, windowViews: map[string]liveView{}}).Handler(token, host)
	faces := map[string]func() ([]byte, error){}
	for _, path := range []string{"/", "/model.json"} {
		path := path
		faces["model-change-serve"+path] = func() ([]byte, error) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://"+host+"/"+token+path, nil))
			if response.Code != http.StatusOK {
				return nil, fmt.Errorf("served %s: HTTP %d: %s", path, response.Code, response.Body.String())
			}
			return response.Body.Bytes(), nil
		}
	}
	return faces
}

// nativeRetroReviewFaces adds the opt-in report to the shared reflection
// guard. Reports are computed from valid typed evidence before strings are
// marked, just as the Team and model-history public projections are prepared.
func nativeRetroReviewFaces(t *testing.T, snapshot *Snapshot, marked map[string]bool) map[string]func() ([]byte, error) {
	t.Helper()
	state, created := modelHistoryFixture(t)
	for _, cycle := range []struct {
		name string
		at   int
		sha  string
	}{
		{name: "previous", at: 10, sha: strings.Repeat("a", 40)},
		{name: "current", at: 60, sha: strings.Repeat("b", 40)},
	} {
		task := "task-" + cycle.name
		modelHistoryEvent(t, &state, created, "delivery-"+cycle.name, "alpha", "alpha-1", "handoff", cycle.at,
			modelHistoryDelivery(task, cycle.sha, "S"), "task:"+task)
		modelHistoryEvent(t, &state, created, "review-"+cycle.name, "alpha", "alpha-lead", "review_response", cycle.at+1,
			modelHistoryReview(task, "pass", 1, false))
	}
	until := created.Add(90 * time.Minute)
	report, err := state.RetroReviewReport(created, until)
	if err != nil {
		t.Fatal(err)
	}
	current, err := state.RetroReviewReport(created.Add(45*time.Minute), until)
	if err != nil {
		t.Fatal(err)
	}
	previous, err := state.RetroReviewReport(created, created.Add(45*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if !report.Window.Covered || len(report.Seats) != 1 || report.Seats[0].N != 2 ||
		len(current.Seats) != 1 || current.Seats[0].N != 1 || current.Seats[0].LeadModel == "" ||
		len(previous.Seats) != 1 || previous.Seats[0].N != 1 {
		t.Fatalf("typed native-review fixture is not fully populated: %+v %+v %+v", report, current, previous)
	}
	view := state.Retro(created, until, DefaultConfig())
	view.Reviews = &report
	comparison := state.RetroComparison(created, until, DefaultConfig())
	comparison.Current.Reviews = &current
	comparison.Previous.Reviews = &previous
	markedView := markNativeStrings(reflect.ValueOf(view), "Retro.View", marked).Interface().(RetroView)
	markedComparison := markNativeStrings(reflect.ValueOf(comparison), "Retro.Comparison", marked).Interface().(RetroComparison)
	markAskRoutes := func(path string) []RetroAskRouteSeat {
		routes := []RetroAskRouteSeat{{Session: "fixture-session", Handle: "fixture-seat", Binding: "fixture-binding"}}
		return markNativeStrings(reflect.ValueOf(routes), path, marked).Interface().([]RetroAskRouteSeat)
	}
	askRoutes := markAskRoutes("Retro.AskRoutes")
	currentAskRoutes := markAskRoutes("Retro.Comparison.CurrentAskRoutes")
	previousAskRoutes := markAskRoutes("Retro.Comparison.PreviousAskRoutes")

	// Keep native identifiers and message prose in the typed source supplied
	// to the ordinary reflection pass. Generic fixture keys keep the golden
	// stable; no real transcript or team-record path is serialized.
	if snapshot.Messages == nil {
		snapshot.Messages = map[string]Message{}
	}
	for _, message := range state.Messages {
		message.Root = "/fixture/base"
		message.Namespace = "/fixture/base"
		message.Key = message.Root + "#" + message.ID
		message.Thread = fixtureNativeTranscriptPath()
		message.Body = "unstructured native review prose " + fixtureNativeSessionID
		snapshot.Messages[message.Key] = message
	}
	return map[string]func() ([]byte, error){
		"retro/reviews/json": func() ([]byte, error) { return json.Marshal(markedView) },
		"retro/reviews/text": func() ([]byte, error) {
			var out strings.Builder
			err := WriteRetroReviewText(&out, *markedView.Reviews)
			return []byte(out.String()), err
		},
		"retro/ask-routes/json": func() ([]byte, error) { return json.Marshal(askRoutes) },
		"retro/comparison-ask-routes/json": func() ([]byte, error) {
			return json.Marshal(struct {
				Current  []RetroAskRouteSeat `json:"current_ask_routes"`
				Previous []RetroAskRouteSeat `json:"previous_ask_routes"`
			}{Current: currentAskRoutes, Previous: previousAskRoutes})
		},
		"retro/comparison-reviews/json": func() ([]byte, error) { return json.Marshal(markedComparison) },
		"retro/comparison-reviews/text": func() ([]byte, error) {
			var out strings.Builder
			if err := state.WriteRetroComparison(&out, markedComparison, "14d"); err != nil {
				return nil, err
			}
			if err := WriteRetroReviewText(&out, *markedComparison.Current.Reviews); err != nil {
				return nil, err
			}
			if err := WriteRetroReviewText(&out, *markedComparison.Previous.Reviews); err != nil {
				return nil, err
			}
			return []byte(out.String()), nil
		},
	}
}

// The golden file is the reviewed public/private classification of every
// planted marker. The valid evidence-flow regression remains separate: this
// forward-looking guard also rejects an unclassified field that is dropped.
// All-string markers can invalidate source joins and states, so valid native
// source shapes get their own planted-ID projection test as well.
func nativeFaceContains(data []byte, marker string) bool {
	if bytes.Contains(data, []byte(marker)) || bytes.Contains(data, []byte(html.EscapeString(marker))) {
		return true
	}
	encoded, err := json.Marshal(marker)
	return err == nil && len(encoded) >= 2 && bytes.Contains(data, encoded[1:len(encoded)-1])
}

type nativeMarkerGolden struct {
	Version int             `json:"version"`
	Paths   map[string]bool `json:"paths"`
}

// addNativeMarkerTaskContainers is the synthetic field-enumeration fixture.
// All-string marking invalidates its joins. Valid source-shaped records and
// planted native IDs are checked separately by the container projection test.
func addNativeMarkerTaskContainers(t *testing.T, snapshot *Snapshot) {
	t.Helper()
	items := []Item{
		{Namespace: "/fixture/codex", Source: "codex-goals", Ref: Ref{Kind: "codex-goal", ID: "119f0000-0000-4000-8000-000000000001"}, Container: "019f0000-0000-7000-8000-000000000001", Title: "fixture Codex goal", State: StateActive, Structural: true},
		{Namespace: "/fixture/claude", Source: "claude-tasks", Ref: Ref{Kind: "claude-task", ID: "1"}, Container: "fixture-private-list-7598", Title: "fixture Claude task", State: StateActive, Structural: true},
	}
	for i, item := range items {
		alias := item.Source + ":" + item.Namespace + ":" + item.Ref.ID
		id := fmt.Sprintf("task-%032x", i+1)
		// These synthetic records exercise marker enumeration through public
		// redirects. Real native aliases remain in private facts under a stable
		// task ID, and valid source-shaped projections are tested separately.
		snapshot.Tasks[id] = Task{ID: id, Title: item.Title, Fact: item, Authority: alias, Aliases: []string{alias}, RedirectTo: "task-canonical"}
		snapshot.Facts[alias] = AliasFact{Alias: alias, Fact: item, ObservedAt: snapshot.PublishedAt}
	}
}

func nativeStatusFaces(t *testing.T, snapshot Snapshot, valid Model, marked map[string]bool) map[string]func() ([]byte, error) {
	t.Helper()
	if _, err := SelectView(t.Context(), "status", snapshot, &valid, false); err != nil {
		t.Fatalf("prepare Status privacy fixture: %v", err)
	}
	valid.Unreleased = []UnreleasedSummary{
		{Repo: "fixture/public-repo", Count: 1, Release: "v1.2.3"},
		{Repo: "avivsinai/agent-message-queue", Count: 1, Release: "v1.2.3"},
	}
	valid.Historical = []Card{{Items: []Item{{Source: "github", Ref: Ref{Kind: RefForge, ID: "avivsinai/agent-message-queue#1"}, Evidence: []Evidence{
		{Field: "type", Value: ForgePullRequest},
		{Field: "mergedAt", Value: valid.GeneratedAt.Add(-time.Hour).Format(time.RFC3339)},
		{Field: "latest_release", Value: "v1.2.3@" + valid.GeneratedAt.Add(-time.Minute).Format(time.RFC3339)},
	}}}}}
	valid.Version = "0.1.0"
	status := statusForModel(valid)
	if len(status.Teams) != 1 || len(status.Teams[0].Agents) != 2 || status.Teams[0].Agents[0].Activity == nil || status.Teams[0].Agents[1].Activity == nil || len(status.Seats) == 0 || len(status.LeadTurns) == 0 {
		t.Fatalf("Status fixture is not populated: %+v", status)
	}
	// Status exposes a projection, not the marked Snapshot structure. Golden
	// coverage marks that projection; the direct gate check keeps real values.
	var statusJSON any = status
	if marked != nil {
		statusJSON = markNativeStrings(reflect.ValueOf(status), "Snapshot.Status", marked, true).Interface()
		activity := markNativeStrings(reflect.ValueOf(valid.Stations[0].HookActivity).Elem(), "Snapshot.Input.Results[0].Result.Roster[0].HookActivity", marked, true).Interface().(presence.HookActivity)
		valid.Stations[0].HookActivity = &activity
	}
	var html strings.Builder
	if err := WriteHTML(&html, valid, "fixture"); err != nil {
		t.Fatalf("render Status privacy HTML: %v", err)
	}
	if !strings.Contains(html.String(), `id="health"`) || !strings.Contains(html.String(), `>fixture-coop-1<`) {
		t.Fatal("Status HTML privacy fixture is missing its seat")
	}
	pane, err := PaneJSON(valid)
	if err != nil {
		t.Fatalf("render Status privacy pane: %v", err)
	}
	faces := map[string]func() ([]byte, error){
		"status/json": func() ([]byte, error) { return json.Marshal(statusJSON) },
		"status/text": func() ([]byte, error) {
			var out strings.Builder
			writeStatus(&out, valid)
			return []byte(out.String()), nil
		},
		"status/html": func() ([]byte, error) { return []byte(html.String()), nil },
	}
	const token, host = "fixture-route-token", "board.fixture:4444"
	handler := (&Live{model: valid, page: []byte(html.String()), paneJSON: pane, windowViews: map[string]liveView{}}).Handler(token, host)
	for _, path := range []string{"/", "/model.json", "/pane.json"} {
		path := path
		faces["serve"+path] = func() ([]byte, error) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://"+host+"/"+token+path, nil))
			if response.Code != http.StatusOK {
				return nil, fmt.Errorf("served %s: HTTP %d: %s", path, response.Code, response.Body.String())
			}
			return response.Body.Bytes(), nil
		}
	}
	return faces
}

func TestNativeFieldMarkersMatchReviewedVisibility(t *testing.T) {
	snapshot := fixtureNativeTeamSnapshot(t)
	awayCreated := snapshot.PublishedAt.Add(-time.Hour)
	snapshot.AwayPeriods = []AwayPeriod{{StartedAt: awayCreated, Until: snapshot.PublishedAt.Add(-30 * time.Minute)}}
	validSnapshot := snapshot.acquisitionCopy()
	awayDecision := awayDecision("privacy-away-decision", awayCreated)
	validSnapshot.Messages[awayDecision.Key] = awayDecision
	validSnapshot.evidence = nil
	validAway := validSnapshot.Project(DefaultConfig(), snapshot.PublishedAt, "fixture")
	if len(validAway.Inbox.Decided) != 1 || !validAway.Inbox.Decided[0].Away {
		t.Fatalf("away privacy fixture did not project its decision: %+v", validAway.Inbox.Decided)
	}
	if err := validSnapshot.FillModel(t.Context(), &validAway, false); err != nil {
		t.Fatal(err)
	}
	awayJSON, err := json.Marshal(validAway.Inbox)
	if err != nil {
		t.Fatal(err)
	}
	var awayHTML strings.Builder
	if err := WriteHTML(&awayHTML, validAway, ""); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(awayJSON, []byte("/base#privacy-away-decision")) || strings.Contains(awayHTML.String(), "/base#privacy-away-decision") {
		t.Fatal("away decision exposed its private message key")
	}
	addNativeMarkerTaskContainers(t, &snapshot)
	marked := map[string]bool{}
	retroFaces := nativeRetroReviewFaces(t, &snapshot, marked)
	unboundResult := Result{UnboundClaudeLists: []ClaudeUnboundList{{Home: "/fixture/private-claude", List: "fixture-private-list"}}}
	_ = markNativeStrings(reflect.ValueOf(&unboundResult).Elem(), "Snapshot.Input.Results[0].Result", marked)
	changed := markNativeStrings(reflect.ValueOf(&snapshot).Elem(), "Snapshot", marked)
	if !changed.CanInterface() {
		t.Fatal("root marker value is not addressable")
	}
	markedSnapshot := publicErrorSnapshot(changed.Interface().(Snapshot)) // simulate the Store load boundary
	model := markedSnapshot.Project(DefaultConfig(), snapshot.PublishedAt, "fixture")
	// Start from a fully populated retained-history fixture. Plant a native
	// session ID, then mark every source string before the public projection.
	historyModel, historyView := machineHistoryFixtureModel(t)
	historyView.Merge.Buckets[0].Session = fixtureNativeSessionID
	historyView.Merge.Buckets[0].Cwd = "/fixture/private/history"
	history := markNativeStrings(reflect.ValueOf(&historyView).Elem(),
		"Snapshot.MachineHistoryData", marked).Interface().(usage.HistoryViewSnapshot)
	// A native directory basename must stay an opaque container reference.
	// The field-shaped suffix lets the reflection golden identify its source.
	for i := range history.Merge.Buckets {
		field := fmt.Sprintf("Snapshot.MachineHistoryData.Merge.Buckets[%d].Cwd", i)
		history.Merge.Buckets[i].Cwd = "/fixture/019f0000-0000-7000-8000-000000000001-" + field + nativeMarkerSuffix
	}
	model.Roster = historyModel.Roster
	model = WithMachineHistorySnapshot(model, &history)
	// Mark the complete public projection too. Window renders below still
	// project it from the marked raw document, so both paths are exercised.
	model.MachineHistory = markNativeStrings(reflect.ValueOf(model.MachineHistory),
		"Snapshot.MachineHistory", marked).Interface().(*MachineHistory)
	// Global string markers invalidate source facts used during projection.
	// Build Team from a valid model first, then marker it without turning empty
	// redacted fields back into values. A raw session ID would become a marker.
	teamModel := snapshot.Project(DefaultConfig(), snapshot.PublishedAt, "fixture")
	prepareNativeTeam(t, snapshot, &teamModel)
	teamModel.TeamPage.ExecStoreReadError = "record"
	model.TeamPage = markNativeStrings(reflect.ValueOf(&teamModel.TeamPage).Elem(), "Snapshot.TeamPage", marked, true).Interface().(TeamViewPage)
	// The page says "no signal" for a seat state it does not know, so a
	// marker in the lead's State would hide the lead's state word. The lead
	// keeps a known state; that state only picks the chip's class.
	for _, session := range model.TeamPage.Sessions {
		if session.LeadSession != nil {
			session.LeadSession.State = string(StationWorking)
		}
	}
	model.Coders = markNativeStrings(reflect.ValueOf(teamModel.Coders), "Snapshot.Coders", marked, true).Interface().(*CodersView)
	approvals := fixtureToolApprovalSet()
	markedApprovals := markNativeStrings(reflect.ValueOf(approvals).Elem(), "Snapshot.ToolApprovals", marked, true).Interface().(ToolApprovals)
	attachToolApprovals(&model, &markedApprovals)
	attachToolApprovals(&teamModel, &markedApprovals)
	permissions := ToolPermissions{Items: []ToolPermission{{ID: "id", Pattern: "pattern", Project: "project", Risk: "risk",
		Answer: ToolPermissionRuleWritten, Source: "source", LastSeen: snapshot.PublishedAt, Root: "/fixture/private/permission-root", Session: "session",
		Forget: &Action{Purpose: ActionOwnerMutation, Label: "label", Argv: []string{"amq", "permissions", "forget", "key"}, Command: "command"}}},
		Counts: map[ToolPermissionAnswer]int{ToolPermissionAll: 1, ToolPermissionRemembered: 0, ToolPermissionRuleWritten: 1, ToolPermissionBlocked: 0},
		Errors: []ToolPermissionError{{Project: "project", Code: "code"}}}
	markedPermissions := markNativeStrings(reflect.ValueOf(&permissions).Elem(), "Snapshot.ToolPermissions", marked, true).Interface().(ToolPermissions)
	model.ToolPermissions = &markedPermissions
	teamModel.ToolPermissions = &markedPermissions
	ownerPermission := markNativeStrings(reflect.ValueOf(&PermissionQuestion{Pattern: "pattern", Project: "project", Risk: "risk", Rule: "rule"}).Elem(),
		"OwnerItem.Permission", marked, true).Interface().(PermissionQuestion)
	passkeyStatus := markNativeStrings(reflect.ValueOf(&passkey.Status{State: "ready", Detail: "detail", Proxy: "unregistered"}).Elem(), "Snapshot.Passkey", marked, true).Interface().(passkey.Status)
	model.Passkey = &passkeyStatus
	const ownerNoticeID = "PageOwnerNotice.ID"
	marked[ownerNoticeID] = true
	const ownerOptionEffect = "OwnerItem.Options[0].Effect"
	marked[ownerOptionEffect] = true
	model.Inbox.Items = append(model.Inbox.Items, OwnerItem{ID: ownerNoticeID + nativeMarkerSuffix, Title: "private rendered title", Kind: "question", Blocking: true,
		Permission: &ownerPermission, Options: []OwnerOption{{Label: "Remember", Effect: ownerOptionEffect + nativeMarkerSuffix}}})
	const worktreeLabel = "Snapshot.RemovableWorktrees[0].Label"
	marked[worktreeLabel] = true
	// Full question and thread text pass the same public privacy
	// classification as the existing Inbox fields.
	for _, path := range []string{"OwnerItem.Body", "OwnerItem.Thread[0].ID", "OwnerItem.Thread[0].From", "OwnerItem.Thread[0].Kind", "OwnerItem.Thread[0].Created", "OwnerItem.Thread[0].Body"} {
		marked[path] = true
	}
	model.Inbox.Items[0].Body = "OwnerItem.Body" + nativeMarkerSuffix
	model.Inbox.Items[0].Thread = []OwnerThreadMessage{{ID: "OwnerItem.Thread[0].ID" + nativeMarkerSuffix, From: "OwnerItem.Thread[0].From" + nativeMarkerSuffix, Kind: "OwnerItem.Thread[0].Kind" + nativeMarkerSuffix, Created: "OwnerItem.Thread[0].Created" + nativeMarkerSuffix, Body: "OwnerItem.Thread[0].Body" + nativeMarkerSuffix}}
	model.RemovableWorktrees = []RemovableWorktree{{Label: worktreeLabel + nativeMarkerSuffix}}
	faces := nativeFaceRenderers(model, markedSnapshot)
	// Review finding: an empty dialog_hooks field let AnswerResult skip privacy classification.
	dialogHooks := markNativeStrings(reflect.ValueOf([]dialogHookNotice{{
		Harness: "claude", Settings: "/fixture/claude/settings.json",
		Message: "claude dialog hook is missing or stale, so a wake doorbell can answer an open approval dialog. Install: amq wake install-dialog-hook --harness claude",
	}}), "AnswerResult.DialogHooks", marked).Interface().([]dialogHookNotice)
	answerResult := AnswerResult{DialogHooks: dialogHooks}
	faces["action-result/json"] = func() ([]byte, error) { return json.Marshal(answerResult) }
	for name, render := range nativeCoderServedFaces(t, model) {
		faces[name] = render
	}
	for name, render := range nativeStatusFaces(t, snapshot, teamModel, marked) {
		faces[name] = render
	}
	for name, render := range retroFaces {
		faces[name] = render
	}
	seen := map[string][]string{}
	// Each typed projection needs valid evidence before strings are marked.
	// Keep model-quality messages separate from the review messages added to
	// the shared source above, just as its public report is a separate face.
	modelHistorySnapshot := fixtureNativeTeamSnapshot(t)
	markNativeModelHistoryFace(t, modelHistorySnapshot, faces, marked)
	markNativeRetroDeliveryFace(t, faces, marked)
	for name, render := range nativeOwnerAuditMarkerFaces(marked) {
		faces[name] = render
	}
	for name, render := range nativeInboxTriageMarkerFaces(t, marked) {
		faces[name] = render
	}
	for name, render := range nativeDialogMarkerFaces(marked) {
		faces[name] = render
	}
	for name, render := range nativeCoderRemovalMarkerFaces(marked) {
		faces[name] = render
	}
	for name, render := range nativePageOnlyMarkerFaces(t, marked) {
		faces[name] = render
	}
	for name, render := range faces {
		data, err := render()
		if err != nil {
			t.Fatalf("render %s: %v", name, err)
		}
		if bytes.Contains(data, []byte(fixtureNativeSessionID)) {
			t.Errorf("%s exposed typed native history evidence", name)
		}
		for path := range marked {
			if nativeFaceContains(data, path+nativeMarkerSuffix) {
				seen[path] = append(seen[path], name)
			}
		}
	}
	golden := nativeMarkerGolden{}
	data, err := os.ReadFile("testdata/usage_privacy_markers.json")
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err == nil {
		if err := json.Unmarshal(data, &golden); err != nil {
			t.Fatal(err)
		}
		if golden.Version != 1 {
			t.Fatalf("unsupported reviewed marker schema %d", golden.Version)
		}
	}
	actual := nativeMarkerGolden{Version: 1, Paths: map[string]bool{}}
	for path := range marked {
		_, public := seen[path]
		actual.Paths[path] = public
		want, classified := golden.Paths[path]
		if !classified {
			t.Errorf("unclassified native marker: %s", path)
		} else if path == nativeModelTaskRepoPath {
			if !public || !want || len(seen[path]) != 1 || seen[path][0] != "model-history/json" {
				t.Errorf("task repository path visible outside task-detail JSON: %v", seen[path])
			}
		} else if public != want {
			t.Errorf("marker visibility changed for %s: public=%v, want %v; faces %v", path, public, want, seen[path])
		}
	}
	for path := range golden.Paths {
		if _, planted := marked[path]; !planted {
			t.Errorf("stale reviewed marker path: %s", path)
		}
	}
	if t.Failed() {
		out, err := json.MarshalIndent(actual, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("current classification for review (not automatically accepted):\n%s", out)
	}
}
