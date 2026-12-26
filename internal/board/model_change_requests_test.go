package board

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestModelChangeDecoderAndAliasValidation(t *testing.T) {
	valid := AnswerRequest{Action: ActionChangeModel, ActionID: "A-01234567-abcdefabcdef", Session: "source", Handle: "source-1", Kind: "question", Model: "fast", CurrentModel: "opus"}
	if !ValidateModelChange(valid) {
		t.Fatal("a fixed-form change was rejected")
	}
	execution := valid
	execution.Action, execution.Kind, execution.Generation = ActionChangeModelExecute, "execute", "01a4655d-6b95-4538-8fba-9cb388c5a059"
	if !ValidateModelChangeExecution(execution) {
		t.Fatal("a fixed-form replacement was rejected")
	}
	for _, generation := range []string{
		"generation-1",
		"01a4655d-6b95-3538-8fba-9cb388c5a059",
		"01a4655d-6b95-4538-7fba-9cb388c5a059",
	} {
		invalid := execution
		invalid.Generation = generation
		if ValidateModelChangeExecution(invalid) {
			t.Fatalf("invalid launch generation %q was accepted", generation)
		}
	}
	execution.Payload = `{"operation":"seat_replace"}`
	if ValidateModelChangeExecution(execution) {
		t.Fatal("the browser supplied its own execution payload")
	}
	control := valid
	control.Model = "fast\n"
	if ValidateModelChange(control) {
		t.Fatal("a control character became a model alias")
	}
	base := `{"action":"model.change.request","action_id":"A-01234567-abcdefabcdef","session":"source","handle":"source-1","kind":"question","model":"fast","current_model":"opus"}`
	for _, suffix := range []string{`,"context":{}`, `,"labels":["retro-fix"]`, `,"text":"unrequested prose"`} {
		if _, ok := decodeAnswer([]byte(base[:len(base)-1] + suffix + "}")); ok {
			t.Fatalf("browser-only metadata was accepted: %s", suffix)
		}
	}
	// Merge review #2168: model-change fields stay invalid on every other action.
	for _, body := range []string{
		`{"action":"answer","item":"question","text":"ok","model":"fast"}`,
		`{"action":"answer","item":"question","context":{},"current_model":"opus"}`,
	} {
		if _, ok := decodeAnswer([]byte(body)); ok {
			t.Errorf("model-change field was accepted on another action: %s", body)
		}
	}
}

func TestModelChangeJournalChecksRecipientAndSeparatesRequestFromModel(t *testing.T) {
	store := Store{BaseRoot: "/authenticated/base", Dir: t.TempDir()}
	q := AnswerRequest{Action: ActionChangeModel, ActionID: ownerSendStoreActionID("0123456789ab"), Session: "team-one", Handle: "coder", Kind: "question", Model: "fast", CurrentModel: "opus", Text: "private owner note"}
	if _, replay, err := store.ReserveOwnerSend(q, "lead"); err != nil || replay {
		t.Fatalf("reserve: %v %v", replay, err)
	}
	wrongRecipient := AnswerResult{ID: "message-1", Recipient: q.Handle, Thread: ownerRecipientThread("lead"), ActionID: q.ActionID}
	if err := store.CompleteOwnerSend(q, wrongRecipient); err == nil {
		t.Fatal("an outbox report addressed to the coder completed the lead request")
	}
	record, found, err := store.LookupOwnerSend(q)
	if err != nil || !found || record.State != OwnerSendPending {
		t.Fatalf("wrong recipient changed durable state: %+v %v %v", record, found, err)
	}
	if record.ModelChange == nil || record.ModelChange.Lead != "lead" {
		t.Fatalf("request did not persist its checked lead: %+v", record.ModelChange)
	}
	result := AnswerResult{ID: "message-1", Recipient: "lead", Thread: ownerRecipientThread("lead"), ActionID: q.ActionID}
	if err := store.CompleteOwnerSend(q, result); err != nil {
		t.Fatal(err)
	}
	requests, err := store.readModelChanges()
	if err != nil || len(requests) != 1 || requests[0].State != "requested" || requests[0].Lead != "lead" {
		t.Fatalf("read saved request: %+v %v", requests, err)
	}
	rows := []CoderRow{{Session: "team-one", Handle: "coder", ModelAlias: "fast", ModelIDs: []string{"fast-1"}},
		{Session: "other", Handle: "coder"}, {Session: "team-one", Handle: "other"}}
	attachModelRequests(rows, requests)
	if rows[0].ModelRequest == nil || rows[0].ModelRequest.Model != "fast" || rows[0].ModelRequest.State != "requested" || rows[0].ModelAlias != "fast" || !slices.Equal(rows[0].ModelIDs, []string{"fast-1"}) {
		t.Fatalf("request and measured model facts were not distinct: %+v", rows[0])
	}
	if rows[1].ModelRequest != nil || rows[2].ModelRequest != nil {
		t.Fatal("request escaped its exact session and coder")
	}
	raw, err := os.ReadFile(ownerActionPath(store.Dir, q.ActionID))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), q.Text) {
		t.Fatal("the request journal persisted the optional owner note")
	}
}

// Review finding: execution records must remain readable without changing the
// released model-request reader's journal contract.
func TestModelReplacementJournalUsesGenericPayload(t *testing.T) {
	store := Store{BaseRoot: "/authenticated/base", Dir: t.TempDir()}
	q := AnswerRequest{Action: ActionChangeModelExecute, ActionID: ownerSendStoreActionID("112233445566"), Session: "team-one", Handle: "coder", Kind: "execute", Model: "fast", CurrentModel: "opus"}
	payload, err := json.Marshal(OwnerModelReplacement{Operation: OwnerModelReplacementOperation, Session: q.Session, Handle: q.Handle, Model: q.Model, CurrentModel: q.CurrentModel})
	if err != nil {
		t.Fatal(err)
	}
	q.Payload = string(payload)
	if _, replay, err := store.ReserveOwnerAction(q, OwnerActionPending); err != nil || replay {
		t.Fatalf("reserve: %v %v", err, replay)
	}
	result := AnswerResult{ActionID: q.ActionID, ID: "sg-2", Recipient: q.Handle}
	if err := store.CommitOwnerAction(q, OwnerActionPending, OwnerActionDone, result, payload, true); err != nil {
		t.Fatal(err)
	}
	record, found, err := store.ReadOwnerAction(q.ActionID)
	if err != nil || !found || record.ModelChange != nil {
		t.Fatalf("execution record changed released-reader shape: %+v %v %v", record, found, err)
	}
	requests, err := store.readModelChanges()
	if err != nil || len(requests) != 1 || requests[0].State != "replaced" || requests[0].Model != "fast" {
		t.Fatalf("read replacement: %+v %v", requests, err)
	}
	rows := []CoderRow{{Session: q.Session, Handle: q.Handle}}
	attachModelRequests(rows, requests)
	if rows[0].ModelRequest == nil || rows[0].ModelRequest.State != "replaced" {
		t.Fatalf("replacement did not attach to its coder: %+v", rows[0])
	}
}

func TestModelChangeExcludesCoordinatorAliases(t *testing.T) {
	model, messages := codersFixture(t)
	for i := range model.Roster[0].Agents {
		if model.Roster[0].Agents[i].Handle == "coordinator-alpha" {
			model.Roster[0].Agents[i].Model = "coord-only"
		}
	}
	view := readCoders(model, readTeam(model.Roster, model.Stations, model.Usage), messages)
	for _, row := range view.Rows {
		if row.Session == "alpha" && slices.Contains(row.ModelChoices, "coord-only") {
			t.Fatalf("coordinator-only alias was offered to %s: %v", row.Handle, row.ModelChoices)
		}
	}
	for _, model := range view.Models {
		if model.Alias == "coord-only" {
			t.Fatalf("coordinator-only alias entered the model catalogue: %+v", view.Models)
		}
		if model.Alias == "unused-model" && model.Used != 0 {
			t.Fatalf("unused lead alias was changed into coder usage: %+v", model)
		}
	}
}

func TestModelChangeJournalBoundCountsOnlyModelRequests(t *testing.T) {
	store := Store{BaseRoot: "/authenticated/base", Dir: t.TempDir()}
	dir := filepath.Join(store.Dir, "owner-actions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxModelChangeRecords+1; i++ {
		id := ownerSendStoreActionID(fmt.Sprintf("%012x", i))
		raw, err := json.Marshal(OwnerSendRecord{Version: ownerSendRecordVersion, ActionID: id, Fingerprint: strings.Repeat("0", 64), State: OwnerSendSent,
			Result: AnswerResult{ID: "message", Recipient: "worker", Thread: "p2p/user__worker", ActionID: id}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, id+".json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	request := AnswerRequest{Action: ActionChangeModel, ActionID: ownerSendStoreActionID("abcdef012345"), Session: "alpha", Handle: "coder-one", Kind: "question", Model: "slow", CurrentModel: "fast"}
	if _, replay, err := store.ReserveOwnerSend(request, "lead-alpha"); err != nil || replay {
		t.Fatalf("reserve model request: %v %v", replay, err)
	}
	requests, err := store.readModelChanges()
	if err != nil || len(requests) != 1 || requests[0].Handle != "coder-one" {
		t.Fatalf("other owner actions hid the model request: %+v %v", requests, err)
	}
}

func TestModelChangeMultipleLeadsProduceNoActionChoices(t *testing.T) {
	model, messages := codersFixture(t)
	model.Roster[0].Agents = append(model.Roster[0].Agents, RosterAgent{RosterEntry: RosterEntry{Session: "alpha", Handle: "other-lead", Role: "lead", Model: "another-model"}})
	model.Coders = nil
	view := readCoders(model, readTeam(model.Roster, model.Stations, model.Usage), messages)
	for _, row := range view.Rows {
		if row.Session == "alpha" && (row.TeamLead != "" || len(row.ModelChoices) != 0) {
			t.Fatalf("ambiguous team leads produced an action choice: %+v", row)
		}
	}
	model.Coders = &view
	(Snapshot{BaseRoot: t.TempDir(), Messages: messages}).fillTeam(&model)
	var page strings.Builder
	if err := writeLiveHTML(&page, model, "fixture-authority", ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(page.String(), `class="coders-change-form"`) {
		t.Fatal("ambiguous team leads rendered a model-change action")
	}
}

func TestModelChangeRequestVisibilityAndJournalFailure(t *testing.T) {
	model, messages := codersFixture(t)
	root := t.TempDir()
	snapshot := Snapshot{BaseRoot: root, Messages: messages}
	snapshot.prepareCoders(&model)
	snapshot.fillTeam(&model)
	var authenticated strings.Builder
	if err := writeLiveHTML(&authenticated, model, "fixture-authority", ""); err != nil {
		t.Fatal(err)
	}
	page := authenticated.String()
	if !strings.Contains(page, `data-write-token="fixture-authority"`) || strings.Count(page, `class="coders-change-form"`) != 5 {
		t.Fatalf("declared model choices did not produce only authenticated team controls: %d", strings.Count(page, `class="coders-change-form"`))
	}
	if strings.Count(page, `data-model-change-open type="button"`) != 6 || !strings.Contains(page, ">Change model</button>") {
		t.Fatalf("toggle availability or reference label is wrong: %d", strings.Count(page, `data-model-change-open type="button"`))
	}
	if !strings.Contains(page, "New model for coder-five") || !strings.Contains(page, "The team declaration has no other model for this seat.") {
		t.Fatal("reference wording or the no-alias note is missing")
	}
	if !strings.Contains(page, "slow · model-alt-1") {
		t.Fatal("choice does not pair its declared alias with a real model id")
	}
	if !strings.Contains(page, `class="coders-change-form"`) || !strings.Contains(page, `type="submit" hidden`) {
		t.Fatal("model-change form is not closed initially")
	}
	if !strings.Contains(page, `aria-expanded="false"`) {
		t.Fatal("the model-change controls do not start closed")
	}
	var static strings.Builder
	if err := WriteHTML(&static, model, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(static.String(), `class="coders-change-form"`) {
		t.Fatal("static HTML gained a model-change action")
	}
	request := AnswerRequest{Action: ActionChangeModel, ActionID: ownerSendStoreActionID("abcdef012345"), Session: "alpha", Handle: "coder-one", Kind: "question", Model: "slow", CurrentModel: "fast"}
	store := Store{BaseRoot: root, Dir: root + "/extensions/board"}
	if _, replay, err := store.ReserveOwnerSend(request, "lead-alpha"); err != nil || replay {
		t.Fatalf("reserve: %v %v", replay, err)
	}
	snapshot.prepareCoders(&model)
	snapshot.fillTeam(&model)
	if model.Coders.Rows[0].ModelRequest == nil || model.Coders.Rows[0].ModelRequest.State != "unknown" || model.Coders.Rows[0].ModelAlias != "fast" {
		t.Fatalf("pending reservation lost unknown state or invented a model change: %+v", model.Coders.Rows[0])
	}
	var pending strings.Builder
	if err := writeLiveHTML(&pending, model, "fixture-authority", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(pending.String(), "Result unknown; inspect saved thread") {
		t.Fatal("healthy pending reservation is not shown as an unknown outcome")
	}
	if err := os.WriteFile(ownerActionPath(store.Dir, request.ActionID), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot.prepareCoders(&model)
	snapshot.fillTeam(&model)
	if model.Coders.Rows[0].ModelChoices != nil || !slices.Contains(model.Coders.ReadNotes, "Model requests not read") {
		t.Fatalf("corrupt journal did not disable new requests: %+v", model.Coders.Rows[0])
	}
	var blocked strings.Builder
	if err := writeLiveHTML(&blocked, model, "fixture-authority", ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(blocked.String(), `class="coders-change-form"`) || !strings.Contains(blocked.String(), "Model requests not read") {
		t.Fatal("corrupt journal hid the read failure or enabled new requests")
	}
}

// The model-change status line names the requested model in plain words and
// shows no thread id. The owner reads the thread through a Copy button, as in
// the Inbox.
func TestModelChangeStatusLineSaysThePlainModelAndShowsNoThreadID(t *testing.T) {
	model, messages := codersFixture(t)
	root := t.TempDir()
	snapshot := Snapshot{BaseRoot: root, Messages: messages}
	const modelID = "claude-opus-4-5-20251101"
	request := AnswerRequest{Action: ActionChangeModel, ActionID: ownerSendStoreActionID("abcdef012345"), Session: "alpha", Handle: "coder-one", Kind: "question", Model: modelID, CurrentModel: "fast"}
	store := Store{BaseRoot: root, Dir: root + "/extensions/board"}
	if _, replay, err := store.ReserveOwnerSend(request, "lead-alpha"); err != nil || replay {
		t.Fatalf("reserve: %v %v", replay, err)
	}
	thread := ownerRecipientThread("lead-alpha")
	if err := store.CompleteOwnerSend(request, AnswerResult{ID: "message-1", Recipient: "lead-alpha", Thread: thread, ActionID: request.ActionID}); err != nil {
		t.Fatal(err)
	}
	snapshot.prepareCoders(&model)
	snapshot.fillTeam(&model)
	var page strings.Builder
	if err := writeLiveHTML(&page, model, "fixture-authority", ""); err != nil {
		t.Fatal(err)
	}
	html := page.String()
	start := strings.Index(html, `data-model-request-state="requested"`)
	end := strings.Index(html[max(start, 0):], "</div>")
	if start < 0 || end < 0 {
		t.Fatal("the page has no status line for the sent model request")
	}
	status := html[start : start+end]
	if !strings.Contains(status, ">Requested Opus 4.5 from lead-alpha</span>") {
		t.Errorf("status line does not name the model in plain words: %s", status)
	}
	text := regexp.MustCompile(`<[^>]*>`).ReplaceAllString(status, " ")
	for _, raw := range []string{modelID, "claude-", thread, request.ActionID} {
		if strings.Contains(text, raw) {
			t.Errorf("status line shows %q: %s", raw, text)
		}
	}
	if strings.Contains(status, `class="cmd"`) {
		t.Errorf("status line shows command text: %s", status)
	}
	if !regexp.MustCompile(`data-command="[^"]*` + regexp.QuoteMeta(thread) + `[^"]*" data-project-folder>Copy thread command</button>`).MatchString(status) {
		t.Errorf("status line has no Copy button for the thread: %s", status)
	}
}
