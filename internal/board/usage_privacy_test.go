package board

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/team"
)

const fixtureNativeSessionID = "fixture-private-native-session-6388de17"
const nativeModelRepositoryPath = "/fixture/native/model-task-repository"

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
			Workers: []WorkerUsage{
				{Session: "fixture-coop", Handle: "fixture-coop-lead", Usage: rows, Sessions: []string{fixtureNativeSessionID}},
				{Session: "fixture-coop", Handle: "fixture-coop-1", Usage: rows, Models: models, Sessions: []string{fixtureNativeSessionID}},
			},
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
	for i := range want.Accounts[0].Workers {
		want.Accounts[0].Workers[i].Sessions = nil
	}
	if got := publicUsageView(testLabelKey, fixtureUsageWithNativeIDs()); !reflect.DeepEqual(got, want) {
		t.Fatalf("public usage projection changed aggregate facts:\ngot %+v\nwant %+v", got, want)
	}
}

func TestPublicUsageLabelsLegacyAccountHomeKeys(t *testing.T) {
	userHome := t.TempDir()
	t.Setenv("HOME", userHome)
	for _, tc := range []struct {
		name, key, want string
	}{
		{name: "provider", key: "openai@", want: "openai@~/legacy-account-parent/.codex"},
		{name: "legacy harness", key: "codex:", want: "openai@~/legacy-account-parent/.codex"},
		{name: "unattributed", key: "openai@", want: "openai@~/legacy-account-parent/.codex#unattributed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := filepath.Join(userHome, "legacy-account-parent", ".codex")
			key := tc.key + home
			if tc.name == "unattributed" {
				key += "#unattributed"
			}
			snapshot := withLabelKeySnapshot(Snapshot{Usage: &UsageView{Accounts: []AccountUsage{{Key: key, Unattributed: tc.name == "unattributed", ListedIDs: []string{"private-listing"}}}}}, testLabelKey)
			model := snapshot.Project(DefaultConfig(), time.Now(), "test")
			public := publicPathModel(model)
			if got := public.Usage.Accounts[0].Key; got != tc.want {
				t.Fatalf("public account key = %q, want %q", got, tc.want)
			}
			if !reflect.DeepEqual(public.Usage.Accounts[0].ListedIDs, []string{"private-listing"}) {
				t.Fatal("path projection discarded private Floor listing evidence")
			}
			if again := publicPathModel(public); !reflect.DeepEqual(again, public) {
				t.Fatal("second path projection changed the account key")
			}
			projectedUsage := publicUsageView(testLabelKey, model.Usage)
			if got := projectedUsage.Accounts[0].Key; got != tc.want || !reflect.DeepEqual(publicUsageView(testLabelKey, projectedUsage), projectedUsage) {
				t.Fatalf("JSON account projection = %+v", projectedUsage.Accounts[0])
			}
			if model.Usage.Accounts[0].Key != key {
				t.Fatal("public projection changed the private legacy key")
			}
			data, err := json.Marshal(model)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(data, []byte(home)) {
				t.Fatalf("public JSON contains the legacy account home: %s", data)
			}
		})
	}
}

func TestPublicAccountLabelsStayUniqueAndConfigurable(t *testing.T) {
	userHome := t.TempDir()
	t.Setenv("HOME", userHome)
	aHome := filepath.Join(t.TempDir(), "alice", ".codex")
	bHome := filepath.Join(t.TempDir(), "bob", ".codex")
	aKey, bKey := publicAccountKey(testLabelKey, "openai@"+aHome), publicAccountKey(testLabelKey, "openai@"+bHome)
	if aKey == bKey || aKey != AccountHomeAlias(testLabelKey, "openai", aHome) || bKey != AccountHomeAlias(testLabelKey, "openai", bHome) {
		t.Fatalf("same-basename keys collide: %q %q", aKey, bKey)
	}
	if publicAccountKey(testLabelKey, aKey) != aKey || publicAccountKey(testLabelKey, bKey) != bKey {
		t.Fatal("opaque account labels are not idempotent")
	}
	if strings.Contains(aKey, "alice") || strings.Contains(bKey, "bob") {
		t.Fatal("opaque account label exposes a user folder")
	}
	rows := []Usage{{Window: usage.Window7d, In: 100, Out: 10}}
	model := withTestLabelKeyModel(Model{GeneratedAt: time.Now(), Usage: &UsageView{
		Fleet:       rows,
		FleetByKind: []FleetKind{{Kind: usage.KindSubscription, Usage: rows}, {Kind: usage.KindMetered, Usage: rows}},
		Accounts: []AccountUsage{
			{Key: "openai@" + aHome, Provider: "openai", Kind: usage.KindSubscription, Workers: []WorkerUsage{{Session: "s", Handle: "w", Usage: rows}}},
			{Key: "openai@" + bHome, Provider: "openai", Kind: usage.KindMetered, Workers: []WorkerUsage{{Session: "s", Handle: "w", Usage: rows}}},
		},
	}})
	page := buildCostPage(publicPathModel(model).Usage, model.GeneratedAt)
	if len(page.Seats) != 2 {
		t.Fatalf("same-basename accounts merged into %d seat rows", len(page.Seats))
	}
	for _, key := range []string{aKey, bKey} {
		path := filepath.Join(t.TempDir(), "board.json")
		body := fmt.Sprintf(`{"usage":{"accounts":{%q:{"kind":"metered"}}}}`, key)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		settings, err := usage.LoadSettings(path, t.TempDir())
		if err != nil || len(settings.Warnings) != 0 || settings.Config.Accounts[key].Kind != usage.KindMetered {
			t.Fatalf("printed key %q is not configurable: %+v %v", key, settings, err)
		}
	}
	report := &usage.Report{Accounts: []usage.Account{{Harness: usage.Codex, Provider: "openai", Home: aHome}}, Declared: map[string]usage.AccountConfig{aKey: {Kind: usage.KindMetered}}}
	applyDeclarations(testLabelKey, report)
	if got := report.Accounts[0].Kind; got != usage.KindMetered {
		t.Fatalf("opaque declaration did not reach its private home: %q", got)
	}
	legacy := legacyAccountHomeAliasForTest("openai", usage.CanonicalHome(aHome))
	retired := &usage.Report{Accounts: []usage.Account{{Harness: usage.Codex, Provider: "openai", Home: aHome}}, Declared: map[string]usage.AccountConfig{legacy: {Kind: usage.KindMetered}}}
	applyDeclarations(testLabelKey, retired)
	if got := retired.Accounts[0].Kind; got == usage.KindMetered {
		t.Fatal("retired unsalted declaration reached its private home")
	}
	inside := filepath.Join(userHome, "work", ".codex")
	printed := publicAccountKey(testLabelKey, "openai@"+inside)
	path := filepath.Join(t.TempDir(), "board.json")
	body := fmt.Sprintf(`{"usage":{"accounts":{%q:{"kind":"metered"}}}}`, printed)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	settings, err := usage.LoadSettings(path, userHome)
	raw := usage.AccountKey("", "openai", inside, "")
	if err != nil || len(settings.Warnings) != 0 || settings.Config.Accounts[raw].Kind != usage.KindMetered {
		t.Fatalf("home-relative key %q is not configurable: %+v %v", printed, settings, err)
	}
}

func TestAccountUnattributedStatusUsesTypedFact(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	home := filepath.Join(t.TempDir(), "#unattributed")
	plain := AccountUsage{Key: "openai@" + home}
	plainKey := publicAccountUsageKey(testLabelKey, plain)
	if strings.HasSuffix(plainKey, "#unattributed") || accountState(plain, time.Now()) == "" || strings.Contains(accountDisplayName(plain), " · unattributed") {
		t.Fatalf("folder name became account status: key=%q display=%q", plainKey, accountDisplayName(plain))
	}
	typed := plain
	typed.Unattributed = true
	if got := publicAccountUsageKey(testLabelKey, typed); got != plainKey+"#unattributed" {
		t.Fatalf("typed unattributed key = %q, want one typed suffix", got)
	}
	if accountState(typed, time.Now()) != "" || !strings.Contains(accountDisplayName(typed), " · unattributed") {
		t.Fatal("typed unattributed status was not retained")
	}
}

func TestPublicAccountSelectorFallsBackWhenHomeLabelDoesNotRoundTrip(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, name := range []string{"@codex", "co\u200bdex", "co\u202edex"} {
		path := filepath.Join(home, "work", name)
		got := publicAccountKey(testLabelKey, "openai@"+path)
		if want := AccountHomeAlias(testLabelKey, "openai", path); got != want {
			t.Fatalf("non-round-trip home label = %q, want opaque selector %q", got, want)
		}
		if normalized, ok := usage.NormalizeAccountDeclarationKey(got, home); !ok || normalized != got {
			t.Fatalf("displayed selector failed settings validation: %q -> %q, %v", got, normalized, ok)
		}
		if hasDisplayControl(got) {
			t.Fatalf("displayed selector retained invisible text: %q", got)
		}
	}
	path := filepath.Join(home, "work", "codex")
	if got := publicAccountKey(testLabelKey, "OpenAI@"+path); got != "" {
		t.Fatalf("invalid provider produced selector %q", got)
	}
}

func TestPublicAccountNearCapLabelsPrivateCheckOutput(t *testing.T) {
	now := time.Now()
	pct := 95.0
	home := filepath.Join(t.TempDir(), "private-user", ".codex")
	for _, key := range []string{"codex:" + home, "openai@" + home} {
		model := withTestLabelKeyModel(Model{PublishedAt: now.Add(-time.Minute), Usage: &UsageView{Accounts: []AccountUsage{{
			Key: key, Harness: usage.Codex, Limits: []usage.Limit{{Kind: "cap", Status: "fresh", AsOf: now.Add(-time.Minute), UsedPercent: &pct}},
		}}}})
		problems, err := Check(model, DefaultConfig(), now)
		if err != nil || len(problems) != 1 {
			t.Fatalf("near-cap Check = %+v, %v", problems, err)
		}
		if problems[0].Account != key {
			t.Fatal("private Check lost its exact delivered-dedup key")
		}
		public := PublicProblems(problems, Model{labelKey: testLabelKey})[0]
		if public.Account != publicAccountKey(testLabelKey, key) || strings.Contains(public.Account+public.Text, "private-user") {
			t.Fatalf("public near-cap problem exposes its home: %+v", public)
		}
	}
	outside := "openai@" + filepath.Join(t.TempDir(), ".codex")
	account := AccountUsage{Key: outside, Harness: usage.Codex, Active: true, Unattributed: true, Limits: []usage.Limit{{Kind: "cap", Status: "fresh", AsOf: now.Add(-time.Minute), UsedPercent: &pct}}}
	problems := accountNearCap(withTestLabelKeyModel(Model{Usage: &UsageView{Accounts: []AccountUsage{account}}}), now)
	if len(problems) != 1 || !strings.Contains(problems[0].Text, "95%") {
		t.Fatalf("real near-cap text was not produced: %+v", problems)
	}
	public := PublicProblems(problems, Model{labelKey: testLabelKey})[0]
	want := publicAccountUsageKey(testLabelKey, account)
	if public.Account != want || !strings.Contains(public.Account, "#unattributed") || !strings.Contains(public.Text, "#unattributed") {
		t.Fatalf("typed unattributed Check output = %+v, want account %q and real cap text", public, want)
	}
}

func fixtureNativeSnapshot() Snapshot {
	at := time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC)
	result := Result{
		Status: StatusOK,
		Roster: []RosterEntry{{
			Session: "fixture-coop", Handle: "fixture-coop-1", Harness: usage.Pi,
			Cwd:     "/fixture/owner/worktrees/aaaaaaaa-0000-4000-8000-000000000001",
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
		labelKey: testLabelKey,
		Schema:   SnapshotSchema, BaseRoot: "/fixture/queue", BaseRootID: "fixture-root",
		ProjectID: "fixture-project", HostID: "fixture-host", Generation: 1, PublishedAt: at,
		Usage: fixtureUsageWithNativeIDs(),
		ModelObservations: []usage.ModelObservation{{
			Session: "fixture-coop", Handle: "fixture-coop-1", Harness: usage.Pi,
			ConversationID: fixtureNativeSessionID, At: at.Add(-10 * time.Minute), Model: "fixture-model",
		}},
		ModelUses: usage.ModelUses{"fixture-coop/fixture-coop-1": {{
			Harness: usage.Pi, ConversationID: fixtureNativeSessionID, Model: "fixture-model",
			From: at.Add(-10 * time.Minute), To: at.Add(-10 * time.Minute), Uses: 1,
		}}},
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
					"sha": strings.Repeat("a", 40), "size": "S", "seat": "fixture-coop-1",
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
	snapshot.Input.Results[0].Result.Roster[0].Handle = "fixture-coop-lead"
	snapshot.Input.Results[0].Result.AMQ.Conversations[0].Handle = "fixture-coop-lead"
	at := snapshot.PublishedAt
	snapshot.Input.Results[0].Result.InstructionsRead = true
	snapshot.Input.Results[0].Result.Instructions = []OwnerInstruction{{
		ID: "fixture-instruction", Type: "instruction", State: "error", Created: at.Add(-25 * time.Hour).Format(time.RFC3339),
		PromotionID: "fixture-promotion", CurrentID: "fixture-current", PromotedAt: at.Add(-24 * time.Hour).Format(time.RFC3339),
		Assignee: "fixture-coop-lead", Words: "Review the exact release evidence.", Reason: "Earlier resolution evidence.", ErrorCode: "conflict",
		Imported: &instruction.ImportedLifecycle{Source: "fixture-import:source", ImportedAt: at.Format(time.RFC3339Nano)},
		Promises: []instruction.Promise{{Number: 1, Text: "Promise wording.", Trigger: "after review", State: "open", Due: at.Format(time.RFC3339),
			History:  []instruction.PromiseRedate{{PreviousDue: at.Add(-time.Hour).Format(time.RFC3339), Reason: "Dependency moved.", RedatedAt: at.Format(time.RFC3339), EscalationID: "fixture-question"}},
			ClosedAt: at.Format(time.RFC3339), CloseReason: "Delivered."}},
	}}
	snapshot.Input.Results[0].Result.Unrecorded = []OwnerCapture{{Created: at.Add(-time.Minute).Format(time.RFC3339Nano)}}
	snapshot.Input.Results[0].Result.UnrecordedRead = true
	snapshot.Input.Results[0].Result.Roster = append(snapshot.Input.Results[0].Result.Roster, RosterEntry{
		Session: "fixture-coop", Handle: "fixture-coop-1", Role: "coder", Harness: usage.Pi,
		Counted: true, ValidHandle: true, PresenceSource: "notifier_live", StartedAt: at,
		HookActivity: &presence.HookActivity{State: "running", ObservedAt: at.Format(time.RFC3339Nano),
			SessionID: fixtureNativeSessionID, SourceGeneration: "fixture-source-generation"},
	})
	root := snapshot.BaseRoot
	initTeamRecordRoot(t, root)
	repo := filepath.Join(root, "repo")
	// One exact declaration predates the model task. Its private conversation
	// still binds through native observations only.
	record := team.Record{
		Schema: team.SchemaVersion, Name: "fixture-coop", Repo: repo, Session: "fixture-coop",
		State: "open", SubjectDigest: "sha256:" + strings.Repeat("a", 64), CreatedUTC: at.Add(-time.Hour).UTC().Format(time.RFC3339),
		Lead:   team.Seat{Handle: "fixture-coop-lead", Program: "pi", Worktree: filepath.Join(repo, "lead"), Model: "declared-lead-model"},
		Coders: []team.Seat{{Handle: "fixture-coop-1", Program: "pi", Worktree: filepath.Join(repo, "coder"), Model: "provider/shared-model"}},
	}
	if err := team.EnsureRecord(root, record); err != nil {
		t.Fatal(err)
	}
	request := AnswerRequest{Action: ActionChangeModel, ActionID: ownerSendStoreActionID("abcdef012345"),
		Session: "fixture-coop", Handle: "fixture-coop-1", Kind: "question", Model: "declared-lead-model", CurrentModel: "provider/shared-model"}
	store := Store{BaseRoot: root, Dir: filepath.Join(root, "extensions", "board")}
	if _, replay, err := store.ReserveOwnerSend(request, "fixture-coop-lead"); err != nil || replay {
		t.Fatalf("reserve model request: %v %v", replay, err)
	}
	if err := store.CompleteOwnerSend(request, AnswerResult{ID: "fixture-message", Recipient: "fixture-coop-lead",
		Thread: ownerRecipientThread("fixture-coop-lead"), ActionID: request.ActionID}); err != nil {
		t.Fatal(err)
	}
	requests, err := store.readModelChanges()
	if err != nil || len(requests) != 1 || requests[0].CheckThread == "" {
		t.Fatalf("native saved model request: %+v, %v", requests, err)
	}
	snapshot.Input.Results = append(snapshot.Input.Results, nativeRetroDeliveryResult(snapshot.PublishedAt))
	return snapshot
}

func nativeRetroDeliveryResult(at time.Time) NamedResult {
	return NamedResult{Name: "github", Result: Result{
		Status: StatusOK, RepositoryRoots: map[string]string{nativeModelRepositoryPath: "octo-org/privacy-demo"},
		CommitChecks: []CommitChecks{{
			Repository: "octo-org/privacy-demo", SHA: strings.Repeat("a", 40), Verdict: "PENDING", Truncated: true,
			Runs: []CheckRun{{ID: 73421, Name: "fixture-native-check", Workflow: "fixture-native-workflow", App: "fixture-native-app", StartedAt: at.Add(-8 * time.Minute)}},
		}},
	}}
}

func retroDeliveryPrivacySnapshot(t *testing.T) Snapshot {
	t.Helper()
	snapshot := fixtureNativeSnapshot()
	snapshot.BaseRoot = t.TempDir()
	// Keep this face on one fully joined row. The shared model-history
	// fixture exercises its separate unattributed delivery independently.
	delete(snapshot.Messages, "history-unattributed-fixture")
	initTeamRecordRoot(t, snapshot.BaseRoot)
	record := team.Record{
		Schema: 1, Name: "fixture-coop", Repo: nativeModelRepositoryPath, Session: "fixture-coop", State: "open",
		SubjectDigest: "sha256:" + strings.Repeat("a", 64),
		Lead:          team.Seat{Handle: "fixture-coop-lead", Program: "pi", Worktree: nativeModelRepositoryPath, Model: "fixture-model"},
		CreatedUTC:    snapshot.PublishedAt.Add(-time.Hour).UTC().Format(time.RFC3339),
	}
	if err := team.EnsureRecord(snapshot.BaseRoot, record); err != nil {
		t.Fatal(err)
	}
	snapshot.Input.Results[0].Result.Roster[0].Handle = record.Lead.Handle
	snapshot.Input.Results[0].Result.Roster[0].Role = "lead"
	snapshot.Input.Results[0].Result.AMQ.Conversations[0].Handle = record.Lead.Handle
	snapshot.ModelObservations[0].Handle = record.Lead.Handle
	snapshot.ModelUses = usage.ModelUses{"fixture-coop/" + record.Lead.Handle: snapshot.ModelUses["fixture-coop/fixture-coop-1"]}
	snapshot.Usage.SeatTurns[0].Handle = record.Lead.Handle
	snapshot.Usage.Accounts[0].Workers[0].Handle = record.Lead.Handle
	created := snapshot.PublishedAt.Add(-time.Hour)
	message := snapshot.Messages["history-fixture"]
	message.Namespace = "fixture-native-namespace"
	message.Root = snapshot.BaseRoot
	message.From = record.Lead.Handle
	message.Context["seat"] = record.Lead.Handle
	snapshot.Messages[message.Key] = message
	modelHistoryEvent(t, &snapshot, created, "fixture-model-review", "fixture-coop", record.Lead.Handle, "review_response", 55, modelHistoryReview("privacy-model-task", "pass", 1, false), "task:privacy-model-task")
	review := snapshot.Messages[snapshot.BaseRoot+"#fixture-model-review"]
	review.Namespace = message.Namespace
	snapshot.Messages[review.Key] = review
	snapshot.Input.Results = append(snapshot.Input.Results, nativeRetroDeliveryResult(snapshot.PublishedAt))
	return snapshot
}

func prepareNativeTeam(t *testing.T, snapshot Snapshot, model *Model) {
	t.Helper()
	if err := snapshot.FillModel(t.Context(), model, true); err != nil {
		t.Fatal(err)
	}
	if len(model.TeamPage.Sessions) != 1 || len(model.TeamPage.Sessions[0].Agents) != 2 {
		t.Fatalf("Team fixture did not project lead and coder: %+v", model.TeamPage)
	}
	var coder *teamAgentFace
	for i := range model.TeamPage.Sessions[0].Agents {
		if model.TeamPage.Sessions[0].Agents[i].Handle == "fixture-coop-1" {
			coder = &model.TeamPage.Sessions[0].Agents[i]
		}
	}
	if coder == nil || coder.Activity == nil || len(coder.ModelIDs) == 0 || coder.ModelRequest == nil || coder.ModelChange == nil {
		t.Fatalf("coder fixture is not populated: %+v; request read error=%v", coder, model.TeamPage.ModelRequestReadError)
	}
	if model.Coders == nil || len(model.Coders.Rows) != 1 || model.Coders.Rows[0].ModelRequest == nil || len(model.Coders.Rows[0].ModelIDs) == 0 {
		t.Fatalf("Coders fixture is not populated: %+v", model.Coders)
	}
	request := model.Coders.Rows[0].ModelRequest
	if request.CheckThread == "" || strings.Contains(request.CheckThread, snapshot.BaseRoot) ||
		!strings.Contains(request.CheckThread, "amq env --session "+request.Session) || request.Thread == "" {
		t.Fatalf("coder fixture lacks its routed public thread or exposes a root: %+v", request)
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
	repo := nativeModelRepositoryPath
	history.Tasks[0].Repo = &repo
	history.Report.QualityChange = &QualityChangeEvaluation{Change: QualityChange{MessageID: "change", Model: "model-a", Miss: "X1", Template: "templates/coder.md", Edit: "Require a failing test."}}
	changed := markNativeStrings(reflect.ValueOf(history), "ModelHistory", marked).Interface().(ModelHistory)
	faces["model-history/json"] = func() ([]byte, error) { return json.Marshal(changed) }
	faces["models-change/text"] = func() ([]byte, error) {
		var out strings.Builder
		err := WriteModelsText(&out, Model{Models: &changed.Report})
		return []byte(out.String()), err
	}
}

func markNativeRetroDeliveryFace(t *testing.T, faces map[string]func() ([]byte, error), marked map[string]bool) {
	t.Helper()
	snapshot := retroDeliveryPrivacySnapshot(t)
	report := snapshot.deliveryHistory(snapshot.PublishedAt.Add(-time.Hour), snapshot.PublishedAt, snapshot.PublishedAt)
	if len(report.Rows) != 1 || report.Rows[0].CI == nil || report.Rows[0].Review == nil || len(report.Rows[0].Reasons) == 0 {
		t.Fatalf("delivery privacy fixture is not fully populated: %+v", report)
	}
	changed := markNativeStrings(reflect.ValueOf(report), "RetroDelivery", marked).Interface().(RetroDeliveryReport)
	faces["retro-delivery/json"] = func() ([]byte, error) { return json.Marshal(changed) }
}

func TestRetroDeliveryJSONExcludesNativeIDsAndRepositoryPaths(t *testing.T) {
	snapshot := retroDeliveryPrivacySnapshot(t)
	report := snapshot.deliveryHistory(snapshot.PublishedAt.Add(-time.Hour), snapshot.PublishedAt, snapshot.PublishedAt)
	data, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{fixtureNativeSessionID, nativeModelRepositoryPath, snapshot.BaseRoot, "fixture-native-namespace", "fixture-native-check", "fixture-native-workflow", "73421"} {
		if bytes.Contains(data, []byte(private)) {
			t.Errorf("retro delivery JSON exposed private evidence %q: %s", private, data)
		}
	}
	for _, public := range []string{"octo-org/privacy-demo", "model-task-repository", "privacy-model-task", "fixture-model-review", "checks_truncated"} {
		if !bytes.Contains(data, []byte(public)) {
			t.Errorf("retro delivery JSON omitted approved evidence %q: %s", public, data)
		}
	}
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
		Build: func(context.Context, FileConfig) Model { return model },
		Now:   func() time.Time { return snapshot.PublishedAt },
		Logf:  func(string, ...any) {}, Ctx: t.Context(),
	}
	live.Refresh(t.Context())
	const token, host = "fixture-model-privacy-token", "127.0.0.1:4100"
	handler := live.Handler(token, host)
	for _, face := range []struct{ path, want string }{
		{path: "model.json", want: `"schema": 1`},
		{path: "", want: `id="usage-models"`},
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

func TestPublicFacesExcludePlantedCISourceSecrets(t *testing.T) {
	snapshot := fixtureNativeTeamSnapshot(t)
	secret := "fixture-secret-token"
	remote := "https://usr:" + secret + "@github.com/octo-org/demo"
	home := "/fixture/planted-home"
	snapshot.Input.Results = append(snapshot.Input.Results, NamedResult{Name: "github-planted", Result: Result{
		Status: StatusOK,
		RepositoryRoots: map[string]string{
			home + "/work/repository": remote,
			home + "/other":           "octo-org/demo",
		},
		CommitChecks: []CommitChecks{{Repository: remote, SHA: strings.Repeat("a", 40), Verdict: secret,
			Runs: []CheckRun{{ID: 7, Name: "planted-check", Workflow: "planted-workflow", App: "planted-app", Context: secret}}}},
	}})
	model := snapshot.Project(DefaultConfig(), snapshot.PublishedAt, "fixture")
	for name, render := range nativeFaceRenderers(model) {
		data, err := render()
		if err != nil {
			t.Fatalf("render %s: %v", name, err)
		}
		for _, private := range []string{secret, home, "planted-check", "planted-workflow", "planted-app"} {
			if bytes.Contains(data, []byte(private)) {
				t.Errorf("%s exposed planted CI evidence %q", name, private)
			}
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

func TestPublicUsageUsesHomeLabelsWithoutChangingPrivatePaths(t *testing.T) {
	view := fixtureUsageWithNativeIDs()
	view.Accounts[0].ActiveHomes = []string{"/fixture/owner/worktrees"}
	data, err := json.Marshal(Model{Usage: view})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("/fixture/owner")) || !bytes.Contains(data, []byte("worktrees")) {
		t.Fatalf("active homes = %s", data)
	}
	if view.Accounts[0].ActiveHomes[0] != "/fixture/owner/worktrees" {
		t.Fatal("public usage projection changed private account facts")
	}
}

func TestPublicUsageLabelsTheCurrentHomeAsHome(t *testing.T) {
	t.Setenv("HOME", "/fixture/owner")
	t.Setenv("USERPROFILE", "/fixture/owner")
	view := fixtureUsageWithNativeIDs()
	view.Accounts[0].ActiveHomes = []string{"/fixture/owner"}
	data, err := json.Marshal(Model{Usage: view})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("/fixture/owner")) || !bytes.Contains(data, []byte(`"active_homes":["Home"]`)) {
		t.Fatalf("current home = %s", data)
	}
}

func TestNativeIdentifiersStayOutOfEveryPublicFace(t *testing.T) {
	snapshot := fixtureNativeTeamSnapshot(t)
	model := snapshot.Project(DefaultConfig(), snapshot.PublishedAt, "fixture")
	if len(model.Conversations) != 1 || model.Conversations[0].ID != fixtureNativeSessionID {
		t.Fatal("fixture did not project a native conversation")
	}
	if len(model.Stations) != 2 || model.Stations[0].ModelStop.SessionID != fixtureNativeSessionID ||
		model.Stations[0].HookActivity == nil || model.Stations[0].HookActivity.SessionID != fixtureNativeSessionID ||
		model.Stations[1].HookActivity == nil || model.Stations[1].HookActivity.SessionID != fixtureNativeSessionID {
		t.Fatalf("fixture did not retain private station IDs: %+v", model.Stations)
	}
	prepareNativeTeam(t, snapshot, &model)
	if _, err := SelectView(t.Context(), "status", snapshot, &model, false); err != nil {
		t.Fatalf("prepare Status: %v", err)
	}
	attachToolApprovals(&model, fixtureToolApprovalSet())
	for _, record := range model.ToolApprovals.Records {
		if record.Session != "" {
			t.Fatal("a queue or native harness session reached the public projection")
		}
	}
	if got, want := model.TeamPage.Sessions[0].Agents[0].Activity.State, model.Stations[0].HookActivity.State; got != want {
		t.Fatalf("Team hook state = %q, want %q", got, want)
	}
	faces := nativeFaceRenderers(model)
	for name, render := range nativeStatusFaces(t, snapshot, model, nil) {
		faces[name] = render
	}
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
	for _, name := range []string{"model/json", "overview/text", "inbox/json", "inbox/text", "requests/json", "requests/text", "status/json", "status/text", "status/html", "html", "pane", "served/html", "served/model-json", "served/pane-json", "serve/", "serve/model.json", "serve/pane.json"} {
		data, err := faces[name]()
		if err != nil {
			t.Fatalf("render %s: %v", name, err)
		}
		if !bytes.Contains(data, []byte("fixture-target")) {
			t.Errorf("gate records are missing from %s", name)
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

func TestLaunchWorkingDirectoryStaysOutOfEveryPublicFace(t *testing.T) {
	snapshot := fixtureNativeTeamSnapshot(t)
	model := snapshot.Project(DefaultConfig(), snapshot.PublishedAt, "fixture")
	prepareNativeTeam(t, snapshot, &model)
	cwd := snapshot.Input.Results[0].Result.Roster[0].Cwd
	modelCwd, directory := "", ""
	for _, group := range model.Roster {
		for _, agent := range group.Agents {
			if agent.Handle == "fixture-coop-lead" {
				modelCwd = agent.Cwd
			}
		}
	}
	for _, agent := range model.TeamPage.Sessions[0].Agents {
		if agent.Handle == "fixture-coop-lead" {
			directory = agent.Directory
		}
	}
	if modelCwd != cwd {
		t.Fatalf("public projection destroyed private routing evidence: got %q, want %q", modelCwd, cwd)
	}
	if directory != opaqueContainerRef("cwd", "aaaaaaaa-0000-4000-8000-000000000001").String() {
		t.Fatalf("working-directory label = %q", directory)
	}
	if got := teamCwd("/fixture/owner", "/fixture/owner"); got != "Home" {
		t.Fatalf("home label = %q", got)
	}
	for name, render := range nativeFaceRenderers(model) {
		data, err := render()
		if err != nil {
			t.Fatalf("render %s: %v", name, err)
		}
		for _, private := range []string{cwd, "/fixture/owner"} {
			if bytes.Contains(data, []byte(private)) {
				t.Errorf("%s exposed private roster cwd %q", name, private)
			}
		}
	}
	data, err := snapshotBytes(&snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte(cwd)) {
		t.Fatal("private snapshot lost the working directory")
	}
}

func TestPublicProjectFacesHideRawDirectory(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private-project")
	now := time.Now()
	m := Model{Dir: root, GeneratedAt: now, PublishedAt: now, Config: DefaultConfig()}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(root)) || bytes.Contains(data, []byte(`"dir":`)) {
		t.Fatalf("model JSON exposes raw directory: %s", data)
	}
	pane := ProjectPane(m)
	if pane.Dir != "private-project" || pane.Project != "private-project" {
		t.Fatalf("pane labels = %q, %q", pane.Dir, pane.Project)
	}
	var text, html strings.Builder
	if err := WriteText(&text, m); err != nil {
		t.Fatal(err)
	}
	if err := WriteHTML(&html, m, ""); err != nil {
		t.Fatal(err)
	}
	for name, out := range map[string]string{"text": text.String(), "html": html.String()} {
		if strings.Contains(out, root) || !strings.Contains(out, "private-project") {
			t.Fatalf("%s exposes directory or lacks project label", name)
		}
	}
	for name, render := range nativeFaceRenderers(m) {
		data, err := render()
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(root)) {
			t.Fatalf("%s exposes raw directory", name)
		}
	}
}

func TestProjectLabelHomeAndNativeDirectory(t *testing.T) {
	home := filepath.Join(t.TempDir(), "owner")
	t.Setenv("HOME", home)
	if got := projectLabel("", home); got != "Home" {
		t.Fatalf("home label = %q", got)
	}
	id := "aaaaaaaa-0000-4000-8000-000000000001"
	native := filepath.Join(t.TempDir(), id)
	if got, want := projectLabel("", native), opaqueContainerRef("cwd", id).String(); got != want {
		t.Fatalf("native label = %q, want %q", got, want)
	}
	if got := projectLabel("declared", native); got != "declared" {
		t.Fatalf("declared label = %q", got)
	}
	absolute := filepath.Join(t.TempDir(), "absolute-project")
	if got := projectLabel(absolute, native); got != "absolute-project" {
		t.Fatalf("absolute project label = %q", got)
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

// Owner rule: a page shows no path and no lowercase key. An account is its
// provider's name; the folder name tells two of one provider apart.
func TestAccountPageNameHasNoPath(t *testing.T) {
	work := AccountUsage{Key: "anthropic@/home/owner/.claude-work", Provider: "anthropic", Harness: usage.Claude}
	home := AccountUsage{Key: "anthropic@/home/owner/.claude", Provider: "anthropic", Harness: usage.Claude}
	codex := AccountUsage{Key: "openai@~/.codex", Provider: "openai", Harness: usage.Codex}
	team := AccountUsage{Key: "openai:team", Provider: "openai", Harness: usage.Codex}
	all := []AccountUsage{work, home, codex, team}
	for _, test := range []struct {
		account AccountUsage
		want    string
	}{
		{work, "Anthropic · claude-work"},
		{home, "Anthropic · claude"},
		{codex, "OpenAI · codex"},
		{team, "OpenAI #team"},
		{AccountUsage{Key: "agy@/home/owner/.gemini", Provider: "agy", Harness: usage.Agy}, "Gemini"},
		{AccountUsage{Key: "openrouter@/home/owner/.pi", Provider: "openrouter", Harness: usage.Pi}, "OpenRouter"},
		{AccountUsage{Key: "anthropic@/home/owner/.claude", Label: "Work plan"}, "Work plan"},
	} {
		if got := accountPageName(test.account, all); got != test.want || strings.ContainsAny(got, "/~") {
			t.Errorf("accountPageName(%q) = %q, want %q", test.account.Key, got, test.want)
		}
	}
}
