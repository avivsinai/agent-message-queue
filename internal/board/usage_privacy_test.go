package board

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	teamlayer "github.com/avivsinai/agent-message-queue/internal/team"
)

const fixtureNativeSessionID = "fixture-private-native-session-6388de17"

func fixtureNativeTranscriptPath() string {
	return "/fixture/native/" + fixtureNativeSessionID + ".jsonl"
}

func fixtureUsageWithNativeIDs() *UsageView {
	price := 1.5
	at := time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC)
	rows := []Usage{{
		Window: usage.Window7d, WindowFrom: at.Add(-time.Hour), WindowTo: at,
		Label: "fixture window", In: 10, CacheRead: 11, CacheWrite: 12, Out: 13, Fresh: 14,
		CostUSD: &price, CostKind: "measured", ListPriceUSD: &price, ListPriceKind: "table",
		Unpriced: 15, ListPriceUnpriced: 16, AsOf: at, Partial: true, Unknown: "fixture gap",
		LastContextTokens: 17, LastAt: at,
	}}
	models := []ModelUsage{{Model: "fixture-model", Harness: usage.Pi, Usage: rows}}
	percent := 50.0
	limits := []usage.Limit{{
		Kind: "reached", Name: "fixture window", Balance: "12", ResetsAt: &at, AsOf: at,
		Source: "fixture source", Reason: "fixture reason", Bucket: "fixture bucket",
		UsedPercent: &percent, WindowMinutes: 300, Used: "50", Cap: "100",
		RemainingPercent: &percent, Status: "stale", Past: true, ProjectedRunout: &at,
	}}
	turns := []SeatTurns{{
		Session: "fixture-coop", Handle: "fixture-coop-1", DoorbellTurns: 1, OwnerTurns: 2,
		DoorbellCost: &price, OwnerCost: &price, DoorbellMedian: &price,
		DoorbellListPriceCost: &price, OwnerListPriceCost: &price, DoorbellListPriceMedian: &price,
		PromptsSince: at, Unmeasured: 3, UnmeasuredHarness: usage.Pi,
		DoorbellUnpriced: 4, OwnerUnpriced: 5,
		DoorbellListPriceUnpriced: 6, OwnerListPriceUnpriced: 7,
	}}
	return &UsageView{
		ModelStops: map[string]usage.PiModelStop{
			fixtureNativeTranscriptPath(): {SessionID: fixtureNativeSessionID, Model: "fixture-model", Detail: "HTTP 503: retry", At: at, Class: "connection", Retry: true},
		},
		ListedIDs: map[string][]string{usage.Pi: {fixtureNativeSessionID}},
		Fleet:     rows, FleetByKind: []FleetKind{{Kind: usage.KindSubscription, Usage: rows, Models: models}},
		SeatTurns: turns, TurnCoverage: []string{usage.Pi}, FleetModels: models,
		PricesAsOf: "2026-12-10", HeldSince: at,
		Accounts: []AccountUsage{{
			Key: "pi:fixture-home", Harness: usage.Pi, Listed: true, Unlisted: true, Limits: limits,
			ListedIDs: []string{fixtureNativeSessionID},
			Other:     rows, OtherSessions: 18, Models: models, Partial: true, Detail: "fixture detail",
			Kind: usage.KindSubscription, KindSource: "fixture", Plan: "fixture plan", RemoteKey: "fixture hash",
			Provider: "fixture provider", Label: "fixture label", Active: true, ActiveHomes: []string{"fixture home"},
			Workers: []WorkerUsage{{
				Session: "fixture-coop", Handle: "fixture-coop-1", Usage: rows, Sessions: []string{fixtureNativeSessionID},
			}},
		}},
	}
}

// Regresses the native-session-ID exposure found in main's full model and Cost JSON.
func TestPublicJSONExcludesNativeUsageSessionIDs(t *testing.T) {
	model := Model{Usage: fixtureUsageWithNativeIDs()}
	faces := []struct {
		name string
		any  any
	}{{"model", model}}
	for _, view := range boardViews {
		faces = append(faces, struct {
			name string
			any  any
		}{view.ID, view.JSONFields(model)})
	}
	for _, face := range faces {
		data, err := json.Marshal(face.any)
		if err != nil {
			t.Fatalf("marshal %s: %v", face.name, err)
		}
		if bytes.Contains(data, []byte(fixtureNativeSessionID)) {
			t.Errorf("%s exposed a native session ID", face.name)
		}
	}
	if got := model.Usage.Accounts[0].Workers[0].Sessions; !reflect.DeepEqual(got, []string{fixtureNativeSessionID}) {
		t.Fatalf("public projection changed private in-memory IDs: %v", got)
	}
}

func TestPublicUsageAllowListKeepsPublicFacts(t *testing.T) {
	want := fixtureUsageWithNativeIDs()
	want.ModelStops, want.ListedIDs = nil, nil
	want.Accounts[0].ListedIDs = nil
	want.Accounts[0].Workers[0].Sessions = nil
	if got := publicUsageView(fixtureUsageWithNativeIDs()); !reflect.DeepEqual(got, want) {
		t.Fatalf("public usage projection changed aggregate facts:\ngot %+v\nwant %+v", got, want)
	}
}

func fixtureNativeSnapshot() Snapshot {
	at := time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC)
	result := Result{
		Status: StatusOK,
		Roster: []RosterEntry{{
			Session: "fixture-coop", Handle: "fixture-coop-1", Harness: usage.Pi,
			Counted: true, ValidHandle: true, PresenceSource: "notifier_live", StartedAt: at,
			HookActivity: &presence.HookActivity{
				State: "running", ObservedAt: at.Format(time.RFC3339Nano), SessionID: fixtureNativeSessionID,
			},
		}},
		AMQ: &AMQContext{
			BaseRoot: "/fixture/queue", Sessions: []SessionInfo{{
				Name: "fixture-coop", Path: "/fixture/queue/coop",
				Close: &LaunchCloseState{Outcome: "would_close", Generation: "fixture-generation"},
			}},
			Conversations: []Conversation{{
				Session: "fixture-coop", Handle: "fixture-coop-1", Provider: usage.Pi,
				ID: fixtureNativeSessionID, State: "ready", Source: "fixture",
				SessionFile: fixtureNativeTranscriptPath(),
			}},
		},
	}
	return Snapshot{
		Schema: SnapshotSchema, BaseRoot: "/fixture/queue", BaseRootID: "fixture-root",
		ProjectID: "fixture-project", HostID: "fixture-host", Generation: 1, PublishedAt: at,
		Usage: fixtureUsageWithNativeIDs(),
		ModelObservations: []usage.ModelObservation{{
			Session: "fixture-coop", Handle: "fixture-coop-1", Harness: usage.Pi,
			ConversationID: fixtureNativeSessionID, At: at.Add(-10 * time.Minute), Model: "fixture-model",
		}},
		HistoryBaseline: at.Add(-time.Hour),
		Input:           Input{Now: at, Results: []NamedResult{{Name: "amq", Result: result}}},
		Tasks:           map[string]Task{}, Anchors: map[string]string{}, Aliases: map[string]string{},
		Messages: map[string]Message{
			"history-fixture": {
				Key: "history-fixture", ID: "fixture-model-delivery", Session: "fixture-coop",
				From: "fixture-coop-1", To: []string{"fixture-coop-lead"},
				Thread: "p2p/fixture-coop-lead__fixture-seat", Kind: "delivered",
				Created: at.Add(-10 * time.Minute).Format(time.RFC3339Nano),
				Labels:  []string{"task:privacy-model-task"},
				Context: map[string]any{
					"event": "delivered", "task": "privacy-model-task",
					"sha": strings.Repeat("a", 40), "size": "S",
				},
			},
			"history-unattributed-fixture": {
				Key: "history-unattributed-fixture", ID: "fixture-model-unattributed-delivery", Session: "fixture-coop",
				From: "fixture-undeclared-seat", To: []string{"fixture-coop-lead"},
				Thread: "p2p/fixture-coop-lead__fixture-undeclared-seat", Kind: "delivered",
				Created: at.Add(-5 * time.Minute).Format(time.RFC3339Nano),
				Labels:  []string{"task:privacy-unattributed-task"},
				Context: map[string]any{
					"event": "delivered", "task": "privacy-unattributed-task",
					"sha": strings.Repeat("b", 40), "size": "S",
				},
			},
		},
		Dismissed: map[string]bool{}, ActionCancelled: map[string]bool{},
		Withdrawals: map[string]string{}, Facts: map[string]AliasFact{},
	}
}

func fixtureNativeTeamSnapshot(t *testing.T) Snapshot {
	snapshot := fixtureNativeSnapshot()
	snapshot.BaseRoot = t.TempDir()
	snapshot.Input.Results[0].Result.Roster[0].Role = "lead"
	writeTeamRecordAt(t, snapshot.BaseRoot, "fixture-coop", "", snapshot.PublishedAt.Add(-time.Hour).UTC().Format(time.RFC3339))
	path := filepath.Join(snapshot.BaseRoot, "extensions", "amq-team", "teams", "fixture-coop.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record teamlayer.Record
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	// One exact declaration reaches the model task and its waiting counter.
	// Its private conversation still binds through native observations only.
	record.Coders = record.Coders[:1]
	record.Coders[0].Handle = "fixture-coop-1"
	record.Coders[0].Model = "fixture-model"
	data, err = json.MarshalIndent(record, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func prepareNativeTeam(t *testing.T, snapshot Snapshot, model *Model) {
	t.Helper()
	if _, err := SelectView(t.Context(), "team", snapshot, model, true); err != nil {
		t.Fatal(err)
	}
	if len(model.TeamPage.Sessions) != 1 || len(model.TeamPage.Sessions[0].Agents) != 1 || model.TeamPage.Sessions[0].Agents[0].Activity == nil {
		t.Fatalf("Team fixture did not project hook activity: %+v\nroster=%+v stations=%+v", model.TeamPage, model.Roster, model.Stations)
	}
}

func addNativeModelHistoryFaces(t *testing.T, snapshot Snapshot, faces map[string]func() ([]byte, error)) ModelHistory {
	t.Helper()
	history, err := snapshot.ModelHistory(snapshot.PublishedAt.Add(-time.Hour), snapshot.PublishedAt)
	if err != nil {
		t.Fatal(err)
	}
	faces["model-history/json"] = func() ([]byte, error) { return json.Marshal(history) }
	return history
}

func markNativeModelHistoryFace(t *testing.T, snapshot Snapshot, faces map[string]func() ([]byte, error), marked map[string]bool) {
	t.Helper()
	history := addNativeModelHistoryFaces(t, snapshot, faces)
	if len(history.Report.Models) != 1 || history.Report.Models[0].Tasks.AwaitingReview != 1 {
		t.Fatalf("privacy fixture did not project an awaiting-review task: models=%+v tasks=%+v", history.Report.Models, history.Tasks)
	}
	if len(history.Tasks) != 2 || history.Report.Unattributed == nil || len(history.Report.Notes) == 0 {
		t.Fatalf("history privacy fixture lost unattributed diagnostics: models=%+v tasks=%+v", history.Report.Models, history.Tasks)
	}
	// The full repository path is approved only for task-detail JSON.
	repo := "/fixture/native/model-task-repository"
	history.Tasks[0].Repo = &repo
	changed := markNativeStrings(reflect.ValueOf(history), "ModelHistory", marked).Interface().(ModelHistory)
	faces["model-history/json"] = func() ([]byte, error) { return json.Marshal(changed) }
}

// The actual server exposes the model report and registered Models page, not
// the private snapshot used to build them.
func TestServedModelsExcludeNativeConversationIDs(t *testing.T) {
	snapshot := fixtureNativeSnapshot()
	model := snapshot.Project(DefaultConfig(), snapshot.PublishedAt, "fixture")
	if len(snapshot.ModelObservations) != 1 || model.Models == nil {
		t.Fatal("served privacy fixture lacks private observations and a model report")
	}
	live := &Live{
		Load:  func() (FileConfig, []string) { return DefaultFileConfig(), nil },
		Build: func(context.Context, FileConfig, bool) Model { return model },
		Now:   func() time.Time { return snapshot.PublishedAt },
		Logf:  func(string, ...any) {}, Ctx: t.Context(),
	}
	live.Refresh(t.Context(), false)
	const token, host = "fixture-model-privacy-token", "127.0.0.1:4100"
	handler := live.Handler(token, host)
	for _, face := range []struct{ path, want string }{
		{path: "model.json", want: `"schema": 1`},
		{path: "", want: `class="view view-models"`},
	} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://"+host+"/"+token+"/"+face.path, nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s status = %d", face.path, recorder.Code)
		}
		body := recorder.Body.String()
		if strings.Contains(body, fixtureNativeSessionID) {
			t.Errorf("served %s exposed a native conversation ID", face.path)
		}
		if !strings.Contains(body, face.want) {
			t.Errorf("served %s did not render the Models face", face.path)
		}
	}
}

// Regresses the additional transcript, model-stop and hook-activity leaks
// found by the full-face privacy review.
func TestLaunchSessionPathStaysOutOfEveryPublicFace(t *testing.T) {
	snapshot := fixtureNativeSnapshot()
	model := snapshot.Project(DefaultConfig(), snapshot.PublishedAt, "fixture")
	if len(model.LaunchSessions) != 1 {
		t.Fatalf("launch sessions = %+v, want the managed fixture", model.LaunchSessions)
	}
	const privatePath = "/fixture/queue/coop"
	for name, face := range nativeFaceRenderers(model) {
		data, err := face()
		if err != nil {
			t.Fatalf("render %s: %v", name, err)
		}
		if bytes.Contains(data, []byte(privatePath)) {
			t.Errorf("%s exposed the private session path", name)
		}
	}
}

func TestNativeIdentifiersStayOutOfEveryPublicFace(t *testing.T) {
	snapshot := fixtureNativeTeamSnapshot(t)
	model := snapshot.Project(DefaultConfig(), snapshot.PublishedAt, "fixture")
	if len(model.Conversations) != 1 || model.Conversations[0].ID != fixtureNativeSessionID {
		t.Fatal("fixture did not project a native conversation")
	}
	if len(model.Stations) != 1 || model.Stations[0].ModelStop.SessionID != fixtureNativeSessionID ||
		model.Stations[0].HookActivity == nil || model.Stations[0].HookActivity.SessionID != fixtureNativeSessionID {
		t.Fatalf("fixture did not retain private station IDs: %+v", model.Stations)
	}
	prepareNativeTeam(t, snapshot, &model)
	if _, err := SelectView(t.Context(), "status", snapshot, &model, false); err != nil {
		t.Fatalf("prepare Status: %v", err)
	}
	if got, want := model.TeamPage.Sessions[0].Agents[0].Activity.State, model.Stations[0].HookActivity.State; got != want {
		t.Fatalf("Team hook state = %q, want %q", got, want)
	}
	faces := nativeFaceRenderers(model)
	history := addNativeModelHistoryFaces(t, snapshot, faces)
	if len(snapshot.ModelObservations) != 1 || snapshot.ModelObservations[0].ConversationID != fixtureNativeSessionID {
		t.Fatal("privacy fixture did not retain its native observation")
	}
	if len(history.Tasks) != 2 {
		t.Fatal("privacy fixture did not project its typed model events")
	}
	for _, name := range []string{"models/html", "models/json", "models/text"} {
		if faces[name] == nil {
			t.Fatalf("missing models privacy face %q", name)
		}
	}
	for name, face := range faces {
		data, err := face()
		if err != nil {
			t.Fatalf("render %s: %v", name, err)
		}
		if bytes.Contains(data, []byte(fixtureNativeSessionID)) {
			t.Errorf("%s exposed a native identifier", name)
		}
	}
	if model.Stations[0].ModelStop.SessionID != fixtureNativeSessionID ||
		model.Stations[0].HookActivity.SessionID != fixtureNativeSessionID {
		t.Fatal("public serialization changed private in-memory facts")
	}
}

func TestPrivateSnapshotRetainsNativeSessionIDsForFloor(t *testing.T) {
	data, err := snapshotBytes(&Snapshot{Usage: fixtureUsageWithNativeIDs()})
	if err != nil {
		t.Fatal(err)
	}
	var restored Snapshot
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(restored.Usage, fixtureUsageWithNativeIDs()) {
		t.Fatalf("snapshot lost private native session IDs")
	}
	seat := RosterAgent{
		RosterEntry:    RosterEntry{Harness: usage.Pi},
		HasReadyRecord: true, ReadyProvider: usage.Pi, ReadySessionID: fixtureNativeSessionID,
	}
	if got := harnessNotMeasuredWhy(seat, restored.Usage); got != "Its session has no usage rows yet." {
		t.Fatalf("Floor lost the private listing after a snapshot round trip: %q", got)
	}
}
