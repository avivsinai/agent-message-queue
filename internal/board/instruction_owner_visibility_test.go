package board

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func clearInstructionOwnerEnvironment(t *testing.T) {
	t.Helper()
	for _, name := range []string{"AM_ME", "AM_ROOT", "AM_BASE_ROOT", "AM_ROOT_ID", "AM_BASE_ROOT_ID", "AM_SESSION",
		"CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_HOST_SESSION_ID", "CLAUDE_CODE_CHILD_SESSION",
		"AI_AGENT", "CODEX_THREAD_ID", "AMQ_PI_SESSION_ID", "AMQ_MANAGED_SESSION"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
}

func TestInstructionOwnerSnapshotRedactsNonOwnerFaces(t *testing.T) {
	clearInstructionOwnerEnvironment(t)
	store, _ := acquisitionTestStore(t)
	state, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	const words = "Owner-only release wording must stay private."
	state.Input.Results = []NamedResult{
		{Name: "amq", Result: Result{Status: StatusOK, InstructionsRead: true, Instructions: []OwnerInstruction{{
			ID: "owner-order", Type: "instruction", State: "open", Created: time.Now().UTC().Format(time.RFC3339Nano), Words: words,
		}}}},
		{Name: "amq-history", Result: Result{Status: StatusOK}},
	}
	if err := store.publish(&state, document{}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(store.Dir, "snapshot.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), words) || strings.Contains(string(raw), "owner-order") {
		t.Fatal("shared snapshot contains owner instruction evidence")
	}
	ownerSnapshot, err := store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ownerModel := ownerSnapshot.Project(DefaultConfig(), time.Now().UTC(), "test")
	if !ownerModel.InstructionsRead || len(ownerModel.Instructions) != 1 || ownerModel.Instructions[0].Words != words {
		t.Fatalf("owner cannot read the owner publication: %#v", ownerModel.Instructions)
	}

	t.Setenv("CLAUDECODE", "1")
	nonOwner, err := store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	model := nonOwner.Project(DefaultConfig(), now, "test")
	encoded, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), words) || strings.Contains(string(encoded), "owner-order") {
		t.Fatal("non-owner JSON contains owner instruction evidence")
	}
	var view *ViewSpec
	for i := range boardViews {
		if boardViews[i].ID == "instructions" {
			view = &boardViews[i]
			break
		}
	}
	if view == nil {
		t.Fatal("owner instructions view is not registered")
	}
	var html strings.Builder
	if err := writePage(&html, model, buildPage(model, ""), viewRegistry{*view}, pageTemplate()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(html.String(), words) || strings.Contains(html.String(), "owner-order") {
		t.Fatal("non-owner static HTML contains owner instruction evidence")
	}

	t.Setenv("CLAUDECODE", "")
	if err := os.Unsetenv("CLAUDECODE"); err != nil {
		t.Fatal(err)
	}
	for i := range ownerSnapshot.Input.Results {
		if ownerSnapshot.Input.Results[i].Name == "amq" {
			ownerSnapshot.Input.Results[i].Result.InstructionsRead = false
			ownerSnapshot.Input.Results[i].Result.Instructions = nil
		}
	}
	if err := store.publish(&ownerSnapshot, document{}); err != nil {
		t.Fatal(err)
	}
	afterFailure, err := store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	failedModel := afterFailure.Project(DefaultConfig(), time.Now().UTC(), "test")
	if failedModel.InstructionsRead || len(failedModel.Instructions) != 0 {
		t.Fatalf("failed source retained stale instructions: %#v", failedModel.Instructions)
	}
}
