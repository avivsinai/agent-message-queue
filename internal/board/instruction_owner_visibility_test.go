package board

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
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
	const captureTime = "2001-02-03T04:05:06Z"
	state.Input.Results = []NamedResult{
		{Name: "amq", Result: Result{Status: StatusOK, InstructionsRead: true, UnrecordedRead: true, Unrecorded: []OwnerCapture{{Created: captureTime}}, Instructions: []OwnerInstruction{{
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
	if strings.Contains(string(raw), words) || strings.Contains(string(raw), "owner-order") || strings.Contains(string(raw), captureTime) {
		t.Fatal("shared snapshot contains owner instruction evidence")
	}
	ownerSnapshot, err := store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ownerModel := ownerSnapshot.Project(DefaultConfig(), time.Now().UTC(), "test")
	if !ownerModel.InstructionsRead || !ownerModel.UnrecordedRead || len(ownerModel.Instructions) != 1 || ownerModel.Instructions[0].Words != words ||
		len(ownerModel.Unrecorded) != 1 || ownerModel.Unrecorded[0].Created != captureTime {
		t.Fatalf("owner cannot read the owner publication: %#v", ownerModel.Instructions)
	}

	t.Setenv("CLAUDECODE", "1")
	nonOwner, err := store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	model := nonOwner.Project(DefaultConfig(), now, "test")
	if len(model.Unrecorded) != 0 || model.UnrecordedRead {
		t.Fatal("non-owner model contains capture state")
	}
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
			ownerSnapshot.Input.Results[i].Result.Unrecorded = nil
			ownerSnapshot.Input.Results[i].Result.UnrecordedRead = false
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
	if failedModel.InstructionsRead || failedModel.UnrecordedRead || len(failedModel.Instructions) != 0 || len(failedModel.Unrecorded) != 0 {
		t.Fatalf("failed source retained stale instructions: %#v", failedModel.Instructions)
	}
}

// A capped deviation history cannot discard the current open row or its overdue alert.
func TestOwnerInstructionLargeHistoryKeepsOpenAndOverdue(t *testing.T) {
	clearInstructionOwnerEnvironment(t)
	store, _ := acquisitionTestStore(t)
	state, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	open := OwnerInstruction{Root: store.BaseRoot, ID: "open-current", Type: "instruction", State: "open",
		Created: now.Add(-48 * time.Hour).Format(time.RFC3339Nano), PromotionID: "promote-open", CurrentID: "promote-open",
		PromotedAt: now.Add(-48 * time.Hour).Format(time.RFC3339Nano), Assignee: "coder", Words: "Current open work"}
	rows := []OwnerInstruction{open}
	for i := 0; i < 128; i++ {
		rows = append(rows, OwnerInstruction{Root: store.BaseRoot, ID: "deviated-history", Type: "instruction", State: "deviated",
			Created: now.Add(-72 * time.Hour).Format(time.RFC3339Nano), PromotionID: "promote-history", Reason: strings.Repeat("x", 64<<10)})
	}
	state.Input.Results = []NamedResult{{Name: "amq", Result: Result{Status: StatusOK, InstructionsRead: true,
		Instructions: rows, InstructionsTruncated: 172, InstructionHistoryUnread: true}}}
	if err := store.publish(&state, document{}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(store.Dir, ownerInstructionStateFile))
	if err != nil || info.Size() > ownerInstructionStateLimit {
		t.Fatalf("owner sidecar size = %d, err %v", info.Size(), err)
	}
	ownerSnapshot, err := store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	model := ownerSnapshot.Project(DefaultConfig(), now, "test")
	if !model.InstructionsRead || model.InstructionsTruncated != 172 || !model.InstructionHistoryUnread || len(model.Instructions) != 129 || model.Instructions[0].ID != open.ID {
		t.Fatalf("large history model = read %v rows %d truncated %d", model.InstructionsRead, len(model.Instructions), model.InstructionsTruncated)
	}
	problems := ownerInstructionProblems(model, now)
	if len(problems) != 1 || problems[0].Kind != ProblemInstructionOverdue || problems[0].Request != open.ID {
		t.Fatalf("large history overdue problems = %#v", problems)
	}
	var text strings.Builder
	if err := WriteViewText(&text, model, "instructions"); err != nil || !strings.Contains(text.String(), "172 omitted") || !strings.Contains(text.String(), "Deviation history not read") {
		t.Fatalf("large history text = %q, err %v", text.String(), err)
	}
}

// Unstable sidecar metadata must use bounded validated content, not a metadata-only identity.
func TestOwnerInstructionRevisionReadsUnstableContent(t *testing.T) {
	clearInstructionOwnerEnvironment(t)
	store, _ := acquisitionTestStore(t)
	state, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	state.Input.Results = []NamedResult{{Name: "amq", Result: Result{Status: StatusOK, InstructionsRead: true,
		Instructions: []OwnerInstruction{{ID: "unstable-order", Root: store.BaseRoot, Type: "instruction", State: "open", Words: "first"}}}}}
	if err := store.publish(&state, document{}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store.Dir, ownerInstructionStateFile)
	before, err := store.OwnerInstructionStateRevision()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc ownerInstructionState
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	doc.Instructions[0].Words = "other"
	changed, err := json.Marshal(doc)
	if err != nil || len(changed) != len(data) {
		t.Fatalf("changed sidecar length = %d, want %d (%v)", len(changed), len(data), err)
	}
	if err := os.WriteFile(path, changed, 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := os.Chtimes(path, now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	after, err := store.OwnerInstructionStateRevision()
	if err != nil || after == before || !strings.Contains(after, "content:") {
		t.Fatalf("unstable content revision = %q before %q, err %v", after, before, err)
	}
	// Same-size invalid JSON must not inherit the valid content identity.
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), len(data)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if invalid, err := store.OwnerInstructionStateRevision(); err != nil || invalid != "unavailable" {
		t.Fatalf("invalid unstable JSON revision = %q, err %v", invalid, err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
		if unreadable, err := store.OwnerInstructionStateRevision(); err != nil || unreadable != "unavailable" {
			t.Fatalf("unreadable unstable revision = %q, err %v", unreadable, err)
		}
	}
}

func TestInstructionOwnerQuietPassRefreshesOwnerState(t *testing.T) {
	clearInstructionOwnerEnvironment(t)
	store, projectID := acquisitionTestStore(t)
	now := time.Now().UTC()
	clock := func() time.Time { return now }
	pass := func(read bool, held Snapshot) Snapshot {
		t.Helper()
		amq := Result{Status: StatusOK}
		if read {
			amq.InstructionsRead = true
			amq.Instructions = []OwnerInstruction{{ID: "quiet-order", Root: store.BaseRoot, Type: "instruction", State: "open", Created: now.Format(time.RFC3339Nano), Words: "Quiet owner wording."}}
		}
		state, err := store.PublishPass(t.Context(), Acquisition{ProjectID: projectID, Input: Input{Now: now, Config: DefaultConfig(),
			Results: []NamedResult{{Name: "amq", Result: amq}, {Name: "amq-history", Result: Result{Status: StatusOK}}}}}, held, clock)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	rows := func() (bool, int) {
		t.Helper()
		view, err := store.ReadView(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		m := view.Project(DefaultConfig(), now, "test")
		return m.InstructionsRead, len(m.Instructions)
	}
	first := pass(true, Snapshot{})
	if read, n := rows(); !read || n != 1 {
		t.Fatalf("owner rows after publish = %v %d", read, n)
	}
	revision := func() string {
		t.Helper()
		value, err := store.OwnerInstructionStateRevision()
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	beforeIdle := revision()
	first = pass(true, first)
	if afterIdle := revision(); afterIdle != beforeIdle {
		t.Fatalf("identical quiet pass changed owner revision %q to %q", beforeIdle, afterIdle)
	}
	t.Setenv("CLAUDECODE", "1")
	if quiet := pass(false, first); quiet.Generation != first.Generation {
		t.Fatalf("non-owner pass published %d after %d", quiet.Generation, first.Generation)
	}
	t.Setenv("CLAUDECODE", "")
	if err := os.Unsetenv("CLAUDECODE"); err != nil {
		t.Fatal(err)
	}
	if read, n := rows(); !read || n != 1 {
		t.Fatalf("non-owner quiet pass changed owner rows = %v %d", read, n)
	}
	failed := pass(false, first)
	beforeIdle = revision()
	failed = pass(false, failed)
	if afterIdle := revision(); afterIdle != beforeIdle {
		t.Fatalf("identical unreadable pass changed owner revision %q to %q", beforeIdle, afterIdle)
	}
	if failed.Generation != first.Generation {
		t.Fatalf("instruction-only change published %d after %d", failed.Generation, first.Generation)
	}
	if read, n := rows(); read || n != 0 {
		t.Fatalf("failed read kept stale rows = %v %d", read, n)
	}
	pass(true, failed)
	if read, n := rows(); !read || n != 1 {
		t.Fatalf("owner read after a failed read = %v %d", read, n)
	}
}
