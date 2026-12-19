package board

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
)

func permissionModelRoot(t *testing.T) string {
	t.Helper()
	path := t.TempDir()
	if err := fsq.EnsureAgentDirs(path, "user"); err != nil {
		t.Fatal(err)
	}
	return path
}

func permissionModelEvent(project, part string, at time.Time) permlearn.Event {
	return permlearn.Event{At: at, Harness: "claude", Project: project, ProjectRoot: "/work/" + project,
		ProjectID: strings.Repeat(project[:1], 64), Tool: "Bash", Shape: part, Part: part, ActionExact: true,
		Risk: permlearn.RiskOther}
}

func permissionModelRecord(t *testing.T, root string, event permlearn.Event, sources ...permlearn.Source) permlearn.PatternState {
	t.Helper()
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	delivery, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = delivery.Close() }()
	for _, source := range sources {
		event.Denied = source == permlearn.SourceDenied
		if _, err := permlearn.RecordEvent(delivery, event); err != nil {
			t.Fatal(err)
		}
	}
	settings := filepath.Join(root, "settings.json")
	if err := permlearn.Publish(delivery, "native", event, event.At, settings); err != nil {
		t.Fatal(err)
	}
	store := permlearn.StoreFromRoot(delivery)
	record, err := store.Show(permlearn.Key(event))
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func permissionModelDecide(t *testing.T, root string, record permlearn.PatternState, kind permlearn.Kind, applied bool) {
	t.Helper()
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	delivery, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = delivery.Close() }()
	answerID, err := format.NewMessageID(record.Question.PublishedAt.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	label, ok := permlearn.DecisionLabel(kind)
	if !ok {
		t.Fatalf("decision label for %s", kind)
	}
	eventID := fmt.Sprintf("%x", sha256.Sum256([]byte(string(record.Key)+record.Question.ID)))
	if err := permlearn.RecordPhoneDecision(delivery, record.Question.ID, answerID, eventID, label,
		record.Question.Digest, record.Question.PublishedAt.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if kind == permlearn.KindWrite {
		if err := permlearn.BeginAutoAllow(delivery, record.Key, record.Question.AutoAllowRule, true); err != nil {
			t.Fatal(err)
		}
		if applied {
			if err := permlearn.FinishAutoAllow(delivery, record.Key, record.Question.AutoAllowRule, true, record.Question.SettingsIdentity); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func permissionModelForTest(base string, sessions ...SessionInfo) Model {
	input := Input{Config: DefaultConfig(), Now: time.Now(), Results: []NamedResult{{Name: "amq", Result: Result{
		Status: StatusOK, AMQ: &AMQContext{BaseRoot: base, Project: "owner", Sessions: sessions},
	}}}}
	model := Build(input)
	model.BaseRoot = base
	return model
}

func TestAttachToolPermissions(t *testing.T) {
	for _, test := range []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "roots answers and Inbox", run: attachToolPermissionsProjectsRootsAnswersAndInbox},
		{name: "board membership", run: attachToolPermissionsRequiresBoardMembership},
	} {
		t.Run(test.name, test.run)
	}
}

// An in-progress rule write appeared forgettable.
func attachToolPermissionsProjectsRootsAnswersAndInbox(t *testing.T) {
	base := permissionModelRoot(t)
	alpha := permissionModelRoot(t)
	beta := permissionModelRoot(t)
	now := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	baseRecord := permissionModelRecord(t, base, permissionModelEvent("owner", "git fetch", now.Add(-2*time.Hour)), permlearn.SourcePrompt)
	permissionModelDecide(t, base, baseRecord, permlearn.KindWrite, false)
	alphaEvent := permissionModelEvent("alpha", "go test", now.Add(-time.Hour))
	alphaRecord := permissionModelRecord(t, alpha, alphaEvent, permlearn.SourcePrompt)
	permissionModelDecide(t, alpha, alphaRecord, permlearn.KindWrite, true)
	betaEvent := permissionModelEvent("beta", "go test", now)
	betaRecord := permissionModelRecord(t, beta, betaEvent, permlearn.SourcePrompt, permlearn.SourceDenied)
	permissionModelDecide(t, beta, betaRecord, permlearn.KindRemember, false)
	blockedEvent := permissionModelEvent("beta", "git push", now.Add(-time.Minute))
	blockedEvent.Risk = permlearn.RiskRemoteGit
	blockedRecord := permissionModelRecord(t, beta, blockedEvent, permlearn.SourceDenied)
	permissionModelDecide(t, beta, blockedRecord, permlearn.KindBlock, false)
	pendingRecord := permissionModelRecord(t, beta, permissionModelEvent("beta", "npm test", now.Add(time.Minute)), permlearn.SourcePrompt)

	missing := filepath.Join(t.TempDir(), "missing")
	model := permissionModelForTest(base,
		SessionInfo{Name: "alpha", Path: alpha}, SessionInfo{Name: "beta", Path: beta}, SessionInfo{Name: "missing", Path: missing})
	model.Inbox.Items = []OwnerItem{
		{ID: "other#" + pendingRecord.Question.ID, Kind: "question", permissionLearning: true, permissionRoot: alpha},
		{ID: "queue#" + pendingRecord.Question.ID, Kind: "question", permissionLearning: true, permissionRoot: beta},
	}
	AttachToolPermissions(&model)
	set := model.ToolPermissions
	if set == nil || len(set.Items) != 4 {
		t.Fatalf("tool permissions = %+v", set)
	}
	if set.Counts[ToolPermissionAll] != 4 || set.Counts[ToolPermissionRuleWritten] != 2 ||
		set.Counts[ToolPermissionRemembered] != 1 || set.Counts[ToolPermissionBlocked] != 1 {
		t.Fatalf("answer counts = %+v", set.Counts)
	}
	if len(set.Filter(ToolPermissionRuleWritten)) != 2 || len(set.Filter(ToolPermissionRemembered)) != 1 ||
		len(set.Filter(ToolPermissionBlocked)) != 1 || len(set.Filter(ToolPermissionAll)) != 4 {
		t.Fatalf("filters did not select the decided answers: %+v", set.Items)
	}
	if set.Items[0].Project != "beta" || set.Items[0].Answer != ToolPermissionRemembered || set.Items[0].Source != "both" {
		t.Fatalf("newest row = %+v", set.Items[0])
	}
	var rule *ToolPermission
	ids := map[string]bool{}
	for i := range set.Items {
		row := &set.Items[i]
		if ids[row.ID] {
			t.Fatalf("same pattern in two roots shares an id: %+v", set.Items)
		}
		ids[row.ID] = true
		if row.Project == "alpha" {
			rule = row
		}
		if row.Project == "owner" && (row.Answer != ToolPermissionRuleWritten || row.Forget != nil) {
			t.Fatalf("in-progress base-root write = %+v", row)
		}
		if row.LastSeen.IsZero() || row.Pattern == "" || row.Risk == "" {
			t.Fatalf("row is missing display data: %+v", row)
		}
		if row.Answer == ToolPermissionBlocked && row.Risk != string(permlearn.RiskRemoteGit) {
			t.Fatalf("blocked row lost its risk class: %+v", row)
		}
		if row.Project != "alpha" && row.Forget != nil {
			t.Fatalf("non-rule row has a forget action: %+v", row)
		}
	}
	if rule == nil || rule.Project != "alpha" || rule.Forget == nil || rule.Forget.Purpose != ActionOwnerMutation {
		t.Fatalf("rule row = %+v", rule)
	}
	if got := strings.Join(rule.Forget.Argv, " "); got != "amq permissions forget "+string(alphaRecord.Key) {
		t.Fatalf("forget argv = %q", got)
	}
	encoded, err := json.Marshal(set)
	if err != nil || strings.Contains(string(encoded), base) || strings.Contains(string(encoded), alpha) || strings.Contains(string(encoded), beta) {
		t.Fatalf("public model leaked a root path: %s, %v", encoded, err)
	}
	if len(set.Errors) != 1 || set.Errors[0].Project != "missing" || set.Errors[0].Code != "read_failed" {
		t.Fatalf("root errors = %+v", set.Errors)
	}
	if model.Inbox.Items[0].Permission != nil {
		t.Fatalf("question from another root received permission metadata: %+v", model.Inbox.Items[0])
	}
	item := model.Inbox.Items[1]
	if item.Kind != "question" || item.Permission == nil || item.Permission.Project != "beta" ||
		item.Permission.Pattern != "npm test" || item.Permission.Rule == "" {
		t.Fatalf("inbox permission = %+v", item)
	}
}

// An unknown decision kind became a remembered permission.
func TestProjectToolPermissionSkipsUnknownDecision(t *testing.T) {
	path := permissionModelRoot(t)
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(path, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	event := permissionModelEvent("owner", "go test", time.Now())
	record := permlearn.PatternState{Key: permlearn.Key(event), Event: event}
	scope := toolPermissionRoot{path: path, label: "owner"}
	record.Decision = &permlearn.Decision{Kind: permlearn.Kind("future")}
	if _, ok := projectToolPermission(root, scope, record); ok {
		t.Fatal("unknown decision kind produced a permission row")
	}
	for _, kind := range []permlearn.Kind{permlearn.KindAllow, permlearn.KindTool, permlearn.KindTeach} {
		record.Decision = &permlearn.Decision{Kind: kind}
		item, ok := projectToolPermission(root, scope, record)
		if !ok || item.Answer != ToolPermissionRemembered {
			t.Fatalf("remember-only kind %q = %+v, %t", kind, item, ok)
		}
	}
}

func attachToolPermissionsRequiresBoardMembership(t *testing.T) {
	model := Model{}
	AttachToolPermissions(&model)
	if model.ToolPermissions == nil || len(model.ToolPermissions.Errors) != 1 ||
		model.ToolPermissions.Errors[0].Code != "membership_unavailable" {
		t.Fatalf("missing membership = %+v", model.ToolPermissions)
	}
}
